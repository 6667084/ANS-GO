package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

const (
	maxLandings    = 64
	maxFailoverIDs = 16
)

func normalizeFailoverIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func effectiveFailoverIDs(l LandingService) []string {
	if len(l.FailoverIDs) > 0 {
		return normalizeFailoverIDs(l.FailoverIDs)
	}
	if fid := strings.TrimSpace(l.FailoverID); fid != "" {
		return []string{fid}
	}
	return nil
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 || utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxLen {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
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
	if len(l.FailoverIDs) > 0 {
		l.FailoverIDs = normalizeFailoverIDs(l.FailoverIDs)
	} else if fid := strings.TrimSpace(l.FailoverID); fid != "" {
		l.FailoverIDs = []string{fid}
	}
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
	if len(effectiveFailoverIDs(*l)) > maxFailoverIDs {
		return fmt.Sprintf("每个落地最多选择 %d 个兜底节点", maxFailoverIDs)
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

func pickSplitLandingPort(used map[int]bool) int {
	const minPort, maxPort = 10000, 65535
	span := big.NewInt(maxPort - minPort + 1)
	for i := 0; i < 64; i++ {
		n, err := rand.Int(rand.Reader, span)
		if err != nil {
			break
		}
		p := minPort + int(n.Int64())
		if !used[p] {
			used[p] = true
			return p
		}
	}
	for p := 20000; p <= maxPort; p++ {
		if !used[p] {
			used[p] = true
			return p
		}
	}
	for p := minPort; p < 20000; p++ {
		if !used[p] {
			used[p] = true
			return p
		}
	}
	return 23461
}

// migrateLandingsWithSplit 执行幂等落地 schema 迁移：
//   - schema < 2：双草稿规范化与历史远端自动启用；
//   - schema < 3（或残留 failover_remotes/failover_id）：将旧版内联 failover_remotes[]
//     自动拆分为独立的纯备用落地服务（enabled=false，自动去重、分配不冲突端口），
//     并按原优先级合并写入 failover_ids[]。返回 (是否发生变化, 新拆分的落地 ID 列表)。
func migrateLandingsWithSplit(c *Config) (bool, []string) {
	if c == nil {
		return false, nil
	}
	before, _ := json.Marshal(c)
	legacyV1 := c.LandingsSchema < 2
	for i := range c.Landings {
		l := &c.Landings[i]
		normalizeLanding(l)
		if legacyV1 && !l.RemoteEnabled {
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

	usedPorts := map[int]bool{22: true, 80: true, 443: true}
	for _, p := range []int{c.PanelPort, c.SSPort, c.AnyTLSPort, c.SocksPort, c.NaivePort, c.SingBoxAPIPort} {
		if p > 0 {
			usedPorts[p] = true
		}
	}
	for _, s := range c.Services {
		if s.Port > 0 {
			usedPorts[s.Port] = true
		}
	}
	for _, l := range c.Landings {
		if l.Port > 0 {
			usedPorts[l.Port] = true
		}
	}

	var splitIDs []string
	splitByFingerprint := map[string]string{}
	origLen := len(c.Landings)
	for i := 0; i < origLen; i++ {
		l := c.Landings[i]
		if c.LandingsSchema >= 3 && len(l.FailoverRemotes) == 0 && strings.TrimSpace(l.FailoverID) == "" {
			continue
		}
		merged := make([]string, 0, len(l.FailoverRemotes)+len(l.FailoverIDs)+1)
		seen := map[string]bool{}
		addMerged := func(fid string) {
			fid = strings.TrimSpace(fid)
			if fid == "" || fid == l.ID || seen[fid] || len(merged) >= maxFailoverIDs {
				return
			}
			seen[fid] = true
			merged = append(merged, fid)
		}

		for idx, fr := range l.FailoverRemotes {
			ftype := strings.ToLower(strings.TrimSpace(fr.Type))
			if ftype != "socks" {
				ftype = "ss"
			}
			fhost := strings.TrimSpace(fr.Host)
			fport := fr.Port
			fmethod := strings.TrimSpace(fr.Method)
			fuser := strings.TrimSpace(fr.User)
			fpass := fr.Password
			if fhost == "" && fport <= 0 && fpass == "" && fuser == "" {
				continue
			}
			if ftype == "ss" {
				if fmethod == "" {
					fmethod = "2022-blake3-aes-128-gcm"
				}
				if norm, msg := normalizeSS2022Key(fmethod, fpass); msg == "" {
					fpass = norm
				}
				fuser = ""
			} else {
				fmethod = ""
			}
			fp := fmt.Sprintf("%s|%s|%d|%s|%s|%s", ftype, fhost, fport, fmethod, fuser, fpass)
			if existingID, ok := splitByFingerprint[fp]; ok {
				for _, item := range c.Landings {
					if item.ID == existingID && item.RemoteEnabled {
						addMerged(existingID)
						break
					}
				}
				continue
			}

			if len(c.Landings) >= maxLandings {
				// 防止拆分旧版内联备用后超过 64 条上限导致 ansgo-genconf 拒绝启动
				continue
			}
			newID := strconv.Itoa(c.LandingNextID)
			c.LandingNextID++
			baseName := strings.TrimSpace(l.Name)
			if baseName == "" {
				baseName = "落地 #" + l.ID
			}
			name := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(fr.Name), "\r", ""), "\n", "")
			if name == "" {
				name = fmt.Sprintf("%s-备%d", baseName, idx+1)
			}
			name = truncateRunes(name, 64)
			nl := LandingService{
				ID:         newID,
				Name:       name,
				Enabled:    false,
				Port:       pickSplitLandingPort(usedPorts),
				RemoteType: ftype,
			}
			if ftype == "socks" {
				nl.RemoteSocks = RemoteSocks{Host: fhost, Port: fport, User: fuser, Password: fpass}
			} else {
				nl.RemoteSS = RemoteSS{Host: fhost, Port: fport, Method: fmethod, Password: fpass}
			}
			trial := nl
			trial.RemoteEnabled = true
			if validateLandingRemote(&trial) == "" {
				nl = trial
			} else {
				nl.RemoteEnabled = false
				nl.syncRemoteMirror()
			}
			c.Landings = append(c.Landings, nl)
			splitByFingerprint[fp] = newID
			splitIDs = append(splitIDs, newID)
			if nl.RemoteEnabled {
				addMerged(newID)
			}
		}

		for _, fid := range l.FailoverIDs {
			addMerged(fid)
		}
		if fid := strings.TrimSpace(l.FailoverID); fid != "" {
			addMerged(fid)
		}

		if len(merged) == 0 {
			c.Landings[i].FailoverIDs = nil
		} else {
			c.Landings[i].FailoverIDs = merged
		}
		c.Landings[i].FailoverID = ""
		c.Landings[i].FailoverRemotes = nil
	}

	if c.LandingsSchema < 3 {
		c.LandingsSchema = 3
	}
	after, _ := json.Marshal(c)
	return string(before) != string(after), splitIDs
}

func migrateLandings(c *Config) bool {
	changed, _ := migrateLandingsWithSplit(c)
	return changed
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
	ID             string            `json:"id"`
	Name           *string           `json:"name"`
	Port           *int              `json:"port"`
	Enabled        *bool             `json:"enabled"`
	Password       *string           `json:"password"`
	RemoteEnabled  *bool             `json:"remote_enabled"`
	RemoteType     *string           `json:"remote_type"`
	FailoverIDs    *[]string         `json:"failover_ids"`
	FailoverID     *string           `json:"failover_id"`
	SS             *remoteSSPatch    `json:"remote_ss"`
	Socks          *remoteSocksPatch `json:"remote_socks"`
	Host           *string           `json:"remote_host"`
	RemotePort     *int              `json:"remote_port"`
	Method         *string           `json:"remote_method"`
	RemotePassword *string           `json:"remote_password"`
	User           *string           `json:"remote_user"`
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
	if p.FailoverIDs != nil {
		l.FailoverIDs = normalizeFailoverIDs(*p.FailoverIDs)
		l.FailoverID = ""
	} else if p.FailoverID != nil {
		fid := strings.TrimSpace(*p.FailoverID)
		if fid == "" {
			l.FailoverIDs = nil
		} else {
			l.FailoverIDs = []string{fid}
		}
		l.FailoverID = ""
	}
	l.FailoverRemotes = nil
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
	if (l.Enabled || l.Port != 0) && !validPort(l.Port) {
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
		fids := effectiveFailoverIDs(l)
		if len(fids) == 0 {
			continue
		}
		if len(fids) > maxFailoverIDs {
			return fmt.Sprintf("落地「%s」最多选择 %d 个兜底节点", l.Name, maxFailoverIDs)
		}
		for _, fid := range fids {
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
	for _, s := range effectiveServices(c) {
		if s.Enabled && (s.Type == "ss" || s.Type == "anytls" || s.Type == "socks") {
			return true
		}
	}
	return len(enabledLandings(c)) > 0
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
	unlockProc := acquireProcessConfigLock()
	defer unlockProc()

	var saved []fileSnapshot
	for _, path := range append([]string{confPath, secretsPath}, generatedPaths...) {
		s, err := snapshot(path)
		if err != nil {
			return err
		}
		saved = append(saved, s)
	}
	cfgMu.Lock()
	txCommittedSecrets = readSecretsFileUnlocked()
	txInFlight = true
	cfgMu.Unlock()

	finishTx := func(commit bool) {
		cfgMu.Lock()
		if commit {
			cfg = cloneConfig(next)
		}
		txInFlight = false
		txCommittedSecrets = nil
		cfgMu.Unlock()
	}

	if err := saveConfig(next); err != nil {
		finishTx(false)
		return err
	}
	err := secrets()
	if err == nil {
		err = apply()
	}
	if err == nil {
		finishTx(true)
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
	finishTx(false)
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
	if _, err := rand.Read(b[:16]); err != nil {
		return err
	}
	uuidStr := fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
	return writeSecretsBatch(nil, nil, []secretKV{
		{k: "LANDING_" + id + "_PASS", v: pass},
		{k: "LANDING_" + id + "_UUID", v: uuidStr},
	})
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
	for _, s := range effectiveServices(c) {
		if s.Port > 0 {
			used[s.Port] = true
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

func landingReferencesTarget(l LandingService, targetID string) bool {
	if !l.RemoteEnabled {
		return false
	}
	for _, fid := range effectiveFailoverIDs(l) {
		if fid == targetID {
			return true
		}
	}
	return false
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func landingRemoteSpecChanged(oldL, newL LandingService) bool {
	normalizeLanding(&oldL)
	normalizeLanding(&newL)
	if oldL.RemoteEnabled != newL.RemoteEnabled {
		return true
	}
	if !newL.RemoteEnabled {
		return false
	}
	return oldL.RemoteType != newL.RemoteType ||
		oldL.RemoteHost != newL.RemoteHost ||
		oldL.RemotePort != newL.RemotePort ||
		oldL.RemoteMethod != newL.RemoteMethod ||
		oldL.RemoteUser != newL.RemoteUser ||
		oldL.RemotePassword != newL.RemotePassword
}

func landingRuntimeChanged(oldL, newL LandingService, oldPass, newPass string) bool {
	normalizeLanding(&oldL)
	normalizeLanding(&newL)
	if oldL.Enabled != newL.Enabled || (newL.Enabled && oldL.Port != newL.Port) || (oldL.Enabled && newL.Enabled && oldL.RemoteEnabled != newL.RemoteEnabled) {
		return true
	}
	if newL.Enabled && oldPass != newPass {
		return true
	}
	if newL.Enabled && newL.RemoteEnabled {
		if landingRemoteSpecChanged(oldL, newL) {
			return true
		}
		if !stringSliceEqual(effectiveFailoverIDs(oldL), effectiveFailoverIDs(newL)) {
			return true
		}
	}
	return false
}

func landingMutation(w http.ResponseWriter, r *http.Request, action string) {
	if action == "create" && r.Method == "GET" {
		c, secMap := configAndSecretsSnapshot()
		sbActive := svcActive("sing-box") == "active"
		out := make([]map[string]any, 0, len(c.Landings))
		for _, l := range c.Landings {
			out = append(out, landingToMapForConfigWithSecrets(c, l, secMap, sbActive))
		}
		jwrite(w, 200, map[string]any{"landings": out})
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	// 先在写锁外完成有界请求体解码，避免慢客户端阻塞全局配置写锁。
	var p landingPatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	c := configGet()
	oldCfg := cloneConfig(c)
	secMapBefore := readAllSecretsMap()
	_, splitIDs := migrateLandingsWithSplit(&c)
	idx := -1
	for i := range c.Landings {
		if c.Landings[i].ID == p.ID {
			idx = i
			break
		}
	}
	secretChange := func() error { return nil }
	if len(splitIDs) > 0 {
		idsCopy := append([]string{}, splitIDs...)
		secretChange = func() error {
			for _, id := range idsCopy {
				if secMapBefore["LANDING_"+id+"_PASS"] == "" || secMapBefore["LANDING_"+id+"_UUID"] == "" {
					if err := generateLandingSecrets(id); err != nil {
						return err
					}
				}
			}
			return nil
		}
	}
	needRuntimeApply := true
	needPersist := true
	if action == "create" {
		if len(c.Landings) >= maxLandings {
			jerr(w, 400, fmt.Sprintf("落地服务最多 %d 个", maxLandings))
			return
		}
		pureOutbound := (p.Enabled == nil || !*p.Enabled) && p.Password == nil && (p.Port == nil || *p.Port == 0)
		wantSecrets := !pureOutbound
		if !pureOutbound && (p.Port == nil || *p.Port == 0) {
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
		l := LandingService{ID: strconv.Itoa(c.LandingNextID), Enabled: !pureOutbound, RemoteType: "ss"}
		if pureOutbound && p.RemoteEnabled == nil {
			l.RemoteEnabled = true
		}
		if msg := p.apply(&l); msg != "" {
			jerr(w, 400, msg)
			return
		}
		c.LandingNextID++
		c.Landings = append(c.Landings, l)
		idx = len(c.Landings) - 1
		if !wantSecrets {
			needRuntimeApply = len(splitIDs) > 0
		} else {
			if !l.Enabled {
				needRuntimeApply = len(splitIDs) > 0
			}
			prev := secretChange
			secretChange = func() error {
				if err := prev(); err != nil {
					return err
				}
				return generateLandingSecretsWithPassword(l.ID, customPass)
			}
		}
	} else {
		if idx < 0 {
			jerr(w, 404, "未找到落地服务")
			return
		}
		switch action {
		case "update":
			oldL := c.Landings[idx]
			oldPass := secMapBefore["LANDING_"+p.ID+"_PASS"]
			if msg := p.apply(&c.Landings[idx]); msg != "" {
				jerr(w, 400, msg)
				return
			}
			if c.Landings[idx].Enabled && !validPort(c.Landings[idx].Port) {
				autoPort, err := pickAvailableLandingPort(c)
				if err != nil {
					jerr(w, 500, err.Error())
					return
				}
				c.Landings[idx].Port = autoPort
			}
			newPass := oldPass
			passChanged := false
			if p.Password != nil && strings.TrimSpace(*p.Password) != oldPass {
				newPass = strings.TrimSpace(*p.Password)
				passChanged = true
				prev := secretChange
				pw := *p.Password
				secretChange = func() error {
					if err := prev(); err != nil {
						return err
					}
					return setLandingPassword(p.ID, pw)
				}
			} else if c.Landings[idx].Enabled && (secMapBefore["LANDING_"+p.ID+"_PASS"] == "" || secMapBefore["LANDING_"+p.ID+"_UUID"] == "") {
				prev := secretChange
				lid := p.ID
				secretChange = func() error {
					if err := prev(); err != nil {
						return err
					}
					return generateLandingSecrets(lid)
				}
			}
			refByActive := false
			for _, s := range effectiveServices(c) {
				if s.Enabled && serviceReferencesLanding(s, p.ID) {
					refByActive = true
					break
				}
			}
			if !refByActive {
				for _, other := range c.Landings {
					if other.ID != p.ID && other.Enabled && landingReferencesTarget(other, p.ID) {
						refByActive = true
						break
					}
				}
			}
			needRuntimeApply = len(splitIDs) > 0 || landingRuntimeChanged(oldL, c.Landings[idx], oldPass, newPass) || (refByActive && landingRemoteSpecChanged(oldL, c.Landings[idx]))
			oldJSON, _ := json.Marshal(oldL)
			newJSON, _ := json.Marshal(c.Landings[idx])
			needPersist = len(splitIDs) > 0 || passChanged || string(oldJSON) != string(newJSON)
		case "delete":
			for _, other := range c.Landings {
				if other.ID != p.ID && landingReferencesTarget(other, p.ID) {
					jerr(w, 400, fmt.Sprintf("该落地正被「%s」设为故障转移备节点，请先修改「%s」的故障转移设置", other.Name, other.Name))
					return
				}
			}
			for _, svc := range effectiveServices(c) {
				if serviceReferencesLanding(svc, p.ID) {
					jerr(w, 400, fmt.Sprintf("该落地节点正被代理服务「%s」设为出口或兜底落地，请先修改「%s」的落地设置后再删除", svc.Name, svc.Name))
					return
				}
			}
			removedL := c.Landings[idx]
			c.Landings = append(c.Landings[:idx], c.Landings[idx+1:]...)
			needRuntimeApply = len(splitIDs) > 0 || removedL.Enabled
			prev := secretChange
			secretChange = func() error {
				if err := prev(); err != nil {
					return err
				}
				return writeSecretsBatch([]string{"LANDING_" + p.ID + "_PASS", "LANDING_" + p.ID + "_UUID"}, nil, nil)
			}
		case "regen":
			needRuntimeApply = len(splitIDs) > 0 || c.Landings[idx].Enabled
			prev := secretChange
			secretChange = func() error {
				if err := prev(); err != nil {
					return err
				}
				return generateLandingSecrets(p.ID)
			}
		}
	}
	if msg := validateAllLandingsFailover(c); msg != "" {
		jerr(w, 400, msg)
		return
	}
	if msg := validateAllServicesFailover(c); msg != "" {
		jerr(w, 400, msg)
		return
	}
	if hasActiveFailover(c) {
		ensureSingBoxAPIPort(&c)
		if c.SingBoxAPIPort != oldCfg.SingBoxAPIPort {
			needRuntimeApply = true
			needPersist = true
		}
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
	var fwSync *fwSyncSummary
	if needPersist {
		var txErr error
		if needRuntimeApply {
			txErr = applyLandingTransaction(c, secretChange)
		} else {
			txErr = applyConfigTransaction(c, secretChange, func() error { return nil }, nil)
		}
		if txErr != nil {
			jerr(w, 500, txErr.Error())
			return
		}
		if needRuntimeApply {
			failoverMgr.NotifyConfigChanged()
			fwSync = syncFirewallForConfigChange(oldCfg, configGet())
		}
	}
	resp := map[string]any{"ok": true, "restarted": needRuntimeApply && needPersist}
	if fwSync != nil {
		resp["firewall"] = fwSync
	}
	if action != "delete" {
		cur, freshSec := configAndSecretsSnapshot()
		sbActive := svcActive("sing-box") == "active"
		resp["landing"] = landingToMapForConfigWithSecrets(cur, cur.Landings[idx], freshSec, sbActive)
	}
	jwrite(w, 200, resp)
}

type httpStatusError struct {
	code int
	msg  string
}

func (e httpStatusError) Error() string { return e.msg }

// decodeStrictJSON 严格解析单个 JSON 对象，拒绝未知字段、尾随多余字节与超大请求体。
func decodeStrictJSON(r *http.Request, maxBytes int64, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > maxBytes {
		return errors.New("请求体过大")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("请求体包含多余数据")
	}
	return nil
}

// applyConfigNoRestartLocked 在跨进程文件锁内读取最新磁盘配置、执行修改并原子落盘（不重启代理进程），
// 防止覆盖 ansgo-admin 等离线工具刚刚写入 panel.json 的字段。
func applyConfigNoRestartLocked(mutate func(*Config) (bool, error)) (bool, error) {
	unlockProc := acquireProcessConfigLock()
	defer unlockProc()

	base := cloneConfig(configGet())
	if confPath != "" {
		if _, err := os.Stat(confPath); err == nil {
			diskCfg, err := loadConfig()
			if err != nil {
				return false, fmt.Errorf("读取最新磁盘配置失败: %w", err)
			}
			base = diskCfg
		}
	}
	next := cloneConfig(base)
	changed, err := mutate(&next)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	if err := saveConfig(next); err != nil {
		return false, err
	}
	cfgMu.Lock()
	cfg = cloneConfig(next)
	cfgMu.Unlock()
	return true, nil
}

func landingReorderHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := decodeStrictJSON(r, 64*1024, &req); err != nil || req.IDs == nil {
		jerr(w, 400, "请求格式错误：需提交非空 JSON 数组 ids，且不能包含多余内容")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()

	var outIDs []string
	changed, err := applyConfigNoRestartLocked(func(next *Config) (bool, error) {
		if len(next.Landings) == 0 {
			if len(req.IDs) == 0 {
				outIDs = []string{}
				return false, nil
			}
			return false, httpStatusError{code: 400, msg: "当前没有可排序的落地节点"}
		}
		if len(req.IDs) != len(next.Landings) {
			return false, httpStatusError{code: 400, msg: "排序列表必须包含全部现有落地节点，请刷新页面后重试"}
		}
		byID := make(map[string]LandingService, len(next.Landings))
		for _, l := range next.Landings {
			byID[l.ID] = l
		}
		reordered := make([]LandingService, 0, len(next.Landings))
		ids := make([]string, 0, len(next.Landings))
		seen := make(map[string]bool, len(next.Landings))
		diff := false
		for i, raw := range req.IDs {
			id := strings.TrimSpace(raw)
			if id == "" || seen[id] {
				return false, httpStatusError{code: 400, msg: "排序列表包含空或重复的落地节点 ID"}
			}
			item, ok := byID[id]
			if !ok {
				return false, httpStatusError{code: 400, msg: "排序列表包含不存在的落地节点 ID: " + id}
			}
			seen[id] = true
			reordered = append(reordered, item)
			ids = append(ids, id)
			if next.Landings[i].ID != id {
				diff = true
			}
		}
		outIDs = ids
		if !diff {
			return false, nil
		}
		next.Landings = reordered
		return true, nil
	})
	if err != nil {
		var hErr httpStatusError
		if errors.As(err, &hErr) {
			jerr(w, hErr.code, hErr.msg)
			return
		}
		jerr(w, 500, "保存落地节点排序失败: "+err.Error())
		return
	}
	jwrite(w, 200, map[string]any{"ok": true, "changed": changed, "ids": outIDs})
}
