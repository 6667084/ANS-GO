package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultTGAPIBase    = "https://api.telegram.org"
	defaultSMTPPort     = 465
	defaultCertDaysWarn = 14
	maxNotifyLogs       = 50
)

type NotifyConfig struct {
	Configured   bool `json:"configured,omitempty"`
	Enabled      bool `json:"enabled"`
	OnFailover   bool `json:"on_failover"`
	OnService    bool `json:"on_service"`
	OnCertExpiry bool `json:"on_cert_expiry"`
	OnLoginLock  bool `json:"on_login_lock"`
	OnUpgrade    bool `json:"on_upgrade"`
	CertDaysWarn int  `json:"cert_days_warn,omitempty"`

	TGEnabled  bool   `json:"tg_enabled"`
	TGBotToken string `json:"tg_bot_token,omitempty"`
	TGChatID   string `json:"tg_chat_id,omitempty"`
	TGAPIBase  string `json:"tg_api_base,omitempty"`

	EmailEnabled bool   `json:"email_enabled"`
	SMTPHost     string `json:"smtp_host,omitempty"`
	SMTPPort     int    `json:"smtp_port,omitempty"`
	SMTPTLS      string `json:"smtp_tls,omitempty"`
	SMTPUser     string `json:"smtp_user,omitempty"`
	SMTPPass     string `json:"smtp_pass,omitempty"`
	EmailFrom    string `json:"email_from,omitempty"`
	EmailTo      string `json:"email_to,omitempty"`
}

type notifyLogEntry struct {
	ID      int64  `json:"id"`
	Created int64  `json:"created"`
	Event   string `json:"event"`
	Channel string `json:"channel"`
	Title   string `json:"title"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail"`
}

type notifyMessage struct {
	Event string
	Title string
	Body  string
}

var tgChatIDRe = regexp.MustCompile(`^(?:-?[0-9]{4,20}|@[A-Za-z][A-Za-z0-9_]{4,63})$`)

func effectiveNotifyConfig(raw NotifyConfig) NotifyConfig {
	n := raw
	if !n.Configured {
		n.OnFailover = true
		n.OnService = true
		n.OnCertExpiry = true
		n.OnLoginLock = true
		n.OnUpgrade = true
	}
	if n.CertDaysWarn < 1 || n.CertDaysWarn > 90 {
		n.CertDaysWarn = defaultCertDaysWarn
	}
	if n.SMTPPort <= 0 {
		n.SMTPPort = defaultSMTPPort
	}
	n.SMTPTLS = strings.ToLower(strings.TrimSpace(n.SMTPTLS))
	if n.SMTPTLS == "" {
		n.SMTPTLS = "auto"
	}
	return n
}

func parseChatIDs(raw string) ([]string, error) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == ' ' || r == '\t'
	})
	var out []string
	seen := map[string]bool{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !tgChatIDRe.MatchString(p) {
			return nil, fmt.Errorf("Telegram Chat ID 格式无效: %s（应为数字 ID 或 @频道名）", p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("请填写 Telegram Chat ID")
	}
	if len(out) > 10 {
		return nil, errors.New("Telegram Chat ID 最多 10 个")
	}
	return out, nil
}

func parseEmailAddress(label, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("请填写%s", label)
	}
	if strings.ContainsAny(raw, "\r\n\x00") || len(raw) > 254 {
		return "", fmt.Errorf("%s格式无效", label)
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || addr.Address != raw {
		return "", fmt.Errorf("%s格式无效: %s", label, raw)
	}
	at := strings.IndexByte(raw, '@')
	if at <= 0 || at >= len(raw)-1 {
		return "", fmt.Errorf("%s格式无效: %s", label, raw)
	}
	dom := raw[at+1:]
	if !strings.Contains(dom, ".") || strings.HasPrefix(dom, ".") || strings.HasSuffix(dom, ".") || strings.Contains(dom, "..") {
		return "", fmt.Errorf("%s域名无效: %s", label, raw)
	}
	return raw, nil
}

func parseEmailRecipients(raw string) ([]string, error) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n'
	})
	var out []string
	seen := map[string]bool{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		addr, err := parseEmailAddress("收件人邮箱", p)
		if err != nil {
			return nil, err
		}
		if !seen[strings.ToLower(addr)] {
			seen[strings.ToLower(addr)] = true
			out = append(out, addr)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("请填写至少一个收件人邮箱")
	}
	if len(out) > 10 {
		return nil, errors.New("收件人邮箱最多 10 个")
	}
	return out, nil
}

