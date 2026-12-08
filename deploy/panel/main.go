package main

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

// ===================== 配置 =====================

const (
	defCertDir = "/etc/ssl/ansgo"
)

// confPath / secretsPath 设为变量而非常量，便于测试覆盖路径（生产运行时值不变）。
var (
	confPath    = "/etc/ansgo/panel.json"
	secretsPath = "/etc/ansgo/secrets.env"
)

type Config struct {
	Domain             string `json:"domain"`
	ServerIP           string `json:"server_ip"` // v1.5.18：用户手动填写的公网 IP（VPC 网络下 UDP 探测只能拿内网，此字段优先级最高）
	PanelPort          int    `json:"panel_port"`
	PanelTitle         string `json:"panel_title"`
	URLPath            string `json:"url_path"`
	AdminUser          string `json:"admin_user"`
	AdminPassHash      string `json:"admin_pass_hash"`
	SessionHours       int    `json:"session_hours"`
	LoginLockThreshold int    `json:"login_lock_threshold"`
	LoginLockMinutes   int    `json:"login_lock_minutes"`
	SSPort             int    `json:"ss_port"`
	SSMethod           string `json:"ss_method"`
	AnyTLSPort         int    `json:"anytls_port"`
	SocksPort          int    `json:"socks_port"`
	NaivePort          int    `json:"naive_port"`
	DisguisePanel      string `json:"disguise_panel"`
	DisguiseNaive      string `json:"disguise_naive"`
	// 服务开关（面板内按需安装；"true"/"false" 字符串兼容 genconf 与旧部署）
	SvcSSEnabled     string         `json:"svc_ss_enabled"`
	SvcAnyTLSEnabled string         `json:"svc_anytls_enabled"`
	SvcSocksEnabled  string         `json:"svc_socks_enabled"`
	SvcNaiveEnabled  string         `json:"svc_naive_enabled"`
	// 多端口代理服务实例列表（services_schema=1；支持同协议或不同协议配置多个独立端口）
	Services       []ProxyService `json:"services"`
	ServicesSchema int            `json:"services_schema,omitempty"`
	ServiceNextID  int            `json:"service_next_id,omitempty"`
	// v1.5.10: caddy_enable=false 表示 --no-caddy 模式（caddy 不跑 80/443 伪装站）
	//   空字符串视为 true（兼容旧部署）
	CaddyEnable string `json:"caddy_enable"`
	// v1.5.26: 多落地服务（替代旧的 group2_*/ss_landing_* 扁平字段）。
	//   每个落地服务 = 一个 anytls 入站 + 可选一个远端出站（SS/SOCKS5）。
	//   旧的 group2_enabled/anytls2_port/naive2_port/ss_landing_* 由 upgrade.sh
	//   迁移为 landings[0]，迁移后这些旧字段从 panel.json 移除。
	Landings       []LandingService `json:"landings"`
	LandingsSchema int              `json:"landings_schema"`
	LandingNextID  int              `json:"landing_next_id"`
	SingBoxAPIPort int              `json:"singbox_api_port,omitempty"`
	Notify         NotifyConfig     `json:"notify,omitempty"`
	TrustedProxy        string           `json:"trusted_proxy"`
	AutoUpgrade         string           `json:"auto_upgrade"`
	BackupKeep          int              `json:"backup_keep"`
	FirewallAutoSync    string           `json:"firewall_auto_sync,omitempty"`
	FirewallAutoCleanup string           `json:"firewall_auto_cleanup,omitempty"`
	FirewallPolicies    []FirewallPolicy `json:"firewall_policies,omitempty"`
	// 证书来源：cert_mode="acme"(默认) 走 cert_dir/fullchain.pem+privkey.pem；
	// "manual" 用 cert_fullchain/cert_privkey 两个绝对路径（与 acme 二选一）
	CertMode          string `json:"cert_mode"`
	CertDir           string `json:"cert_dir"`
	CertFullchain     string `json:"cert_fullchain"`
	CertPrivkey       string `json:"cert_privkey"`
	CertHostFullchain string `json:"cert_host_fullchain"`
	CertHostPrivkey   string `json:"cert_host_privkey"`

	// Dynu DNS-01 API Key + acme 注册邮箱（0600 root-only）。
	// 凭证写入 acme.sh 的 account.conf，续期 cron 无需再传环境变量。
	DynuAPIKey string `json:"dynu_api_key"`
	AcmeEmail  string `json:"acme_email"`
	DBPath     string `json:"db_path"`
}

