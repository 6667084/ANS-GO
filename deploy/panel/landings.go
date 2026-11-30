package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (l *LandingService) UnmarshalJSON(data []byte) error {
	type plain LandingService
	var v struct {
		*plain
		Host     string `json:"remote_host"`
		Port     int    `json:"remote_port"`
		Method   string `json:"remote_method"`
		Password string `json:"remote_password"`
		User     string `json:"remote_user"`
	}
	v.plain = (*plain)(l)
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	l.RemoteType = strings.ToLower(strings.TrimSpace(l.RemoteType))
	if l.RemoteType == "" {
		l.RemoteType = "ss"
	}
	if l.RemoteType == "socks" {
		if _, ok := fields["remote_socks"]; !ok {
			l.RemoteSocks = RemoteSocks{v.Host, v.Port, v.User, v.Password}
		}
	} else if _, ok := fields["remote_ss"]; !ok {
		l.RemoteSS = RemoteSS{v.Host, v.Port, v.Method, v.Password}
	}
	l.syncRemoteMirror()
	return nil
}

func (l *LandingService) syncRemoteMirror() {
	l.RemoteHost, l.RemoteMethod, l.RemotePassword, l.RemoteUser = "", "", "", ""
	l.RemotePort = 0
	if l.RemoteType == "socks" {
		r := l.RemoteSocks
		l.RemoteHost, l.RemotePort, l.RemoteUser, l.RemotePassword = r.Host, r.Port, r.User, r.Password
	} else {
		r := l.RemoteSS
		l.RemoteHost, l.RemotePort, l.RemoteMethod, l.RemotePassword = r.Host, r.Port, r.Method, r.Password
	}
}

const maxFailoverRemotes = 16