func validateTGConfig(n NotifyConfig) error {
	if strings.TrimSpace(n.TGBotToken) == "" {
		return errors.New("启用 Telegram 提醒需填写 Bot Token")
	}
	if utf8.RuneCountInString(n.TGBotToken) > 256 || hasControlOrSpace(n.TGBotToken) {
		return errors.New("Telegram Bot Token 不能包含空白、控制字符或超过 256 字符")
	}
	if _, err := parseChatIDs(n.TGChatID); err != nil {
		return err
	}
	if base := strings.TrimSpace(n.TGAPIBase); base != "" {
		if utf8.RuneCountInString(base) > 256 || hasControlOrSpace(base) {
			return errors.New("Telegram API 地址格式无效")
		}
		u, err := url.Parse(base)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			return errors.New("Telegram API 地址须为合法的 http(s):// 地址")
		}
	}
	return nil
}

func validateEmailConfig(n NotifyConfig) error {
	host := strings.TrimSpace(n.SMTPHost)
	if host == "" || utf8.RuneCountInString(host) > 256 || hasControlOrSpace(host) {
		return errors.New("启用邮件提醒需填写合法的 SMTP 服务器地址")
	}
	if !validPort(n.SMTPPort) {
		return errors.New("SMTP 端口必须在 1-65535 范围")
	}
	mode := strings.ToLower(strings.TrimSpace(n.SMTPTLS))
	if mode != "" && mode != "auto" && mode != "ssl" && mode != "starttls" && mode != "none" {
		return errors.New("SMTP 加密方式必须为 auto / ssl / starttls / none")
	}
	for _, s := range []string{n.SMTPUser, n.SMTPPass} {
		if utf8.RuneCountInString(s) > 256 || strings.ContainsAny(s, "\r\n\x00") {
			return errors.New("SMTP 账号或密码包含非法字符或超过 256 字符")
		}
	}
	from := strings.TrimSpace(n.EmailFrom)
	if from == "" {
		from = strings.TrimSpace(n.SMTPUser)
	}
	if _, err := parseEmailAddress("发件人邮箱", from); err != nil {
		return err
	}
	if _, err := parseEmailRecipients(n.EmailTo); err != nil {
		return err
	}
	return nil
}

func validateNotifyConfig(n NotifyConfig) error {
	if n.CertDaysWarn < 1 || n.CertDaysWarn > 90 {
		return errors.New("证书提前提醒天数必须为 1-90 的整数")
	}
	if n.TGEnabled {
		if err := validateTGConfig(n); err != nil {
			return err
		}
	}
	if n.EmailEnabled {
		if err := validateEmailConfig(n); err != nil {
			return err
		}
	}
	return nil
}

func redactNotifyError(msg string, secrets ...string) string {
	out := strings.TrimSpace(msg)
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if s != "" {
			out = strings.ReplaceAll(out, s, "<redacted>")
		}
	}
	if len(out) > 400 {
		out = out[:400] + "..."
	}
	return out
}

// loginAuth 实现 SMTP AUTH LOGIN，兼容 Outlook/Office365/部分企业邮箱。
type loginAuth struct {
	username, password string
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLocalHost(server.Name) {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", []byte{}, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	prompt := strings.ToLower(strings.TrimSpace(string(fromServer)))
	switch {
	case strings.Contains(prompt, "username"):
		return []byte(a.username), nil
	case strings.Contains(prompt, "password"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("未知的 SMTP LOGIN 提示: %q", prompt)
	}
}

func isLocalHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

type plainAuthAllowUnencrypted struct {
	username, password string
}

func (a *plainAuthAllowUnencrypted) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	resp := []byte("\x00" + a.username + "\x00" + a.password)
	return "PLAIN", resp, nil
}

func (a *plainAuthAllowUnencrypted) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected server challenge")
	}
	return nil, nil
}

func buildEmailPayload(from string, to []string, subject, body string) []byte {
	cleanSubject := strings.ReplaceAll(strings.ReplaceAll(subject, "\r", ""), "\n", " ")
	encSubject := mime.BEncoding.Encode("utf-8", cleanSubject)
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(&buf, "From: <%s>\r\n", from)
	fmt.Fprintf(&buf, "To: %s\r\n", strings.Join(to, ", "))
	fmt.Fprintf(&buf, "Subject: %s\r\n", encSubject)
	buf.WriteString("MIME-Version: 1.0\r\n")
	buf.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	b64 := base64.StdEncoding.EncodeToString([]byte(body))
	for len(b64) > 76 {
		buf.WriteString(b64[:76] + "\r\n")
		b64 = b64[76:]
	}
	if len(b64) > 0 {
		buf.WriteString(b64 + "\r\n")
	}
	return buf.Bytes()
}