// FirewallPolicy 记录单个非受保护端口的自定义来源 IP 放行策略。
// Sources 为空表示放行全部来源（Any）；非空时仅放行所列 IPv4/IPv6 地址或 CIDR 网段。
type FirewallPolicy struct {
	Port    int      `json:"port"`
	Proto   string   `json:"proto"` // "tcp" | "udp" | "both"
	Sources []string `json:"sources,omitempty"`
	Comment string   `json:"comment,omitempty"`
}

// ProxyService 描述单个代理服务监听实例（支持同协议多端口，sing-box 协议支持绑定主落地与兜底落地）。
// 默认 4 个基础槽位沿用固定 ID（"anytls"|"naive"|"ss"|"socks"）以兼容历史 secrets.env 键名；
// 用户新增的多端口实例使用单调递增数字 ID（"1","2",...），凭证以 SVC_<id>_* 存放。
type ProxyService struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Name        string   `json:"name"`
	Enabled     bool     `json:"enabled"`
	Port        int      `json:"port"`
	Method      string   `json:"method,omitempty"`
	Disguise    string   `json:"disguise,omitempty"`
	LandingID   string   `json:"landing_id,omitempty"`
	FailoverIDs []string `json:"failover_ids,omitempty"`
}

// 两套远端配置按值保存；兼容镜像只供旧调用方读取，不落盘。
type RemoteSS struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Method   string `json:"method"`
	Password string `json:"password"`
}
type RemoteSocks struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
}
// FailoverRemote 仅用于反序列化旧版（v1.7.1–v1.7.5）panel.json 的内联 failover_remotes，
// 升级迁移时自动拆分为独立纯备用落地服务后不再落盘。
type FailoverRemote struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Type     string `json:"type"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Method   string `json:"method,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password,omitempty"`
}
type LandingService struct {
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Enabled         bool             `json:"enabled"`
	Port            int              `json:"port"`
	RemoteEnabled   bool             `json:"remote_enabled"`
	RemoteType      string           `json:"remote_type"`
	RemoteSS        RemoteSS         `json:"remote_ss"`
	RemoteSocks     RemoteSocks      `json:"remote_socks"`
	FailoverIDs     []string         `json:"failover_ids,omitempty"`
	FailoverID      string           `json:"failover_id,omitempty"`
	FailoverRemotes []FailoverRemote `json:"failover_remotes,omitempty"`
	RemoteHost      string           `json:"-"`
	RemotePort      int              `json:"-"`
	RemoteMethod    string           `json:"-"`
	RemotePassword  string           `json:"-"`
	RemoteUser      string           `json:"-"`
}

var (
	cfg                Config
	cfgMu              sync.RWMutex
	txInFlight         bool
	txCommittedSecrets map[string]string
	db                 *sql.DB
	version            = "1.13.0"
	configChangeMu     sync.Mutex
	loginSlots         = make(chan struct{}, 4)
	credEpoch          atomic.Int64
	portProbeFn        = defaultCheckExternalPortAvailable
)

func defaultCheckExternalPortAvailable(port int) error {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return fmt.Errorf("端口 %d 已被宿主机其他进程占用（%v）", port, err)
	}
	_ = ln.Close()
	return nil
}

func loadConfig() (Config, error) {
	var c Config
	data, err := os.ReadFile(confPath)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, err
	}
	if c.BackupKeep < 1 {
		c.BackupKeep = 5
	}
	// 默认值兜底
	if c.PanelTitle == "" {
		c.PanelTitle = "ANS-GO 管理面板"
	}
	if c.SocksPort <= 0 {
		c.SocksPort = 10808
	}
	if c.SSMethod == "" {
		c.SSMethod = "2022-blake3-aes-128-gcm"
	}
	if c.SvcSocksEnabled == "" {
		c.SvcSocksEnabled = "false"
	}
	if c.SessionHours <= 0 {
		c.SessionHours = 8
	}
	if c.LoginLockThreshold <= 0 {
		c.LoginLockThreshold = 5
	}
	if c.LoginLockMinutes <= 0 {
		c.LoginLockMinutes = 10
	}
	if c.DisguisePanel == "" {
		c.DisguisePanel = "proxy:https://example.com"
	}
	if c.DisguiseNaive == "" {
		c.DisguiseNaive = "proxy:https://example.com"
	}
	// 服务开关默认：旧配置无字段时视为已启用（向后兼容现有部署）
	if c.SvcSSEnabled == "" {
		c.SvcSSEnabled = "true"
	}
	if c.SvcAnyTLSEnabled == "" {
		c.SvcAnyTLSEnabled = "true"
	}
	if c.SvcNaiveEnabled == "" {
		c.SvcNaiveEnabled = "true"
	}
	if c.CaddyEnable == "" {
		c.CaddyEnable = "true" // 兼容旧部署：未设字段视为 caddy 启用
	}
	if c.CertDir == "" {
		c.CertDir = defCertDir
	}
	if c.CertMode == "" {
		c.CertMode = "acme"
	}
	if c.DBPath == "" {
		c.DBPath = "/etc/ansgo/sessions.db"
	}
	c.URLPath = normalizePath(c.URLPath)
	return c, nil
}

func saveConfig(c Config) error {
	c.URLPath = normalizePath(c.URLPath)
	if c.ServicesSchema >= 1 && c.Services == nil {
		c.Services = []ProxyService{}
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWrite(confPath, data)
}

// certPaths 返回面板（及其他服务通过此函数同样口径读取）应使用的证书/私钥完整路径。
// manual 模式且两路径都已配置 -> 用绝对路径；否则回退到 cert_dir/fullchain.pem + privkey.pem。
// 全项目所有证书引用点（main.go / handlers.go / ansgo-genconf / ansgo-cert-reload）均按此语义读取。
func certPaths(c Config) (fullchain, privkey string) {
	if c.CertMode == "manual" && c.CertFullchain != "" && c.CertPrivkey != "" {
		return c.CertFullchain, c.CertPrivkey
	}
	return filepath.Join(c.CertDir, "fullchain.pem"), filepath.Join(c.CertDir, "privkey.pem")
}

// normalizePath: 形如 /xxxx/（首尾斜杠）
func normalizePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		p = "/admin"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p = p + "/"
	}
	return p
}

// validateURLPath 严格校验面板 URL 路径，拒绝查询串(?)、片段(#)、反斜杠、百分号编码、
// 空白/控制字符及 .. 越级段，确保浏览器请求路径与服务端 r.URL.Path 精确往返匹配。
func validateURLPath(raw string) (string, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "URL 路径不能为空"
	}
	if len(trimmed) > 128 {
		return "", "URL 路径长度不得超过 128 字符"
	}
	if strings.ContainsAny(trimmed, "?#\\%;\"'<> \t\r\n") || hasControlOrSpace(trimmed) {
		return "", "URL 路径仅允许字母、数字、/、-、_、.，不能包含 ?、#、%、空白或特殊字符"
	}
	norm := normalizePath(trimmed)
	if strings.Contains(norm, "//") {
		return "", "URL 路径不能包含连续斜杠 //"
	}
	for _, seg := range strings.Split(strings.Trim(norm, "/"), "/") {
		if seg == "" {
			continue
		}
		if seg == "." || seg == ".." {
			return "", "URL 路径不能包含 . 或 .. 路径段"
		}
		for _, r := range seg {
			ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.'
			if !ok {
				return "", "URL 路径仅允许字母、数字、/、-、_、."
			}
		}
	}
	return norm, ""
}

func nodeBaseName(c Config) string {
	title := strings.TrimSpace(c.PanelTitle)
	if title == "" || title == "ANS-GO 管理面板" {
		return "Manage"
	}
	return title
}

func panelDisplayTitle(c Config) string {
	return nodeBaseName(c) + "_ANS"
}

func safeFragmentPart(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Manage"
	}
	var b strings.Builder
	for _, r := range s {
		switch r {
		case ' ', '\t', '\n', '\r', '#', '?', '/', '\\', '&', '<', '>', '"', '\'':
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func nodeFragment(c Config, suffix string) string {
	return safeFragmentPart(nodeBaseName(c)) + "-" + safeFragmentPart(suffix)
}

func configGet() Config {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	return cloneConfig(cfg)
}

func cloneStringMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// configAndSecretsSnapshot 在同一 cfgMu 读锁下返回一致的已提交配置与密钥快照；
// 若写事务正在进行，返回事务开始前的已提交密钥快照，避免旧配置混读新密钥。
func configAndSecretsSnapshot() (Config, map[string]string) {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	c := cloneConfig(cfg)
	if txInFlight && txCommittedSecrets != nil {
		return c, cloneStringMap(txCommittedSecrets)
	}
	return c, readSecretsFileUnlocked()
}

func configSet(c Config) error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if err := saveConfig(c); err != nil {
		return err
	}
	cfg = cloneConfig(c)
	return nil
}

// maybeAutoProbeServerIP 启动链路的自动探测编排（main 在 DB 初始化后调用）：
// server_ip 为空才异步探测，已有值不探测不覆盖，失败不阻塞启动。
func maybeAutoProbeServerIP(c Config) {
	if strings.TrimSpace(c.ServerIP) == "" {
		go autoProbeServerIPOnStartup()
	}
}

// settingsApplyFrom 把「设置页可编辑字段」从 src 覆盖到 dst，其余字段以 dst 为准。
// serverIPSubmitted=false（请求未携带 server_ip 字段）时跳过 ServerIP，
// 不触碰最新值——否则请求处理期间（bcrypt 等耗时步骤）并发落盘的
// 自动探测结果会被旧快照回写清掉（丢失更新）。
func settingsApplyFrom(dst *Config, src Config, serverIPSubmitted bool) {
	dst.URLPath = src.URLPath
	dst.PanelTitle = src.PanelTitle
	dst.SessionHours = src.SessionHours
	dst.AdminUser = src.AdminUser
	dst.AdminPassHash = src.AdminPassHash
	dst.PanelPort = src.PanelPort
	dst.LoginLockThreshold = src.LoginLockThreshold
	dst.LoginLockMinutes = src.LoginLockMinutes
	dst.BackupKeep = src.BackupKeep
	dst.DisguisePanel = src.DisguisePanel
	dst.DisguiseNaive = src.DisguiseNaive
	if serverIPSubmitted {
		dst.ServerIP = src.ServerIP
	}
}

// configSetApplySettings 设置页保存的锁内重放落盘：
// base = 锁内最新内存配置（cloneConfig），只覆盖设置页拥有的字段，
// tmp+rename 原子写盘，失败时内存 cfg 不变。
func configSetApplySettings(src Config, serverIPSubmitted bool) error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	next := cloneConfig(cfg)
	settingsApplyFrom(&next, src, serverIPSubmitted)
	if err := saveConfig(next); err != nil {
		return err
	}
	cfg = next
	return nil
}

// configSetServerIPIfEmpty 配置锁内检查 server_ip 仍为空才写入（探测期间用户
// 已保存则放弃）；base 为锁内最新 cfg 的深拷贝，只改 ServerIP 一个字段；
// saveConfig tmp+rename 原子替换，失败时内存 cfg 不变。
func configSetServerIPIfEmpty(ip string) (bool, error) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	cfgMu.Lock()
	defer cfgMu.Unlock()
	if strings.TrimSpace(cfg.ServerIP) != "" {
		return false, nil
	}
	updated := cloneConfig(cfg)
	updated.ServerIP = ip
	if err := saveConfig(updated); err != nil {
		return false, err
	}
	cfg = updated
	return true, nil
}

// ===================== SQLite 存储 =====================

func initDB(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	// 先以私有权限创建，SQLite 派生的 WAL/SHM 也会继承数据库权限。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	f.Close()
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0600); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	d, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	d.SetMaxOpenConns(1)
	if _, err = d.Exec("PRAGMA busy_timeout=5000"); err != nil {
		d.Close()
		return err
	}
	// 开启 WAL 模式并降低单次提交 fsync 开销，减少高并发会话/通知写入延迟。
	_, _ = d.Exec("PRAGMA journal_mode=WAL")
	_, _ = d.Exec("PRAGMA synchronous=NORMAL")
	db = d
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS sessions (
		token TEXT PRIMARY KEY, ip TEXT, created INTEGER, expires INTEGER)`)
	if err != nil {
		return err
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS lockout (
		ip TEXT PRIMARY KEY, fails INTEGER, locked_until INTEGER, updated INTEGER NOT NULL DEFAULT 0)`)
	if err != nil {
		return err
	}
	// 旧会话库原地补列；只忽略明确的重复列错误。
	if _, err := db.Exec("ALTER TABLE lockout ADD COLUMN updated INTEGER NOT NULL DEFAULT 0"); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		d.Close()
		return err
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS sessions_expires ON sessions(expires);
 CREATE INDEX IF NOT EXISTS lockout_expires ON lockout(locked_until);
 CREATE INDEX IF NOT EXISTS lockout_updated ON lockout(updated);`)
	if err != nil {
		return err
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS notify_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created INTEGER NOT NULL,
		event TEXT NOT NULL,
		channel TEXT NOT NULL,
		title TEXT NOT NULL,
		ok INTEGER NOT NULL,
		detail TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS notify_logs_created ON notify_logs(created);
	CREATE TABLE IF NOT EXISTS kv_state (
		k TEXT PRIMARY KEY,
		v TEXT NOT NULL,
		updated INTEGER NOT NULL
	);`)
	return err
}

// ---- 会话 ----
func sessionCreate(ip string, hours int) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	now := time.Now()
	_, err := db.Exec("INSERT INTO sessions(token,ip,created,expires) VALUES(?,?,?,?)",
		tok, ip, now.Unix(), now.Add(time.Duration(hours)*time.Hour).Unix())
	return tok, err
}

func sessionValid(tok string) bool {
	if tok == "" {
		return false
	}
	var expires int64
	err := db.QueryRow("SELECT expires FROM sessions WHERE token=?", tok).Scan(&expires)
	if err != nil {
		return false
	}
	if time.Now().Unix() > expires {
		db.Exec("DELETE FROM sessions WHERE token=?", tok)
		return false
	}
	return true
}

func sessionDelete(tok string) { db.Exec("DELETE FROM sessions WHERE token=?", tok) }

func sessionDeleteAll() {
	if db != nil {
		_, _ = db.Exec("DELETE FROM sessions")
	}
}

// ---- 登录锁定（按 IP）----
func lockStatus(ip string) (fails int, lockedUntil int64) {
	db.QueryRow("SELECT fails, locked_until FROM lockout WHERE ip=?", ip).Scan(&fails, &lockedUntil)
	return
}

func lockRecordFail(ip string, threshold, lockMin int) (bool, error) {
	now := time.Now().Unix()
	var until int64
	initialUntil := int64(0)
	if threshold <= 1 {
		initialUntil = now + int64(lockMin)*60
	}
	err := db.QueryRow(`INSERT INTO lockout(ip,fails,locked_until,updated) VALUES(?,1,?,?)
 ON CONFLICT(ip) DO UPDATE SET
 fails=CASE WHEN (locked_until>0 AND locked_until<=?) OR updated<? THEN 1 ELSE fails+1 END,
 locked_until=CASE WHEN (CASE WHEN (locked_until>0 AND locked_until<=?) OR updated<? THEN 1 ELSE fails+1 END)>=? THEN ? ELSE 0 END,
 updated=excluded.updated
 RETURNING locked_until`, ip, initialUntil, now, now, now-3600, now, now-3600, threshold, now+int64(lockMin)*60).Scan(&until)
	return until > now, err
}

func lockReset(ip string) { db.Exec("DELETE FROM lockout WHERE ip=?", ip) }

func isTrustedProxyAddr(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func clientIP(r *http.Request) string {
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	if configGet().TrustedProxy == "true" && isTrustedProxyAddr(remoteHost) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			var ips []net.IP
			for _, part := range strings.Split(xff, ",") {
				if ip := net.ParseIP(strings.TrimSpace(part)); ip != nil {
					ips = append(ips, ip)
				}
			}
			if len(ips) > 0 {
				// 从右往左取第一个非回环/非私网 IP，防客户端伪造左侧 X-Forwarded-For。
				for i := len(ips) - 1; i >= 0; i-- {
					if !ips[i].IsLoopback() && !ips[i].IsPrivate() {
						return ips[i].String()
					}
				}
				// 全为回环/私网地址时取最左侧有效 IP。
				return ips[0].String()
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if ip := net.ParseIP(xri); ip != nil {
				return ip.String()
			}
		}
	}
	return remoteHost
}

func setSessionCookie(w http.ResponseWriter, tok string, hours int, urlPath string) {
	p := normalizePath(urlPath)
	// 先清除旧版 Path=/ 的根路径会话 Cookie，再下发限定面板路径的新 Cookie，
	// 既避免访问同域 :443 伪装反代时泄露给上游，又保证客户端最后收到的是有效新令牌。
	if p != "/" {
		http.SetCookie(w, &http.Cookie{
			Name: "bv_sess", Value: "", Path: "/", HttpOnly: true,
			Secure: true, SameSite: http.SameSiteStrictMode,
			MaxAge: -1,
		})
	}
	http.SetCookie(w, &http.Cookie{
		Name: "bv_sess", Value: tok, Path: p, HttpOnly: true,
		Secure: true, SameSite: http.SameSiteStrictMode,
		MaxAge: hours * 3600,
	})
}

func clearSessionCookie(w http.ResponseWriter, urlPath string) {
	p := normalizePath(urlPath)
	http.SetCookie(w, &http.Cookie{Name: "bv_sess", Value: "", Path: p, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	if p != "/" {
		http.SetCookie(w, &http.Cookie{Name: "bv_sess", Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	}
}

func jwrite(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func jerr(w http.ResponseWriter, code int, msg string) {
	jwrite(w, code, map[string]string{"error": msg})
}

func checkSameOriginStateChange(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
		if sfs != "same-origin" && sfs != "none" {
			return false
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

// 鉴权中间件：未登录返回 401（前端据此跳登录），状态变更请求校验同源防 CSRF
func requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie("bv_sess")
		if err != nil || !sessionValid(c.Value) {
			jerr(w, http.StatusUnauthorized, "未登录或会话过期")
			return
		}
		if !checkSameOriginStateChange(r) {
			jerr(w, http.StatusForbidden, "拒绝跨站状态变更请求")
			return
		}
		next(w, r)
	}
}

// ===================== 自重启（改端口/路径/账号后）=====================

var restartMu sync.Mutex
var restartPending bool

func scheduleSelfRestart(seconds int) {
	restartMu.Lock()
	defer restartMu.Unlock()
	if restartPending {
		return
	}
	restartPending = true
	go func() {
		out, err := command("systemd-run", fmt.Sprintf("--unit=ansgo-panel-restart-%d", time.Now().UnixNano()), "--collect", "--timer-property=RemainAfterElapse=no", fmt.Sprintf("--on-active=%ds", seconds), "/bin/sh", "-c", "/bin/systemctl reset-failed ansgo-panel 2>/dev/null; exec /bin/systemctl restart ansgo-panel").CombinedOutput()
		if err != nil {
			log.Printf("安排面板重启失败: %v: %s", err, out)
			restartMu.Lock()
			restartPending = false
			restartMu.Unlock()
		}
	}()
}

// ===================== main =====================

func main() {
	// CLI 子模式: -setpass <明文> 或 -setpass-stdin -> bcrypt 写入 config 并撤销旧会话
	setpass := flag.String("setpass", "", "设置面板密码（明文），写入 bcrypt hash 到 config.json 后退出")
	setpassStdin := flag.Bool("setpass-stdin", false, "从标准输入读取新面板密码（避免暴露在进程参数中），写入 bcrypt hash 后退出")
	flag.Parse()

	if *setpassStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			fmt.Fprintln(os.Stderr, "读取密码失败:", err)
			os.Exit(1)
		}
		pw := strings.TrimRight(string(raw), "\r\n")
		if pw == "" {
			fmt.Fprintln(os.Stderr, "setpass-stdin 失败: 密码不能为空")
			os.Exit(1)
		}
		if err := cliSetPass(pw); err != nil {
			fmt.Fprintln(os.Stderr, "setpass 失败:", err)
			os.Exit(1)
		}
		return
	}

	if *setpass != "" {
		if err := cliSetPass(*setpass); err != nil {
			fmt.Fprintln(os.Stderr, "setpass 失败:", err)
			os.Exit(1)
		}
		return
	}

	c, err := loadConfig()
	if err != nil {
		log.Fatalf("读取配置失败 %s: %v", confPath, err)
	}
	// schema 迁移：落地服务（v1->v3 自动拆分内联兜底）+ 代理服务多端口模型（services_schema=1）。
	needSave := false
	if migrated, newIDs := migrateLandingsWithSplit(&c); migrated {
		for _, id := range newIDs {
			if _, _, found := readLandingSecrets(id); !found {
				if err := generateLandingSecrets(id); err != nil {
					log.Fatalf("落地服务迁移生成密钥失败 (#%s): %v", id, err)
				}
			}
		}
		needSave = true
		log.Printf("落地服务已迁移至 schema 3（自动拆分 %d 个备用落地）", len(newIDs))
	}
	if migrateServices(&c) {
		needSave = true
		log.Printf("代理服务已迁移至多端口模型（共 %d 项）", len(c.Services))
	}
	migratedLandingSvcs := 0
	preLandingMigCfg := cloneConfig(c)
	preLandingMigSec, _ := snapshot(secretsPath)
	preLandingMigSB, _ := snapshot(serviceSingBoxPath)
	preLandingSchema := c.LandingsSchema
	if promoted, err := migrateLegacyLandingInbounds(&c); err != nil {
		log.Printf("警告: 历史落地入站迁移至代理服务失败: %v", err)
	} else if len(promoted) > 0 {
		migratedLandingSvcs = len(promoted)
		needSave = true
		log.Printf("已将 %d 个历史落地入站平滑迁移至代理服务并保留原端口与凭证", len(promoted))
	} else if c.LandingsSchema != preLandingSchema || c.LandingsSchema < 4 {
		c.LandingsSchema = 4
		needSave = true
	}
	if needSave {
		if err := saveConfig(c); err != nil {
			log.Fatalf("配置迁移写盘失败: %v", err)
		}
		if migratedLandingSvcs > 0 {
			if hasActiveFailover(c) {
				ensureSingBoxAPIPort(&c)
				_ = ensureSingBoxAPISecret()
				_ = saveConfig(c)
			}
			if _, err := applySingBoxState(needSingBox(c)); err != nil {
				log.Printf("警告: 落地迁移后重新应用 sing-box 配置失败，正在回滚至迁移前配置与运行状态: %v", err)
				c = preLandingMigCfg
				_ = saveConfig(c)
				_ = preLandingMigSec.restore()
				_ = preLandingMigSB.restore()
				_, _ = applySingBoxState(needSingBox(c))
			}
		}
	}
	cfg = c
	if err := initDB(c.DBPath); err != nil {
		log.Fatalf("初始化数据库失败: %v", err)
	}
	defer db.Close()
	cleanupCtx, stopCleanup := context.WithCancel(context.Background())
	defer stopCleanup()
	go sessionCleanupLoop(cleanupCtx, db)
	go failoverMgr.Run(cleanupCtx)
	go notifyMgr.Run(cleanupCtx)

	// 首次启动且未填写 server_ip 时，异步探测公网 IPv4 并原子持久化。
	// 不阻塞启动（探测失败只记日志）；已有值（用户手动填写过）绝不探测覆盖。
	maybeAutoProbeServerIP(c)

	if c.AdminPassHash == "" || strings.HasPrefix(c.AdminPassHash, "PLACEHOLDER") {
		log.Printf("警告: 管理员密码尚未设置（PLACEHOLDER），请在服务器 SSH 执行 %s 设置。", adminCmdHint("panel-pass"))
	}

	mux := http.NewServeMux()
	mux.Handle("/", gzipMiddleware(http.HandlerFunc(rootHandler)))

	addr := fmt.Sprintf("0.0.0.0:%d", c.PanelPort)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("ansgo-panel v%s 监听 https://%s%s (域名 %s)", version, addr, c.URLPath, c.Domain)
	certFile, keyFile := certPaths(c)
	if err := srv.ListenAndServeTLS(certFile, keyFile); err != nil {
		log.Fatalf("TLS 服务失败: %v", err)
	}
}

// gzipResponseWriter 按响应 Content-Type 与状态码动态决定是否启用 gzip 流式压缩，
// 降低单文件嵌入式 SPA 与大 JSON 响应的跨国网络传输耗时。
type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	decided     bool
	useGzip     bool
	wroteHeader bool
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

func compressibleContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	switch ct {
	case "text/html", "application/javascript", "text/javascript", "application/json", "text/plain", "text/css", "image/svg+xml":
		return true
	}
	return false
}

func (g *gzipResponseWriter) decide(statusCode int) {
	if g.decided {
		return
	}
	g.decided = true
	if statusCode == http.StatusNoContent || statusCode == http.StatusNotModified || statusCode < 200 {
		return
	}
	if g.Header().Get("Content-Encoding") != "" {
		return
	}
	if !compressibleContentType(g.Header().Get("Content-Type")) {
		return
	}
	g.useGzip = true
	g.Header().Del("Content-Length")
	g.Header().Set("Content-Encoding", "gzip")
	g.Header().Add("Vary", "Accept-Encoding")
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(g.ResponseWriter)
	g.gz = gz
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.decide(code)
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(p))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.useGzip && g.gz != nil {
		return g.gz.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) close() {
	if g.gz != nil {
		_ = g.gz.Close()
		gzipWriterPool.Put(g.gz)
		g.gz = nil
	}
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}

// cliSetPass: 哈希明文密码并写入 config.json，同时撤销旧会话（与 Web 改密语义一致）
func cliSetPass(plain string) error {
	unlock := acquireProcessConfigLock()
	defer unlock()
	c, err := loadConfig()
	if err != nil {
		// 配置缺失时用零值继续（允许首次设置）
		c = Config{PanelPort: 15608, SessionHours: 8, LoginLockThreshold: 5, LoginLockMinutes: 10, CertMode: "acme", CertDir: defCertDir, DBPath: "/etc/ansgo/sessions.db"}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	c.AdminPassHash = string(hash)
	if err := saveConfig(c); err != nil {
		return err
	}
	if c.DBPath != "" {
		if _, statErr := os.Stat(c.DBPath); statErr == nil {
			if sdb, openErr := sql.Open("sqlite", c.DBPath); openErr == nil {
				_, _ = sdb.Exec("DELETE FROM sessions")
				_ = sdb.Close()
			}
		}
	}
	return nil
}