func isSafeFailoverRemoteID(id string) bool {
	if len(id) == 0 || len(id) > 16 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// normalizeFailoverRemotes 按两遍扫描确定性分配唯一 ID，与 ansgo-genconf 算法完全一致。
func normalizeFailoverRemotes(list []FailoverRemote) []FailoverRemote {
	if len(list) == 0 {
		return nil
	}
	out := make([]FailoverRemote, len(list))
	used := make(map[string]bool, len(list))
	for i, r := range list {
		r.ID = strings.TrimSpace(r.ID)
		r.Name = strings.TrimSpace(r.Name)
		r.Type = strings.ToLower(strings.TrimSpace(r.Type))
		if r.Type == "" {
			r.Type = "ss"
		}
		r.Host = strings.TrimSpace(r.Host)
		r.Method = strings.TrimSpace(r.Method)
		r.User = strings.TrimSpace(r.User)
		if isSafeFailoverRemoteID(r.ID) && !used[r.ID] {
			used[r.ID] = true
		} else {
			r.ID = ""
		}
		out[i] = r
	}
	next := 1
	for i := range out {
		if out[i].ID == "" {
			for used[strconv.Itoa(next)] {
				next++
			}
			out[i].ID = strconv.Itoa(next)
			used[out[i].ID] = true
			next++
		}
	}
	return out
}

func validateFailoverRemote(fr *FailoverRemote, idx int, strict bool) string {
	label := fmt.Sprintf("转移节点 #%d", idx+1)
	if fr.Name != "" {
		label = fmt.Sprintf("转移节点「%s」", fr.Name)
	}
	if fr.Type != "ss" && fr.Type != "socks" {
		return label + " 协议必须为 ss 或 socks"
	}
	if utf8.RuneCountInString(fr.Name) > 64 || strings.ContainsAny(fr.Name, "\r\n") {
		return label + " 名称不得超过 64 字符且不能包含换行"
	}
	for _, s := range []string{fr.Host, fr.Method, fr.User, fr.Password} {
		if utf8.RuneCountInString(s) > 256 {
			return label + " 每个字段不得超过 256 字符"
		}
	}
	if !strict {
		return ""
	}
	if fr.Host == "" || hasControlOrSpace(fr.Host) || !validPort(fr.Port) {
		return label + " 需填写有效远端地址和 1-65535 的端口"
	}
	if fr.Type == "socks" {
		if fr.User == "" || fr.Password == "" {
			return label + "（SOCKS5）需填写用户名和密码"
		}
		for _, s := range []string{fr.User, fr.Password} {
			if strings.Contains(s, ":") || strings.IndexFunc(s, unicode.IsSpace) >= 0 {
				return label + "（SOCKS5）用户名/密码不能包含冒号或空白字符"
			}
		}
		fr.Method = ""
	} else {
		if fr.Method == "" {
			fr.Method = "2022-blake3-aes-128-gcm"
		}
		if hasControlOrSpace(fr.Method) {
			return label + "（Shadowsocks）加密方式不能包含空白字符"
		}
		if fr.Password == "" {
			return label + "（Shadowsocks）需填写密钥"
		}
		key, msg := normalizeSS2022Key(fr.Method, fr.Password)
		if msg != "" {
			return label + "：" + msg
		}
		fr.Password = key
		fr.User = ""
	}
	return ""
}

// 兼容旧 Go 调用方的字面量；规范化不会自动启用远端或删除另一套草稿。
func normalizeLanding(l *LandingService) {
	l.RemoteType = strings.ToLower(strings.TrimSpace(l.RemoteType))
	if l.RemoteType == "" {
		l.RemoteType = "ss"
	}
	if l.RemoteSS == (RemoteSS{}) && l.RemoteSocks == (RemoteSocks{}) {
		if l.RemoteType == "socks" {
			l.RemoteSocks = RemoteSocks{l.RemoteHost, l.RemotePort, l.RemoteUser, l.RemotePassword}
		} else {
			l.RemoteSS = RemoteSS{l.RemoteHost, l.RemotePort, l.RemoteMethod, l.RemotePassword}
		}
	}
	l.FailoverRemotes = normalizeFailoverRemotes(l.FailoverRemotes)
	l.syncRemoteMirror()
}

func validateLandingRemote(l *LandingService) string {
	normalizeLanding(l)
	if l.RemoteType != "ss" && l.RemoteType != "socks" {
		return "remote_type 必须为 ss 或 socks"
	}
	for _, s := range []string{l.RemoteSS.Host, l.RemoteSS.Method, l.RemoteSS.Password, l.RemoteSocks.Host, l.RemoteSocks.User, l.RemoteSocks.Password} {
		if utf8.RuneCountInString(s) > 256 {
			return "远端每个字段不得超过 256 字符"
		}
	}
	if len(l.FailoverRemotes) > maxFailoverRemotes {
		return fmt.Sprintf("每个落地最多配置 %d 个故障转移远端地址", maxFailoverRemotes)
	}
	for i := range l.FailoverRemotes {
		if msg := validateFailoverRemote(&l.FailoverRemotes[i], i, l.RemoteEnabled); msg != "" {
			return msg
		}
	}
	if !l.RemoteEnabled {
		return ""
	}
	if strings.TrimSpace(l.RemoteHost) == "" || !validPort(l.RemotePort) {
		return "启用远端落地需填写 host 和 1-65535 的 port"
	}
	if l.RemoteType == "socks" {
		if l.RemoteUser == "" || l.RemotePassword == "" {
			return "SOCKS5 远端需填写用户名和密码"
		}
		for _, s := range []string{l.RemoteUser, l.RemotePassword} {
			if strings.Contains(s, ":") || strings.IndexFunc(s, unicode.IsSpace) >= 0 {
				return "SOCKS5 用户名/密码不能包含冒号或空白字符"
			}
		}
	} else {
		if l.RemoteSS.Method == "" {
			l.RemoteSS.Method = "2022-blake3-aes-128-gcm"
		}
		if l.RemotePassword == "" {
			return "Shadowsocks 远端需填写密钥"
		}
		key, msg := normalizeSS2022Key(l.RemoteSS.Method, l.RemoteSS.Password)
		if msg != "" {
			return msg
		}
		l.RemoteSS.Password = key
	}
	l.syncRemoteMirror()
	return ""
}

func migrateLandings(c *Config) bool {
	if c == nil {
		return false
	}
	before, _ := json.Marshal(c)
	legacy := c.LandingsSchema < 2
	for i := range c.Landings {
		l := &c.Landings[i]
		normalizeLanding(l)
		if legacy && !l.RemoteEnabled {
			trial := *l
			trial.RemoteEnabled = true
			if validateLandingRemote(&trial) == "" {
				*l = trial
			}
		}
		if n, err := strconv.Atoi(l.ID); err == nil && n >= c.LandingNextID {
			c.LandingNextID = n + 1
		}
	}
	if c.LandingNextID < 1 {
		c.LandingNextID = 1
	}
	c.LandingsSchema = 2
	after, _ := json.Marshal(c)
	return string(before) != string(after)
}

type remoteSSPatch struct {
	Host     *string `json:"host"`
	Port     *int    `json:"port"`
	Method   *string `json:"method"`
	Password *string `json:"password"`
}
type remoteSocksPatch struct {
	Host     *string `json:"host"`
	Port     *int    `json:"port"`
	User     *string `json:"user"`
	Password *string `json:"password"`
}
type landingPatch struct {
	ID              string            `json:"id"`
	Name            *string           `json:"name"`
	Port            *int              `json:"port"`
	Enabled         *bool             `json:"enabled"`
	Password        *string           `json:"password"`
	RemoteEnabled   *bool             `json:"remote_enabled"`
	RemoteType      *string           `json:"remote_type"`
	FailoverID      *string           `json:"failover_id"`
	FailoverRemotes *[]FailoverRemote `json:"failover_remotes"`
	SS              *remoteSSPatch    `json:"remote_ss"`
	Socks           *remoteSocksPatch `json:"remote_socks"`
	Host            *string           `json:"remote_host"`
	RemotePort      *int              `json:"remote_port"`
	Method          *string           `json:"remote_method"`
	RemotePassword  *string           `json:"remote_password"`
	User            *string           `json:"remote_user"`
}

func (p landingPatch) apply(l *LandingService) string {
	normalizeLanding(l)
	if p.Name != nil {
		l.Name = strings.TrimSpace(*p.Name)
	}
	if p.Port != nil {
		l.Port = *p.Port
	}
	if p.Enabled != nil {
		l.Enabled = *p.Enabled
	}
	if p.RemoteEnabled != nil {
		l.RemoteEnabled = *p.RemoteEnabled
	}
	if p.RemoteType != nil {
		l.RemoteType = *p.RemoteType
	}
	if p.FailoverID != nil {
		l.FailoverID = strings.TrimSpace(*p.FailoverID)
	}
	if p.FailoverRemotes != nil {
		l.FailoverRemotes = normalizeFailoverRemotes(*p.FailoverRemotes)
	}
	if l.RemoteType != "ss" && l.RemoteType != "socks" {
		return "remote_type 必须为 ss 或 socks"
	}
	if p.SS != nil {
		r := p.SS
		if r.Host != nil {
			l.RemoteSS.Host = *r.Host
		}
		if r.Port != nil {
			l.RemoteSS.Port = *r.Port
		}
		if r.Method != nil {
			l.RemoteSS.Method = *r.Method
		}
		if r.Password != nil {
			l.RemoteSS.Password = *r.Password
		}
	}
	if p.Socks != nil {
		r := p.Socks
		if r.Host != nil {
			l.RemoteSocks.Host = *r.Host
		}
		if r.Port != nil {
			l.RemoteSocks.Port = *r.Port
		}
		if r.User != nil {
			l.RemoteSocks.User = *r.User
		}
		if r.Password != nil {
			l.RemoteSocks.Password = *r.Password
		}
	}
	if l.RemoteType == "ss" {
		if p.Host != nil {
			l.RemoteSS.Host = *p.Host
		}
		if p.RemotePort != nil {
			l.RemoteSS.Port = *p.RemotePort
		}
		if p.Method != nil {
			l.RemoteSS.Method = *p.Method
		}
		if p.RemotePassword != nil {
			l.RemoteSS.Password = *p.RemotePassword
		}
	} else {
		if p.Host != nil {
			l.RemoteSocks.Host = *p.Host
		}
		if p.RemotePort != nil {
			l.RemoteSocks.Port = *p.RemotePort
		}
		if p.User != nil {
			l.RemoteSocks.User = *p.User
		}
		if p.RemotePassword != nil {
			l.RemoteSocks.Password = *p.RemotePassword
		}
	}
	l.syncRemoteMirror()
	if l.Name == "" || utf8.RuneCountInString(l.Name) > 64 {
		return "名称需为 1-64 字符"
	}
	if !validPort(l.Port) {
		return "端口必须在 1-65535 范围"
	}
	if p.Password != nil && (strings.TrimSpace(*p.Password) == "" || strings.ContainsAny(*p.Password, "\r\n")) {
		return "落地 AnyTLS 密码不能为空或包含换行"
	}
	return validateLandingRemote(l)
}

func validateAllLandingsFailover(c Config) string {
	byID := make(map[string]LandingService, len(c.Landings))
	for _, item := range c.Landings {
		normalizeLanding(&item)
		byID[item.ID] = item
	}
	for _, l := range c.Landings {
		fid := strings.TrimSpace(l.FailoverID)
		if fid == "" {
			continue
		}
		if fid == l.ID {
			return fmt.Sprintf("落地「%s」的故障转移目标不能指向自身", l.Name)
		}
		if fid == "direct" {
			continue
		}
		if !l.RemoteEnabled {
			continue
		}
		target, ok := byID[fid]
		if !ok {
			return fmt.Sprintf("落地「%s」指定的故障转移备节点 #%s 不存在", l.Name, fid)
		}
		if !target.RemoteEnabled {
			return fmt.Sprintf("落地「%s」的故障转移备节点「%s」未启用远端出口，请先为备节点配置并启用远端出口（或先解除关联）", l.Name, target.Name)
		}
		trial := target
		if msg := validateLandingRemote(&trial); msg != "" {
			return fmt.Sprintf("落地「%s」的故障转移备节点「%s」远端配置无效：%s", l.Name, target.Name, msg)
		}
	}
	return ""
}

type fileSnapshot struct {
	path   string
	data   []byte
	exists bool
}

func snapshot(path string) (fileSnapshot, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return fileSnapshot{path: path}, nil
	}
	return fileSnapshot{path, data, err == nil}, err
}
func (s fileSnapshot) restore() error {
	if s.exists {
		return atomicWrite(s.path, s.data)
	}
	err := os.Remove(s.path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func needSingBox(c Config) bool {
	return c.SvcSSEnabled == "true" || c.SvcAnyTLSEnabled == "true" || c.SvcSocksEnabled == "true" || len(enabledLandings(c)) > 0
}

func applySingBoxState(need bool) (string, error) {
	out, gerr := command(binGenConf, "sing-box").CombinedOutput()
	if gerr != nil {
		return "", fmt.Errorf("生成配置失败（正式配置未替换，服务未重启）: %w: %s", gerr, strings.TrimSpace(string(out)))
	}
	if need {
		if enOut, err := command("systemctl", "enable", "sing-box").CombinedOutput(); err != nil {
			return "", commandError("systemctl enable sing-box", enOut, err)
		}
		return restartVerify("sing-box")
	}
	if stopOut, err := command("systemctl", "stop", "sing-box").CombinedOutput(); err != nil {
		return "", commandError("systemctl stop sing-box", stopOut, err)
	}
	if disOut, err := command("systemctl", "disable", "sing-box").CombinedOutput(); err != nil {
		return "", commandError("systemctl disable sing-box", disOut, err)
	}
	return "inactive", nil
}

func applySingBoxForCurrentConfig(_ string) (string, error) {
	c, err := loadConfig()
	if err != nil {
		return "", err
	}
	return applySingBoxState(needSingBox(c))
}

var landingApply = applySingBoxForCurrentConfig
var landingGeneratedPaths = []string{"/etc/sing-box/config.json"}

// ponytail: 最多 32 个落地，全局串行事务足够；调用方持有 configChangeMu。
func applyLandingTransaction(next Config, secrets func() error) error {
	return applyConfigTransaction(next, secrets, func() error { _, err := landingApply("sing-box"); return err }, landingGeneratedPaths)
}

func applyConfigTransaction(next Config, secrets func() error, apply func() error, generatedPaths []string) error {
	var saved []fileSnapshot
	for _, path := range append([]string{confPath, secretsPath}, generatedPaths...) {
		s, err := snapshot(path)
		if err != nil {
			return err
		}
		saved = append(saved, s)
	}
	if err := saveConfig(next); err != nil {
		return err
	}
	err := secrets()
	if err == nil {
		err = apply()
	}
	if err == nil {
		cfgMu.Lock()
		cfg = cloneConfig(next)
		cfgMu.Unlock()
		return nil
	}
	var recovery error
	// 先恢复源文件，再重新生成旧配置和恢复服务；最后还原生成文件的原始字节。
	for _, s := range saved[:2] {
		recovery = errors.Join(recovery, s.restore())
	}
	if recovery == nil {
		applyErr := apply()
		recovery = errors.Join(recovery, applyErr)
	}
	for _, s := range saved[2:] {
		recovery = errors.Join(recovery, s.restore())
	}
	if recovery != nil {
		return fmt.Errorf("%w；旧配置恢复未完全成功: %v", err, recovery)
	}
	return fmt.Errorf("%w；已恢复旧配置与凭证", err)
}

func generateLandingSecrets(id string) error {
	return generateLandingSecretsWithPassword(id, "")
}

func generateLandingSecretsWithPassword(id, customPass string) error {
	pass := strings.TrimSpace(customPass)
	var b [32]byte
	if pass == "" {
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		pass = hex.EncodeToString(b[:])
	}
	if err := setSecret("LANDING_"+id+"_PASS", pass); err != nil {
		return err
	}
	if _, err := rand.Read(b[:16]); err != nil {
		return err
	}
	return setSecret("LANDING_"+id+"_UUID", fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16]))
}