type notifyManager struct {
	queue         chan notifyMessage
	httpClient    *http.Client
	tlsConfigFn   func(serverName string) *tls.Config
	svcActiveFn   func(string) string
	svcCheckEvery time.Duration

	mu          sync.Mutex
	svcDownCnt  map[string]int
	svcAlerted  map[string]bool
	svcBaseline bool
}

func newNotifyManager() *notifyManager {
	return &notifyManager{
		queue:      make(chan notifyMessage, 64),
		httpClient: newDirectHTTPClient(15*time.Second, false),
		tlsConfigFn: func(serverName string) *tls.Config {
			return &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
		},
		svcActiveFn:   svcActive,
		svcCheckEvery: 60 * time.Second,
		svcDownCnt:    map[string]int{},
		svcAlerted:    map[string]bool{},
	}
}

var notifyMgr = newNotifyManager()

func (m *notifyManager) nodePrefix(c Config) string {
	name := nodeBaseName(c)
	if c.Domain != "" {
		return fmt.Sprintf("[%s | %s]", name, c.Domain)
	}
	return fmt.Sprintf("[%s]", name)
}

func (m *notifyManager) enqueue(event, title, body string) bool {
	c := configGet()
	n := effectiveNotifyConfig(c.Notify)
	if !n.Enabled || (!n.TGEnabled && !n.EmailEnabled) {
		return false
	}
	switch event {
	case "failover":
		if !n.OnFailover {
			return false
		}
	case "service":
		if !n.OnService {
			return false
		}
	case "cert":
		if !n.OnCertExpiry {
			return false
		}
	case "login_lock":
		if !n.OnLoginLock {
			return false
		}
	case "upgrade":
		if !n.OnUpgrade {
			return false
		}
	}
	select {
	case m.queue <- notifyMessage{Event: event, Title: title, Body: body}:
		return true
	default:
		log.Printf("notify: 发送队列已满，丢弃事件 %s (%s)", event, title)
		return false
	}
}

func failoverSubjectLabel(l LandingService) string {
	if strings.HasPrefix(l.ID, "svc-") {
		return fmt.Sprintf("代理服务：%s（端口 %d）", l.Name, l.Port)
	}
	return fmt.Sprintf("落地服务：%s（#%s，端口 %d）", l.Name, l.ID, l.Port)
}

func (m *notifyManager) EmitFailoverSwitch(l LandingService, fromName, toName, reason string) {
	c := configGet()
	title := fmt.Sprintf("%s 落地故障已自动转移", m.nodePrefix(c))
	body := fmt.Sprintf("%s\n切换方向：%s -> %s\n故障原因：%s\n时间：%s",
		failoverSubjectLabel(l), fromName, toName, reason, time.Now().Format("2006-01-02 15:04:05"))
	m.enqueue("failover", title, body)
}

func (m *notifyManager) EmitFailoverRecover(l LandingService, fromName, toName string, delayMS int64) {
	c := configGet()
	title := fmt.Sprintf("%s 落地节点已恢复回切", m.nodePrefix(c))
	body := fmt.Sprintf("%s\n回切方向：%s -> %s（延迟 %d ms）\n时间：%s",
		failoverSubjectLabel(l), fromName, toName, delayMS, time.Now().Format("2006-01-02 15:04:05"))
	m.enqueue("failover", title, body)
}

func (m *notifyManager) EmitFailoverAllDown(l LandingService, reason string) {
	c := configGet()
	title := fmt.Sprintf("%s 落地全部出口不可用", m.nodePrefix(c))
	body := fmt.Sprintf("%s\n状态：主节点与全部备用落地均探测失败\n最近错误：%s\n时间：%s",
		failoverSubjectLabel(l), reason, time.Now().Format("2006-01-02 15:04:05"))
	m.enqueue("failover", title, body)
}

func (m *notifyManager) EmitLoginLock(ip string, threshold, lockMin int) {
	c := configGet()
	title := fmt.Sprintf("%s 面板登录触发 IP 锁定", m.nodePrefix(c))
	body := fmt.Sprintf("触发 IP：%s\n连续失败：%d 次\n锁定时长：%d 分钟\n时间：%s",
		ip, threshold, lockMin, time.Now().Format("2006-01-02 15:04:05"))
	m.enqueue("login_lock", title, body)
}

func (m *notifyManager) SendTelegram(ctx context.Context, n NotifyConfig, title, body string) error {
	if err := validateTGConfig(n); err != nil {
		return err
	}
	chatIDs, err := parseChatIDs(n.TGChatID)
	if err != nil {
		return err
	}
	base := strings.TrimRight(strings.TrimSpace(n.TGAPIBase), "/")
	if base == "" {
		base = defaultTGAPIBase
	}
	text := title + "\n\n" + body
	endpoint := base + "/bot" + strings.TrimSpace(n.TGBotToken) + "/sendMessage"
	var errs []string
	for _, cid := range chatIDs {
		payload, _ := json.Marshal(map[string]any{
			"chat_id":                  cid,
			"text":                     text,
			"disable_web_page_preview": true,
		})
		reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			cancel()
			errs = append(errs, cid+": "+redactNotifyError(err.Error(), n.TGBotToken))
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := m.httpClient.Do(req)
		if err != nil {
			cancel()
			errs = append(errs, cid+": "+redactNotifyError(err.Error(), n.TGBotToken))
			continue
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		resp.Body.Close()
		cancel()
		var parsed struct {
			OK          bool   `json:"ok"`
			Description string `json:"description"`
		}
		_ = json.Unmarshal(respBody, &parsed)
		if resp.StatusCode != http.StatusOK || !parsed.OK {
			desc := parsed.Description
			if desc == "" {
				desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
			}
			errs = append(errs, cid+": "+redactNotifyError(desc, n.TGBotToken))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (m *notifyManager) SendEmail(ctx context.Context, n NotifyConfig, title, body string) error {
	n = effectiveNotifyConfig(n)
	if err := validateEmailConfig(n); err != nil {
		return err
	}
	from := strings.TrimSpace(n.EmailFrom)
	if from == "" {
		from = strings.TrimSpace(n.SMTPUser)
	}
	recipients, err := parseEmailRecipients(n.EmailTo)
	if err != nil {
		return err
	}
	host := strings.TrimSpace(n.SMTPHost)
	addr := net.JoinHostPort(host, strconv.Itoa(n.SMTPPort))
	mode := n.SMTPTLS
	useImplicitTLS := mode == "ssl" || (mode == "auto" && n.SMTPPort == 465)

	dialer := &net.Dialer{Timeout: 12 * time.Second}
	var conn net.Conn
	if useImplicitTLS {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: m.tlsConfigFn(host)}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return errors.New(redactNotifyError("连接 SMTP 失败: "+err.Error(), n.SMTPPass))
	}
	deadline := time.Now().Add(15 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return errors.New(redactNotifyError("初始化 SMTP 会话失败: "+err.Error(), n.SMTPPass))
	}
	defer client.Close()

	if !useImplicitTLS && mode != "none" {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(m.tlsConfigFn(host)); err != nil {
				return errors.New(redactNotifyError("SMTP STARTTLS 失败: "+err.Error(), n.SMTPPass))
			}
		} else {
			return errors.New("SMTP 服务器不支持 STARTTLS（为防明文泄露，auto/starttls 模式拒绝降级；如确需明文请显式选择「不加密」）")
		}
	}

	if strings.TrimSpace(n.SMTPUser) != "" || n.SMTPPass != "" {
		if ok, mechanisms := client.Extension("AUTH"); ok {
			upper := " " + strings.ToUpper(mechanisms) + " "
			var auth smtp.Auth
			switch {
			case strings.Contains(upper, " PLAIN "):
				if mode == "none" {
					auth = &plainAuthAllowUnencrypted{username: n.SMTPUser, password: n.SMTPPass}
				} else {
					auth = smtp.PlainAuth("", n.SMTPUser, n.SMTPPass, host)
				}
			case strings.Contains(upper, " LOGIN "):
				auth = &loginAuth{username: n.SMTPUser, password: n.SMTPPass}
			default:
				auth = smtp.PlainAuth("", n.SMTPUser, n.SMTPPass, host)
			}
			if err := client.Auth(auth); err != nil {
				return errors.New(redactNotifyError("SMTP 认证失败: "+err.Error(), n.SMTPPass))
			}
		}
	}

	if err := client.Mail(from); err != nil {
		return errors.New(redactNotifyError("SMTP MAIL FROM 失败: "+err.Error(), n.SMTPPass))
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return errors.New(redactNotifyError("SMTP RCPT TO 失败("+rcpt+"): "+err.Error(), n.SMTPPass))
		}
	}
	wc, err := client.Data()
	if err != nil {
		return errors.New(redactNotifyError("SMTP DATA 失败: "+err.Error(), n.SMTPPass))
	}
	if _, err := wc.Write(buildEmailPayload(from, recipients, title, body)); err != nil {
		_ = wc.Close()
		return errors.New(redactNotifyError("写入邮件正文失败: "+err.Error(), n.SMTPPass))
	}
	if err := wc.Close(); err != nil {
		return errors.New(redactNotifyError("提交邮件失败: "+err.Error(), n.SMTPPass))
	}
	_ = client.Quit()
	return nil
}

func (m *notifyManager) dispatch(ctx context.Context, msg notifyMessage) {
	n := effectiveNotifyConfig(configGet().Notify)
	if !n.Enabled {
		return
	}
	if n.TGEnabled {
		err := m.SendTelegram(ctx, n, msg.Title, msg.Body)
		if err != nil {
			log.Printf("notify[telegram] %s 失败: %v", msg.Event, err)
			recordNotifyLog(msg.Event, "telegram", msg.Title, false, err.Error())
		} else {
			recordNotifyLog(msg.Event, "telegram", msg.Title, true, "已发送")
		}
	}
	if n.EmailEnabled {
		err := m.SendEmail(ctx, n, msg.Title, msg.Body)
		if err != nil {
			log.Printf("notify[email] %s 失败: %v", msg.Event, err)
			recordNotifyLog(msg.Event, "email", msg.Title, false, err.Error())
		} else {
			recordNotifyLog(msg.Event, "email", msg.Title, true, "已发送")
		}
	}
}

func (m *notifyManager) Run(ctx context.Context) {
	go m.monitorLoop(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-m.queue:
			m.dispatch(ctx, msg)
		}
	}
}