// pickAvailableLandingPort 在 10000-65535 之间随机分配一个不与现有配置冲突（且当前未被监听）的端口。
func pickAvailableLandingPort(c Config) (int, error) {
	used := usedPortsWithoutAPI(c)
	// 同时避开全部已配置服务（含暂未启用服务与落地）和 sing-box API 端口，避免后续启用时冲突
	for _, p := range []int{c.PanelPort, c.SSPort, c.AnyTLSPort, c.SocksPort, c.NaivePort, effectiveSingBoxAPIPort(c)} {
		if p > 0 {
			used[p] = true
		}
	}
	for _, l := range c.Landings {
		if l.Port > 0 {
			used[l.Port] = true
		}
	}
	canBind := func(port int) bool {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			return false
		}
		_ = ln.Close()
		return true
	}
	const minPort, maxPort = 10000, 65535
	span := big.NewInt(maxPort - minPort + 1)
	for i := 0; i < 64; i++ {
		n, err := rand.Int(rand.Reader, span)
		if err != nil {
			break
		}
		p := minPort + int(n.Int64())
		if !used[p] && canBind(p) {
			return p, nil
		}
	}
	for p := 20000; p <= maxPort; p++ {
		if !used[p] {
			return p, nil
		}
	}
	for p := minPort; p < 20000; p++ {
		if !used[p] {
			return p, nil
		}
	}
	return 0, errors.New("未找到可用落地入站端口")
}

func landingsHandler(w http.ResponseWriter, r *http.Request)      { landingMutation(w, r, "create") }
func landingUpdateHandler(w http.ResponseWriter, r *http.Request) { landingMutation(w, r, "update") }
func landingDeleteHandler(w http.ResponseWriter, r *http.Request) { landingMutation(w, r, "delete") }
func landingRegenHandler(w http.ResponseWriter, r *http.Request)  { landingMutation(w, r, "regen") }

func landingMutation(w http.ResponseWriter, r *http.Request, action string) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	c := configGet()
	if action == "create" && r.Method == "GET" {
		out := []map[string]any{}
		for _, l := range c.Landings {
			out = append(out, landingToMapForConfig(c, l))
		}
		jwrite(w, 200, map[string]any{"landings": out})
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var p landingPatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	migrateLandings(&c)
	idx := -1
	for i := range c.Landings {
		if c.Landings[i].ID == p.ID {
			idx = i
			break
		}
	}
	secretChange := func() error { return nil }
	if action == "create" {
		if len(c.Landings) >= 32 {
			jerr(w, 400, "落地服务最多 32 个")
			return
		}
		if p.Port == nil || *p.Port == 0 {
			autoPort, err := pickAvailableLandingPort(c)
			if err != nil {
				jerr(w, 500, err.Error())
				return
			}
			p.Port = &autoPort
		}
		customPass := ""
		if p.Password != nil {
			if strings.TrimSpace(*p.Password) == "" {
				p.Password = nil // 创建时留空表示自动生成强密码
			} else {
				customPass = strings.TrimSpace(*p.Password)
			}
		}
		l := LandingService{ID: strconv.Itoa(c.LandingNextID), Enabled: true, RemoteType: "ss"}
		if msg := p.apply(&l); msg != "" {
			jerr(w, 400, msg)
			return
		}
		c.LandingNextID++
		c.Landings = append(c.Landings, l)
		idx = len(c.Landings) - 1
		secretChange = func() error { return generateLandingSecretsWithPassword(l.ID, customPass) }
	} else {
		if idx < 0 {
			jerr(w, 404, "未找到落地服务")
			return
		}
		switch action {
		case "update":
			if msg := p.apply(&c.Landings[idx]); msg != "" {
				jerr(w, 400, msg)
				return
			}
			if p.Password != nil {
				secretChange = func() error { return setLandingPassword(p.ID, *p.Password) }
			}
		case "delete":
			for _, other := range c.Landings {
				if other.ID != p.ID && other.RemoteEnabled && strings.TrimSpace(other.FailoverID) == p.ID {
					jerr(w, 400, fmt.Sprintf("该落地正被「%s」设为故障转移备节点，请先修改「%s」的故障转移设置", other.Name, other.Name))
					return
				}
			}
			c.Landings = append(c.Landings[:idx], c.Landings[idx+1:]...)
			secretChange = func() error { return removeSecretsByPrefix("LANDING_" + p.ID + "_") }
		case "regen":
			secretChange = func() error { return generateLandingSecrets(p.ID) }
		}
	}
	if msg := validateAllLandingsFailover(c); msg != "" {
		jerr(w, 400, msg)
		return
	}
	if hasActiveFailover(c) {
		ensureSingBoxAPIPort(&c)
		prevSecretChange := secretChange
		secretChange = func() error {
			if err := prevSecretChange(); err != nil {
				return err
			}
			return ensureSingBoxAPISecret()
		}
	}
	if msg := portConflicts(c); msg != "" {
		jerr(w, 400, "端口冲突: "+msg)
		return
	}
	if err := applyLandingTransaction(c, secretChange); err != nil {
		jerr(w, 500, err.Error())
		return
	}
	failoverMgr.NotifyConfigChanged()
	resp := map[string]any{"ok": true}
	if action != "delete" {
		resp["landing"] = landingToMapForConfig(c, c.Landings[idx])
	}
	jwrite(w, 200, resp)
}