func (m *notifyManager) monitorLoop(ctx context.Context) {
	// 启动后 12 秒首次检查升级结果与证书临期，避免阻塞启动阶段
	select {
	case <-ctx.Done():
		return
	case <-time.After(12 * time.Second):
	}
	m.checkUpgradeResult()
	m.checkCertExpiry()
	m.checkCoreServices()

	svcTicker := time.NewTicker(m.svcCheckEvery)
	certTicker := time.NewTicker(6 * time.Hour)
	defer svcTicker.Stop()
	defer certTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-svcTicker.C:
			m.checkCoreServices()
			m.checkUpgradeResult()
		case <-certTicker.C:
			m.checkCertExpiry()
		}
	}
}

func (m *notifyManager) checkCoreServices() {
	c := configGet()
	n := effectiveNotifyConfig(c.Notify)
	targets := map[string]bool{
		"sing-box": needSingBox(c),
		"caddy":    needCaddy(c),
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.svcBaseline {
		for unit, needed := range targets {
			if needed {
				st := m.svcActiveFn(unit)
				if st != "active" {
					m.svcDownCnt[unit] = 1
				}
			}
		}
		m.svcBaseline = true
		return
	}
	for unit, needed := range targets {
		if !needed {
			delete(m.svcDownCnt, unit)
			delete(m.svcAlerted, unit)
			continue
		}
		st := m.svcActiveFn(unit)
		if st == "active" {
			wasAlerted := m.svcAlerted[unit]
			m.svcDownCnt[unit] = 0
			m.svcAlerted[unit] = false
			if wasAlerted && n.Enabled && n.OnService {
				title := fmt.Sprintf("%s 服务已恢复：%s", m.nodePrefix(c), unit)
				body := fmt.Sprintf("服务：%s\n当前状态：active\n时间：%s", unit, time.Now().Format("2006-01-02 15:04:05"))
				m.enqueue("service", title, body)
			}
			continue
		}
		m.svcDownCnt[unit]++
		if m.svcDownCnt[unit] >= 2 && !m.svcAlerted[unit] {
			if n.Enabled && n.OnService {
				title := fmt.Sprintf("%s 服务运行异常：%s", m.nodePrefix(c), unit)
				body := fmt.Sprintf("服务：%s\n当前状态：%s\n建议检查：%s\n时间：%s",
					unit, st, adminCmdHint("logs "+unit), time.Now().Format("2006-01-02 15:04:05"))
				if m.enqueue("service", title, body) {
					m.svcAlerted[unit] = true
				}
			}
		}
	}
}

func (m *notifyManager) checkCertExpiry() {
	c := configGet()
	n := effectiveNotifyConfig(c.Notify)
	if !n.Enabled || !n.OnCertExpiry {
		return
	}
	info := certInfoFull(c)
	warnDays := n.CertDaysWarn
	var title, body string
	if errStr, ok := info["error"].(string); ok && errStr != "" {
		title = fmt.Sprintf("%s 证书状态异常", m.nodePrefix(c))
		body = fmt.Sprintf("域名：%s\n错误：%s\n时间：%s", c.Domain, errStr, time.Now().Format("2006-01-02 15:04:05"))
	} else if days, ok := info["days_left"].(int); ok && days <= warnDays {
		title = fmt.Sprintf("%s 证书即将到期（剩余 %d 天）", m.nodePrefix(c), days)
		body = fmt.Sprintf("域名：%s\n到期日期：%v\n剩余天数：%d 天（阈值 %d 天）\n证书模式：%s\n时间：%s",
			c.Domain, info["not_after"], days, warnDays, c.CertMode, time.Now().Format("2006-01-02 15:04:05"))
	} else {
		return
	}
	// 24 小时冷却防刷屏
	now := time.Now().Unix()
	if lastStr := kvGet("last_cert_alert_at"); lastStr != "" {
		if lastTS, err := strconv.ParseInt(lastStr, 10, 64); err == nil && now-lastTS < 86400 {
			return
		}
	}
	if m.enqueue("cert", title, body) {
		kvSet("last_cert_alert_at", strconv.FormatInt(now, 10))
	}
}

func (m *notifyManager) checkUpgradeResult() {
	c := configGet()
	n := effectiveNotifyConfig(c.Notify)
	if !n.Enabled || !n.OnUpgrade {
		return
	}
	data, err := os.ReadFile(upgradeResultPath)
	if err != nil {
		return
	}
	var rec upgradeResult
	if json.Unmarshal(data, &rec) != nil || rec.TaskID == "" || (rec.Result != "success" && rec.Result != "failed") {
		return
	}
	// 仅通知最近 1 小时内完成且未通知过的任务，避免首次启用时翻出陈年旧记录
	if rec.FinishedAt <= 0 || time.Now().Unix()-rec.FinishedAt > 3600 {
		return
	}
	if kvGet("last_upgrade_notified") == rec.TaskID {
		return
	}
	statusText := "成功"
	if rec.Result == "failed" {
		statusText = "失败（已尝试回滚）"
	}
	title := fmt.Sprintf("%s 系统升级%s", m.nodePrefix(c), statusText)
	body := fmt.Sprintf("结果：%s\n当前运行版本：v%s\n任务 ID：%s\n完成时间：%s",
		statusText, strings.TrimPrefix(version, "v"), rec.TaskID,
		time.Unix(rec.FinishedAt, 0).Format("2006-01-02 15:04:05"))
	if m.enqueue("upgrade", title, body) {
		kvSet("last_upgrade_notified", rec.TaskID)
	}
}

// ===================== SQLite 通知日志与 KV 状态 =====================

func recordNotifyLog(event, channel, title string, ok bool, detail string) {
	if db == nil {
		return
	}
	okInt := 0
	if ok {
		okInt = 1
	}
	_, _ = db.Exec(
		`INSERT INTO notify_logs(created, event, channel, title, ok, detail) VALUES(?,?,?,?,?,?)`,
		time.Now().Unix(), event, channel, title, okInt, detail,
	)
	_, _ = db.Exec(
		`DELETE FROM notify_logs WHERE id NOT IN (SELECT id FROM notify_logs ORDER BY id DESC LIMIT ?)`,
		maxNotifyLogs,
	)
}

func listNotifyLogs(limit int) []notifyLogEntry {
	out := []notifyLogEntry{}
	if db == nil {
		return out
	}
	if limit < 1 || limit > maxNotifyLogs {
		limit = 20
	}
	rows, err := db.Query(`SELECT id, created, event, channel, title, ok, detail FROM notify_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var e notifyLogEntry
		var okInt int
		if rows.Scan(&e.ID, &e.Created, &e.Event, &e.Channel, &e.Title, &okInt, &e.Detail) == nil {
			e.OK = okInt != 0
			out = append(out, e)
		}
	}
	return out
}

func kvGet(k string) string {
	if db == nil {
		return ""
	}
	var v string
	if err := db.QueryRow(`SELECT v FROM kv_state WHERE k=?`, k).Scan(&v); err != nil {
		return ""
	}
	return v
}

func kvSet(k, v string) {
	if db == nil {
		return
	}
	_, _ = db.Exec(
		`INSERT INTO kv_state(k, v, updated) VALUES(?,?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v, updated=excluded.updated`,
		k, v, time.Now().Unix(),
	)
}

// ===================== HTTP API =====================

type notifyPatch struct {
	Enabled      *bool   `json:"enabled"`
	OnFailover   *bool   `json:"on_failover"`
	OnService    *bool   `json:"on_service"`
	OnCertExpiry *bool   `json:"on_cert_expiry"`
	OnLoginLock  *bool   `json:"on_login_lock"`
	OnUpgrade    *bool   `json:"on_upgrade"`
	CertDaysWarn *int    `json:"cert_days_warn"`
	TGEnabled    *bool   `json:"tg_enabled"`
	TGBotToken   *string `json:"tg_bot_token"`
	ClearTGToken bool    `json:"clear_tg_token"`
	TGChatID     *string `json:"tg_chat_id"`
	TGAPIBase    *string `json:"tg_api_base"`
	EmailEnabled *bool   `json:"email_enabled"`
	SMTPHost     *string `json:"smtp_host"`
	SMTPPort     *int    `json:"smtp_port"`
	SMTPTLS      *string `json:"smtp_tls"`
	SMTPUser     *string `json:"smtp_user"`
	SMTPPass     *string `json:"smtp_pass"`
	ClearSMTP    bool    `json:"clear_smtp_pass"`
	EmailFrom    *string `json:"email_from"`
	EmailTo      *string `json:"email_to"`
}

func applyNotifyPatch(base NotifyConfig, p notifyPatch) NotifyConfig {
	n := effectiveNotifyConfig(base)
	n.Configured = true
	if p.Enabled != nil {
		n.Enabled = *p.Enabled
	}
	if p.OnFailover != nil {
		n.OnFailover = *p.OnFailover
	}
	if p.OnService != nil {
		n.OnService = *p.OnService
	}
	if p.OnCertExpiry != nil {
		n.OnCertExpiry = *p.OnCertExpiry
	}
	if p.OnLoginLock != nil {
		n.OnLoginLock = *p.OnLoginLock
	}
	if p.OnUpgrade != nil {
		n.OnUpgrade = *p.OnUpgrade
	}
	if p.CertDaysWarn != nil {
		n.CertDaysWarn = *p.CertDaysWarn
	}
	if p.TGEnabled != nil {
		n.TGEnabled = *p.TGEnabled
	}
	if p.ClearTGToken {
		n.TGBotToken = ""
	} else if p.TGBotToken != nil && strings.TrimSpace(*p.TGBotToken) != "" {
		n.TGBotToken = strings.TrimSpace(*p.TGBotToken)
	}
	if p.TGChatID != nil {
		n.TGChatID = strings.TrimSpace(*p.TGChatID)
	}
	if p.TGAPIBase != nil {
		n.TGAPIBase = strings.TrimSpace(*p.TGAPIBase)
	}
	if p.EmailEnabled != nil {
		n.EmailEnabled = *p.EmailEnabled
	}
	if p.SMTPHost != nil {
		n.SMTPHost = strings.TrimSpace(*p.SMTPHost)
	}
	if p.SMTPPort != nil {
		n.SMTPPort = *p.SMTPPort
	}
	if p.SMTPTLS != nil {
		n.SMTPTLS = strings.ToLower(strings.TrimSpace(*p.SMTPTLS))
	}
	if p.SMTPUser != nil {
		n.SMTPUser = strings.TrimSpace(*p.SMTPUser)
	}
	if p.ClearSMTP {
		n.SMTPPass = ""
	} else if p.SMTPPass != nil && *p.SMTPPass != "" {
		n.SMTPPass = *p.SMTPPass
	}
	if p.EmailFrom != nil {
		n.EmailFrom = strings.TrimSpace(*p.EmailFrom)
	}
	if p.EmailTo != nil {
		n.EmailTo = strings.TrimSpace(*p.EmailTo)
	}
	return n
}

func notifyToMap(raw NotifyConfig) map[string]any {
	n := effectiveNotifyConfig(raw)
	return map[string]any{
		"configured":     raw.Configured,
		"enabled":        n.Enabled,
		"on_failover":    n.OnFailover,
		"on_service":     n.OnService,
		"on_cert_expiry": n.OnCertExpiry,
		"on_login_lock":  n.OnLoginLock,
		"on_upgrade":     n.OnUpgrade,
		"cert_days_warn": n.CertDaysWarn,
		"tg_enabled":     n.TGEnabled,
		"has_tg_token":   strings.TrimSpace(n.TGBotToken) != "",
		"tg_chat_id":     n.TGChatID,
		"tg_api_base":    n.TGAPIBase,
		"email_enabled":  n.EmailEnabled,
		"smtp_host":      n.SMTPHost,
		"smtp_port":      n.SMTPPort,
		"smtp_tls":       n.SMTPTLS,
		"smtp_user":      n.SMTPUser,
		"has_smtp_pass":  n.SMTPPass != "",
		"email_from":     n.EmailFrom,
		"email_to":       n.EmailTo,
		"history":        listNotifyLogs(20),
	}
}

func notifyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		c := configGet()
		jwrite(w, 200, notifyToMap(c.Notify))
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var p notifyPatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	c := configGet()
	nextNotify := applyNotifyPatch(c.Notify, p)
	if err := validateNotifyConfig(nextNotify); err != nil {
		jerr(w, 400, err.Error())
		return
	}
	c.Notify = nextNotify
	if err := configSet(c); err != nil {
		jerr(w, 500, "保存提醒配置失败: "+err.Error())
		return
	}
	resp := notifyToMap(c.Notify)
	resp["ok"] = true
	jwrite(w, 200, resp)
}

func notifyTestHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct {
		Channel string `json:"channel"`
		notifyPatch
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	ch := strings.ToLower(strings.TrimSpace(b.Channel))
	if ch == "" {
		ch = "all"
	}
	if ch != "telegram" && ch != "email" && ch != "all" {
		jerr(w, 400, "channel 必须为 telegram / email / all")
		return
	}
	c := configGet()
	n := applyNotifyPatch(c.Notify, b.notifyPatch)
	title := fmt.Sprintf("%s 测试提醒", notifyMgr.nodePrefix(c))
	body := fmt.Sprintf("这是一条来自 ANS-GO v%s 后台的测试提醒。\n域名：%s\n时间：%s",
		strings.TrimPrefix(version, "v"), c.Domain, time.Now().Format("2006-01-02 15:04:05"))

	results := map[string]any{}
	anyTested := false
	anyFailed := false
	var errMsgs []string

	if ch == "telegram" || (ch == "all" && n.TGEnabled) {
		anyTested = true
		if err := notifyMgr.SendTelegram(r.Context(), n, title, body); err != nil {
			anyFailed = true
			results["telegram"] = map[string]any{"ok": false, "error": err.Error()}
			errMsgs = append(errMsgs, "Telegram: "+err.Error())
			recordNotifyLog("test", "telegram", title, false, err.Error())
		} else {
			results["telegram"] = map[string]any{"ok": true}
			recordNotifyLog("test", "telegram", title, true, "测试发送成功")
		}
	}
	if ch == "email" || (ch == "all" && n.EmailEnabled) {
		anyTested = true
		if err := notifyMgr.SendEmail(r.Context(), n, title, body); err != nil {
			anyFailed = true
			results["email"] = map[string]any{"ok": false, "error": err.Error()}
			errMsgs = append(errMsgs, "邮箱: "+err.Error())
			recordNotifyLog("test", "email", title, false, err.Error())
		} else {
			results["email"] = map[string]any{"ok": true}
			recordNotifyLog("test", "email", title, true, "测试发送成功")
		}
	}
	if !anyTested {
		jerr(w, 400, "请先启用至少一个提醒渠道（Telegram 或邮箱）")
		return
	}
	if anyFailed {
		jwrite(w, 500, map[string]any{
			"ok":      false,
			"error":   strings.Join(errMsgs, "；"),
			"results": results,
			"history": listNotifyLogs(20),
		})
		return
	}
	jwrite(w, 200, map[string]any{
		"ok":      true,
		"results": results,
		"history": listNotifyLogs(20),
	})
}
