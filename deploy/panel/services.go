package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxServices = 64

var defaultServiceOrder = []string{"anytls", "naive", "ss", "socks"}

func validServiceType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "anytls", "naive", "ss", "socks":
		return true
	}
	return false
}

func isDefaultServiceID(id string) bool {
	switch id {
	case "anytls", "naive", "ss", "socks":
		return true
	}
	return false
}

func validServiceID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func defaultServiceName(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "anytls":
		return "AnyTLS"
	case "naive":
		return "NaiveProxy"
	case "ss":
		return "Shadowsocks"
	case "socks":
		return "SOCKS5"
	default:
		return strings.ToUpper(t)
	}
}

func serviceProtoShort(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "anytls":
		return "AT"
	case "naive":
		return "NV"
	case "ss":
		return "SS"
	case "socks":
		return "SK"
	default:
		return strings.ToUpper(t)
	}
}

func serviceUnit(t string) string {
	if strings.ToLower(strings.TrimSpace(t)) == "naive" {
		return "caddy"
	}
	return "sing-box"
}

func ssMethodOrDefault(m string) string {
	m = strings.TrimSpace(m)
	if m == "" {
		return "2022-blake3-aes-128-gcm"
	}
	return m
}

func legacyDefaultServices(c Config) []ProxyService {
	return []ProxyService{
		{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: c.SvcAnyTLSEnabled == "true", Port: c.AnyTLSPort},
		{ID: "naive", Type: "naive", Name: "NaiveProxy", Enabled: c.SvcNaiveEnabled == "true", Port: c.NaivePort},
		{ID: "ss", Type: "ss", Name: "Shadowsocks", Enabled: c.SvcSSEnabled == "true", Port: c.SSPort, Method: ssMethodOrDefault(c.SSMethod)},
		{ID: "socks", Type: "socks", Name: "SOCKS5", Enabled: c.SvcSocksEnabled == "true", Port: c.SocksPort},
	}
}

func normalizeProxyService(s *ProxyService) {
	s.ID = strings.TrimSpace(s.ID)
	s.Type = strings.ToLower(strings.TrimSpace(s.Type))
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		s.Name = defaultServiceName(s.Type)
	}
	if s.Type == "ss" {
		s.Method = ssMethodOrDefault(s.Method)
		s.Disguise = ""
	} else if s.Type == "naive" {
		s.Method = ""
		s.Disguise = strings.TrimSpace(s.Disguise)
	} else {
		s.Method = ""
		s.Disguise = ""
	}
}

// effectiveServices 返回配置中生效的代理服务列表。
// 对未启用 services_schema 的旧配置（含直接构造 Config 的单元测试），自动按旧 4 个扁平字段生成默认列表。
func effectiveServices(c Config) []ProxyService {
	if c.ServicesSchema >= 1 || len(c.Services) > 0 {
		out := make([]ProxyService, 0, len(c.Services))
		for _, s := range c.Services {
			normalizeProxyService(&s)
			if validServiceType(s.Type) && validServiceID(s.ID) {
				out = append(out, s)
			}
		}
		return out
	}
	return legacyDefaultServices(c)
}

// migrateServices 幂等初始化 services_schema=1，并将旧 4 个代理服务槽位迁入 Services[]。
func migrateServices(c *Config) bool {
	if c == nil {
		return false
	}
	before, _ := json.Marshal(c)
	if c.ServicesSchema < 1 && len(c.Services) == 0 {
		c.Services = legacyDefaultServices(*c)
	}
	for i := range c.Services {
		normalizeProxyService(&c.Services[i])
		if n, err := strconv.Atoi(c.Services[i].ID); err == nil && n >= c.ServiceNextID {
			c.ServiceNextID = n + 1
		}
	}
	if c.ServiceNextID < 1 {
		c.ServiceNextID = 1
	}
	c.ServicesSchema = 1
	syncLegacyServiceFields(c)
	after, _ := json.Marshal(c)
	return string(before) != string(after)
}

// syncLegacyServiceFields 将 Services[] 中各协议的主槽位反向镜像到顶层旧字段，
// 保证只读旧字段的脚本或 API（如 panel.json 里的 ss_port/svc_ss_enabled）始终保持一致。
func syncLegacyServiceFields(c *Config) {
	if c == nil || (c.ServicesSchema < 1 && len(c.Services) == 0) {
		return
	}
	pick := func(proto string) (ProxyService, bool) {
		for _, s := range c.Services {
			if s.ID == proto && s.Type == proto {
				return s, true
			}
		}
		for _, s := range c.Services {
			if s.Type == proto && s.Enabled {
				return s, true
			}
		}
		for _, s := range c.Services {
			if s.Type == proto {
				return s, true
			}
		}
		return ProxyService{}, false
	}
	if s, ok := pick("ss"); ok {
		c.SvcSSEnabled = boolStr(s.Enabled)
		if validPort(s.Port) {
			c.SSPort = s.Port
		}
		c.SSMethod = ssMethodOrDefault(s.Method)
	} else {
		c.SvcSSEnabled = "false"
	}
	if s, ok := pick("anytls"); ok {
		c.SvcAnyTLSEnabled = boolStr(s.Enabled)
		if validPort(s.Port) {
			c.AnyTLSPort = s.Port
		}
	} else {
		c.SvcAnyTLSEnabled = "false"
	}
	if s, ok := pick("socks"); ok {
		c.SvcSocksEnabled = boolStr(s.Enabled)
		if validPort(s.Port) {
			c.SocksPort = s.Port
		}
	} else {
		c.SvcSocksEnabled = "false"
	}
	if s, ok := pick("naive"); ok {
		c.SvcNaiveEnabled = boolStr(s.Enabled)
		if validPort(s.Port) {
			c.NaivePort = s.Port
		}
	} else {
		c.SvcNaiveEnabled = "false"
	}
}

// syncLegacyChangeToServices 在旧 API（portHandler/serviceHandler/svcInstallHandler/keyHandler）修改顶层字段后，
// 若配置已启用多端口 schema，同步更新对应默认槽位。
func syncLegacyChangeToServices(c *Config, proto string) {
	if c == nil || (c.ServicesSchema < 1 && len(c.Services) == 0) {
		return
	}
	idx := -1
	for i, s := range c.Services {
		if s.ID == proto && s.Type == proto {
			idx = i
			break
		}
	}
	if idx < 0 {
		for i, s := range c.Services {
			if s.Type == proto && s.Enabled {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		for i, s := range c.Services {
			if s.Type == proto {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		// 若默认槽位之前被删除，而旧 API 重新启用了该协议，则重建默认槽位。
		var s ProxyService
		switch proto {
		case "ss":
			s = ProxyService{ID: "ss", Type: "ss", Name: "Shadowsocks", Enabled: c.SvcSSEnabled == "true", Port: c.SSPort, Method: ssMethodOrDefault(c.SSMethod)}
		case "anytls":
			s = ProxyService{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: c.SvcAnyTLSEnabled == "true", Port: c.AnyTLSPort}
		case "socks":
			s = ProxyService{ID: "socks", Type: "socks", Name: "SOCKS5", Enabled: c.SvcSocksEnabled == "true", Port: c.SocksPort}
		case "naive":
			s = ProxyService{ID: "naive", Type: "naive", Name: "NaiveProxy", Enabled: c.SvcNaiveEnabled == "true", Port: c.NaivePort}
		default:
			return
		}
		c.Services = append(c.Services, s)
		return
	}
	switch proto {
	case "ss":
		c.Services[idx].Enabled = c.SvcSSEnabled == "true"
		if validPort(c.SSPort) {
			c.Services[idx].Port = c.SSPort
		}
		c.Services[idx].Method = ssMethodOrDefault(c.SSMethod)
	case "anytls":
		c.Services[idx].Enabled = c.SvcAnyTLSEnabled == "true"
		if validPort(c.AnyTLSPort) {
			c.Services[idx].Port = c.AnyTLSPort
		}
	case "socks":
		c.Services[idx].Enabled = c.SvcSocksEnabled == "true"
		if validPort(c.SocksPort) {
			c.Services[idx].Port = c.SocksPort
		}
	case "naive":
		c.Services[idx].Enabled = c.SvcNaiveEnabled == "true"
		if validPort(c.NaivePort) {
			c.Services[idx].Port = c.NaivePort
		}
	}
}

func findServiceByID(c Config, id string) (ProxyService, bool) {
	for _, s := range effectiveServices(c) {
		if s.ID == id {
			return s, true
		}
	}
	return ProxyService{}, false
}

type secretKV struct {
	k, v string
}

func readSecretsFileUnlocked() map[string]string {
	m := map[string]string{}
	data, err := os.ReadFile(secretsPath)
	if err != nil {
		return m
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		kv := strings.SplitN(line, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.TrimSpace(kv[0])
		if k != "" {
			m[k] = secretValue(kv[1])
		}
	}
	return m
}

// readAllSecretsMap 一次性读取 secrets.env 到 map，避免热路径中重复多次读盘；
// 写事务执行期间返回已提交快照，避免读到未提交或将回滚的中间密钥。
func readAllSecretsMap() map[string]string {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	if txInFlight && txCommittedSecrets != nil {
		return cloneStringMap(txCommittedSecrets)
	}
	return readSecretsFileUnlocked()
}

// writeSecretsBatch 在内存中一次性应用全部精确删除、前缀删除与键值更新，只执行一次原子写盘与 fsync。
func writeSecretsBatch(removeKeys []string, removePrefixes []string, setPairs []secretKV) error {
	for _, kv := range setPairs {
		if strings.ContainsAny(kv.k, "=\r\n\x00") || strings.TrimSpace(kv.k) == "" {
			return fmt.Errorf("非法的密钥键名")
		}
		if strings.ContainsAny(kv.v, "\r\n\x00") {
			return fmt.Errorf("凭证不能包含换行或 NUL")
		}
	}
	cfgMu.Lock()
	defer cfgMu.Unlock()
	data, err := os.ReadFile(secretsPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	delExact := make(map[string]bool, len(removeKeys))
	for _, k := range removeKeys {
		if k != "" {
			delExact[k] = true
		}
	}
	// 后写入同键覆盖前者，同时保留首次出现顺序
	setMap := make(map[string]string, len(setPairs))
	setOrder := make([]string, 0, len(setPairs))
	for _, kv := range setPairs {
		if _, exists := setMap[kv.k]; !exists {
			setOrder = append(setOrder, kv.k)
		}
		setMap[kv.k] = formatSecretValue(kv.v)
	}
	matchesRemove := func(k string) bool {
		if delExact[k] {
			return true
		}
		for _, pref := range removePrefixes {
			if pref != "" && strings.HasPrefix(k, pref) {
				return true
			}
		}
		return false
	}

	var lines []string
	written := make(map[string]bool, len(setMap))
	if len(data) > 0 {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSuffix(line, "\r")
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				lines = append(lines, line)
				continue
			}
			kv := strings.SplitN(trimmed, "=", 2)
			if len(kv) != 2 {
				lines = append(lines, line)
				continue
			}
			k := strings.TrimSpace(kv[0])
			if newVal, ok := setMap[k]; ok {
				if !written[k] {
					lines = append(lines, k+"="+newVal)
					written[k] = true
				}
				continue
			}
			if matchesRemove(k) {
				continue
			}
			lines = append(lines, line)
		}
	}
	for _, k := range setOrder {
		if !written[k] {
			lines = append(lines, k+"="+setMap[k])
			written[k] = true
		}
	}
	out := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if out != "" {
		out += "\n"
	}
	return atomicWrite(secretsPath, []byte(out))
}

func serviceSecretKeys(s ProxyService) []string {
	if isDefaultServiceID(s.ID) {
		switch s.Type {
		case "ss":
			return []string{"SS_METHOD", "SS_KEY"}
		case "anytls":
			return []string{"ANYTLS_PASS", "ANYTLS_UUID"}
		case "socks":
			return []string{"SOCKS_USER", "SOCKS_PASS"}
		case "naive":
			return []string{"NAIVE_USER", "NAIVE_PASS"}
		}
	}
	return []string{
		"SVC_" + s.ID + "_METHOD",
		"SVC_" + s.ID + "_KEY",
		"SVC_" + s.ID + "_PASS",
		"SVC_" + s.ID + "_UUID",
		"SVC_" + s.ID + "_USER",
	}
}

type serviceCreds struct {
	Method string
	Key    string
	User   string
	Pass   string
	UUID   string
}

func readServiceCredsFromMap(s ProxyService, m map[string]string) serviceCreds {
	var out serviceCreds
	switch s.Type {
	case "ss":
		if s.ID == "ss" {
			out.Method = ssMethodOrDefault(firstNonEmpty(m["SS_METHOD"], s.Method))
			out.Key = m["SS_KEY"]
		} else {
			out.Method = ssMethodOrDefault(firstNonEmpty(m["SVC_"+s.ID+"_METHOD"], s.Method))
			out.Key = m["SVC_"+s.ID+"_KEY"]
		}
	case "anytls":
		if s.ID == "anytls" {
			out.Pass = m["ANYTLS_PASS"]
			out.UUID = m["ANYTLS_UUID"]
		} else {
			out.Pass = m["SVC_"+s.ID+"_PASS"]
			out.UUID = m["SVC_"+s.ID+"_UUID"]
		}
	case "socks":
		if s.ID == "socks" {
			out.User = m["SOCKS_USER"]
			out.Pass = m["SOCKS_PASS"]
		} else {
			out.User = m["SVC_"+s.ID+"_USER"]
			out.Pass = m["SVC_"+s.ID+"_PASS"]
		}
	case "naive":
		if s.ID == "naive" {
			out.User = m["NAIVE_USER"]
			out.Pass = m["NAIVE_PASS"]
		} else {
			out.User = m["SVC_"+s.ID+"_USER"]
			out.Pass = m["SVC_"+s.ID+"_PASS"]
		}
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func randomHexBytes(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func randomUUIDv4() (string, error) {
	var ub [16]byte
	if _, err := rand.Read(ub[:]); err != nil {
		return "", err
	}
	ub[6] = (ub[6] & 0x0f) | 0x40
	ub[8] = (ub[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", ub[0:4], ub[4:6], ub[6:8], ub[8:10], ub[10:16]), nil
}

func generateSSKeyForMethod(method string) (string, error) {
	n := 16
	if strings.HasPrefix(method, "2022-blake3-aes-256") || method == "2022-blake3-chacha20-poly1305" {
		n = 32
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

func validateServiceCreds(svcType, method, key, user, pass string) (normMethod, normKey, normUser, normPass, errMsg string) {
	switch svcType {
	case "ss":
		normMethod = ssMethodOrDefault(method)
		if hasControlOrSpace(normMethod) {
			return "", "", "", "", "Shadowsocks 加密方式不能包含空白或控制字符"
		}
		nk, msg := normalizeSS2022Key(normMethod, key)
		if msg != "" {
			return "", "", "", "", msg
		}
		if strings.TrimSpace(nk) == "" || strings.ContainsAny(nk, "\r\n\x00") {
			return "", "", "", "", "Shadowsocks 密钥不能为空或包含换行"
		}
		return normMethod, nk, "", "", ""
	case "anytls":
		if strings.TrimSpace(pass) == "" || strings.ContainsAny(pass, "\r\n\x00") {
			return "", "", "", "", "AnyTLS 密码不能为空或包含换行"
		}
		return "", "", "", pass, ""
	case "socks":
		u := strings.TrimSpace(user)
		pw := strings.TrimSpace(pass)
		if u == "" || pw == "" {
			return "", "", "", "", "SOCKS5 用户名和密码均不能为空"
		}
		if strings.ContainsAny(u, ": \t\r\n") || strings.ContainsAny(pw, ": \t\r\n") {
			return "", "", "", "", "SOCKS5 用户名/密码不能包含冒号或空白字符"
		}
		return "", "", u, pw, ""
	case "naive":
		u := strings.TrimSpace(user)
		pw := strings.TrimSpace(pass)
		if u == "" || pw == "" {
			return "", "", "", "", "NaiveProxy 用户名和密码均不能为空"
		}
		const forbiddenNaiveChars = "{}:\"'#\\$"
		if hasControlOrSpace(u) || hasControlOrSpace(pw) ||
			strings.ContainsAny(u, forbiddenNaiveChars) || strings.ContainsAny(pw, forbiddenNaiveChars) {
			return "", "", "", "", "NaiveProxy 用户名/密码不能包含空白、控制字符或 {}:\"'#\\$ 等特殊字符（会破坏 Caddyfile 语法）"
		}
		return "", "", u, pw, ""
	default:
		return "", "", "", "", "不支持的代理服务协议"
	}
}

func writeServiceCreds(s ProxyService, creds serviceCreds) error {
	var ops []secretKV
	switch s.Type {
	case "ss":
		if s.ID == "ss" {
			ops = append(ops,
				secretKV{"SS_METHOD", ssMethodOrDefault(creds.Method)},
				secretKV{"SS_KEY", creds.Key},
			)
		} else {
			ops = append(ops,
				secretKV{"SVC_" + s.ID + "_METHOD", ssMethodOrDefault(creds.Method)},
				secretKV{"SVC_" + s.ID + "_KEY", creds.Key},
			)
		}
	case "anytls":
		uuidStr := creds.UUID
		if uuidStr == "" {
			var err error
			uuidStr, err = randomUUIDv4()
			if err != nil {
				return err
			}
		}
		if s.ID == "anytls" {
			ops = append(ops,
				secretKV{"ANYTLS_PASS", creds.Pass},
				secretKV{"ANYTLS_UUID", uuidStr},
			)
		} else {
			ops = append(ops,
				secretKV{"SVC_" + s.ID + "_PASS", creds.Pass},
				secretKV{"SVC_" + s.ID + "_UUID", uuidStr},
			)
		}
	case "socks":
		if s.ID == "socks" {
			ops = append(ops,
				secretKV{"SOCKS_USER", creds.User},
				secretKV{"SOCKS_PASS", creds.Pass},
			)
		} else {
			ops = append(ops,
				secretKV{"SVC_" + s.ID + "_USER", creds.User},
				secretKV{"SVC_" + s.ID + "_PASS", creds.Pass},
			)
		}
	case "naive":
		if s.ID == "naive" {
			ops = append(ops,
				secretKV{"NAIVE_USER", creds.User},
				secretKV{"NAIVE_PASS", creds.Pass},
			)
		} else {
			ops = append(ops,
				secretKV{"SVC_" + s.ID + "_USER", creds.User},
				secretKV{"SVC_" + s.ID + "_PASS", creds.Pass},
			)
		}
	}
	if len(ops) == 0 {
		return nil
	}
	return writeSecretsBatch(nil, nil, ops)
}

func ensureServiceCredsPresent(s ProxyService) error {
	normalizeProxyService(&s)
	m := readAllSecretsMap()
	creds := readServiceCredsFromMap(s, m)
	missing := (s.Type == "ss" && creds.Key == "") ||
		(s.Type == "anytls" && (creds.Pass == "" || creds.UUID == "")) ||
		((s.Type == "socks" || s.Type == "naive") && (creds.User == "" || creds.Pass == ""))
	if !missing {
		return nil
	}
	gen, err := generateServiceCreds(s.Type, s.Method)
	if err != nil {
		return err
	}
	if s.Type == "anytls" && creds.Pass != "" {
		gen.Pass = creds.Pass
	}
	if s.Type == "socks" || s.Type == "naive" {
		if creds.User != "" {
			gen.User = creds.User
		}
		if creds.Pass != "" {
			gen.Pass = creds.Pass
		}
	}
	return writeServiceCreds(s, gen)
}

func generateServiceCreds(svcType, method string) (serviceCreds, error) {
	var c serviceCreds
	switch svcType {
	case "ss":
		c.Method = ssMethodOrDefault(method)
		k, err := generateSSKeyForMethod(c.Method)
		if err != nil {
			return c, err
		}
		c.Key = k
	case "anytls":
		pw, err := randomHexBytes(12)
		if err != nil {
			return c, err
		}
		u, err := randomUUIDv4()
		if err != nil {
			return c, err
		}
		c.Pass = pw
		c.UUID = u
	case "socks", "naive":
		u, err := randomHexBytes(6)
		if err != nil {
			return c, err
		}
		pw, err := randomHexBytes(12)
		if err != nil {
			return c, err
		}
		c.User = u
		c.Pass = pw
	default:
		return c, fmt.Errorf("不支持的服务协议: %s", svcType)
	}
	return c, nil
}

func buildServiceURI(c Config, s ProxyService, creds serviceCreds, host string) string {
	if !validPort(s.Port) {
		return ""
	}
	protoShort := serviceProtoShort(s.Type)
	suffix := protoShort
	if !isDefaultServiceID(s.ID) {
		safeName := sanitizeLandingName(s.Name)
		if safeName == "unnamed" {
			safeName = s.ID
		}
		suffix = protoShort + "-" + safeName
	}
	frag := nodeFragment(c, suffix)
	switch s.Type {
	case "ss":
		if creds.Key == "" {
			return ""
		}
		ui := base64.RawURLEncoding.EncodeToString([]byte(ssMethodOrDefault(creds.Method) + ":" + creds.Key))
		return fmt.Sprintf("ss://%s@%s:%d#%s", ui, host, s.Port, frag)
	case "anytls":
		if creds.Pass == "" {
			return ""
		}
		return fmt.Sprintf("anytls://%s@%s:%d/?sni=%s#%s", url.User(creds.Pass).String(), host, s.Port, c.Domain, frag)
	case "socks":
		if creds.User == "" || creds.Pass == "" {
			return ""
		}
		return fmt.Sprintf("socks5://%s:%s@%s:%d#%s", url.QueryEscape(creds.User), url.QueryEscape(creds.Pass), host, s.Port, frag)
	case "naive":
		if creds.User == "" || creds.Pass == "" {
			return ""
		}
		return fmt.Sprintf("naive+https://%s:%s@%s:%d#%s", url.QueryEscape(creds.User), url.QueryEscape(creds.Pass), c.Domain, s.Port, frag)
	}
	return ""
}

func pickAvailableServicePort(c Config) int {
	used := usedPortsWithoutAPI(c)
	used[22] = true
	used[80] = true
	used[443] = true
	if validPort(c.SingBoxAPIPort) {
		used[c.SingBoxAPIPort] = true
	}
	for _, s := range effectiveServices(c) {
		if validPort(s.Port) {
			used[s.Port] = true
		}
	}
	for _, l := range c.Landings {
		if validPort(l.Port) {
			used[l.Port] = true
		}
	}
	const minPort, maxPort = 10000, 65535
	span := big.NewInt(maxPort - minPort + 1)
	for i := 0; i < 64; i++ {
		n, err := rand.Int(rand.Reader, span)
		if err != nil {
			break
		}
		p := minPort + int(n.Int64())
		if !used[p] {
			return p
		}
	}
	for p := 20000; p <= maxPort; p++ {
		if !used[p] {
			return p
		}
	}
	for p := minPort; p < 20000; p++ {
		if !used[p] {
			return p
		}
	}
	return 24501
}

func autoServiceName(c Config, svcType string) string {
	base := defaultServiceName(svcType)
	count := 0
	used := map[string]bool{}
	for _, s := range effectiveServices(c) {
		used[s.Name] = true
		if s.Type == svcType {
			count++
		}
	}
	if count == 0 && !used[base] {
		return base
	}
	for n := count + 1; n < count+100; n++ {
		cand := fmt.Sprintf("%s-%d", base, n)
		if !used[cand] {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d", base, c.ServiceNextID)
}

func serviceToMap(c Config, s ProxyService, secMap map[string]string, sbActive, caddyActive bool, connHost, bracketHost string) map[string]any {
	normalizeProxyService(&s)
	creds := readServiceCredsFromMap(s, secMap)
	unit := serviceUnit(s.Type)
	carrier := sbActive
	if unit == "caddy" {
		carrier = caddyActive
	}
	active := "inactive"
	if s.Enabled && carrier {
		active = "active"
	}
	uri := buildServiceURI(c, s, creds, bracketHost)
	host := connHost
	if s.Type == "naive" {
		host = c.Domain
	}
	m := map[string]any{
		"id":         s.ID,
		"type":       s.Type,
		"name":       s.Name,
		"enabled":    s.Enabled,
		"port":       s.Port,
		"unit":       unit,
		"active":     active,
		"host":       host,
		"uri":        uri,
		"is_default": isDefaultServiceID(s.ID),
	}
	switch s.Type {
	case "ss":
		m["method"] = creds.Method
		m["key"] = creds.Key
		m["password"] = creds.Key
	case "anytls":
		m["pass"] = creds.Pass
		m["password"] = creds.Pass
		m["sni"] = c.Domain
	case "socks":
		m["user"] = creds.User
		m["pass"] = creds.Pass
		m["password"] = creds.Pass
	case "naive":
		m["user"] = creds.User
		m["pass"] = creds.Pass
		m["password"] = creds.Pass
		m["sni"] = c.Domain
		m["disguise"] = s.Disguise
	}
	return m
}

func applyServiceProcess(svcType string, next Config) error {
	if svcType == "naive" {
		_, err := applyCaddyState(needCaddy(next))
		return err
	}
	_, err := applySingBoxState(needSingBox(next))
	return err
}

// applyServiceProcessForCurrentConfig 始终重新读取磁盘上当前生效的 panel.json，
// 确保 applyConfigTransaction 失败回滚后恢复旧进程状态，而不是错误沿用新配置的闭包快照。
func applyServiceProcessForCurrentConfig(svcType string) error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	return applyServiceProcess(svcType, c)
}

func serviceRuntimeChanged(oldSvc, newSvc ProxyService, oldCreds, newCreds serviceCreds) bool {
	if oldSvc.Enabled != newSvc.Enabled || oldSvc.Port != newSvc.Port || oldSvc.Type != newSvc.Type {
		return true
	}
	if !newSvc.Enabled {
		// 停用态修改未生效参数不会影响运行中的代理配置
		return false
	}
	switch newSvc.Type {
	case "ss":
		return ssMethodOrDefault(oldCreds.Method) != ssMethodOrDefault(newCreds.Method) || oldCreds.Key != newCreds.Key
	case "anytls":
		return oldCreds.Pass != newCreds.Pass || (newCreds.UUID != "" && oldCreds.UUID != newCreds.UUID)
	case "socks":
		return oldCreds.User != newCreds.User || oldCreds.Pass != newCreds.Pass
	case "naive":
		return oldCreds.User != newCreds.User || oldCreds.Pass != newCreds.Pass || oldSvc.Disguise != newSvc.Disguise
	}
	return true
}

var (
	serviceSingBoxPath = "/etc/sing-box/config.json"
	serviceCaddyPath   = "/etc/caddy/Caddyfile"
)

func serviceGeneratedPaths(svcType string) []string {
	if svcType == "naive" {
		return []string{serviceCaddyPath}
	}
	return []string{serviceSingBoxPath}
}

type servicePatch struct {
	ID       string  `json:"id"`
	Type     *string `json:"type"`
	Name     *string `json:"name"`
	Port     *int    `json:"port"`
	Enabled  *bool   `json:"enabled"`
	Method   *string `json:"method"`
	Key      *string `json:"key"`
	User     *string `json:"user"`
	Pass     *string `json:"pass"`
	Password *string `json:"password"`
	Disguise *string `json:"disguise"`
}

func (p servicePatch) passOrPassword() *string {
	if p.Pass != nil {
		return p.Pass
	}
	return p.Password
}

func servicesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		c, secMap := configAndSecretsSnapshot()
		svcs := effectiveServices(c)
		sbActive, caddyActive, _ := coreUnitsActive()
		connHost := nodeConnectHost(c)
		bracketHost := bracketIPv6Host(connHost)
		list := make([]map[string]any, 0, len(svcs))
		for _, s := range svcs {
			list = append(list, serviceToMap(c, s, secMap, sbActive, caddyActive, connHost, bracketHost))
		}
		jwrite(w, 200, map[string]any{"services": list})
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	serviceMutation(w, r, "create")
}

func serviceUpdateHandler(w http.ResponseWriter, r *http.Request) { serviceMutation(w, r, "update") }
func serviceDeleteHandler(w http.ResponseWriter, r *http.Request) { serviceMutation(w, r, "delete") }
func serviceRegenHandler(w http.ResponseWriter, r *http.Request)  { serviceMutation(w, r, "regen") }

func serviceMutation(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	// 先在写锁外完成有界请求体解码，避免慢客户端长时间占用全局配置锁。
	var p servicePatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()

	oldCfg := cloneConfig(configGet())
	next := cloneConfig(oldCfg)
	migrateServices(&next)

	switch action {
	case "create":
		if len(next.Services) >= maxServices {
			jerr(w, 400, fmt.Sprintf("最多支持 %d 个代理服务实例", maxServices))
			return
		}
		svcType := ""
		if p.Type != nil {
			svcType = strings.ToLower(strings.TrimSpace(*p.Type))
		}
		if !validServiceType(svcType) {
			jerr(w, 400, "type 必须为 anytls/naive/ss/socks")
			return
		}
		enabled := true
		if p.Enabled != nil {
			enabled = *p.Enabled
		}
		name := ""
		if p.Name != nil {
			name = strings.TrimSpace(*p.Name)
		}
		if name == "" {
			name = autoServiceName(next, svcType)
		}
		if utf8.RuneCountInString(name) > 64 || strings.ContainsAny(name, "\r\n\x00") {
			jerr(w, 400, "服务名称需为 1-64 字符且不能包含换行")
			return
		}
		port := 0
		if p.Port != nil {
			port = *p.Port
		}
		if port == 0 {
			port = pickAvailableServicePort(next)
		} else if !validPort(port) {
			jerr(w, 400, "端口必须在 1-65535 范围")
			return
		}
		method := ""
		if svcType == "ss" {
			if p.Method != nil {
				method = ssMethodOrDefault(*p.Method)
			} else {
				method = "2022-blake3-aes-128-gcm"
			}
		}
		disguise := ""
		if svcType == "naive" && p.Disguise != nil {
			disguise = strings.TrimSpace(*p.Disguise)
			if disguise != "" && !validateDisguise(disguise) {
				jerr(w, 400, "NaiveProxy 伪装配置非法（必须为 page 或合法 http(s) URL）")
				return
			}
		}

		// 凭证：留空自动生成强随机密钥；用户手填则按协议严格校验
		genCreds, err := generateServiceCreds(svcType, method)
		if err != nil {
			jerr(w, 500, "生成服务密钥失败: "+err.Error())
			return
		}
		creds := genCreds
		switch svcType {
		case "ss":
			if p.Key != nil && strings.TrimSpace(*p.Key) != "" {
				creds.Key = *p.Key
			}
		case "anytls":
			if pw := p.passOrPassword(); pw != nil && strings.TrimSpace(*pw) != "" {
				creds.Pass = *pw
			}
		case "socks", "naive":
			if p.User != nil && strings.TrimSpace(*p.User) != "" {
				creds.User = *p.User
			}
			if pw := p.passOrPassword(); pw != nil && strings.TrimSpace(*pw) != "" {
				creds.Pass = *pw
			}
		}
		nm, nk, nu, np, msg := validateServiceCreds(svcType, creds.Method, creds.Key, creds.User, creds.Pass)
		if msg != "" {
			jerr(w, 400, msg)
			return
		}
		creds.Method, creds.Key, creds.User, creds.Pass = nm, nk, nu, np

		id := strconv.Itoa(next.ServiceNextID)
		next.ServiceNextID++
		svc := ProxyService{
			ID:       id,
			Type:     svcType,
			Name:     name,
			Enabled:  enabled,
			Port:     port,
			Method:   creds.Method,
			Disguise: disguise,
		}
		normalizeProxyService(&svc)
		next.Services = append(next.Services, svc)
		syncLegacyServiceFields(&next)
		if msg := portConflicts(next); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		if err := applyConfigTransaction(next, func() error {
			return writeServiceCreds(svc, creds)
		}, func() error {
			return applyServiceProcessForCurrentConfig(svc.Type)
		}, serviceGeneratedPaths(svc.Type)); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		cur := configGet()
		fwSync := syncFirewallForConfigChange(oldCfg, cur)
		secMap := readAllSecretsMap()
		sbActive, caddyActive, _ := coreUnitsActive()
		connHost := nodeConnectHost(cur)
		resp := map[string]any{
			"ok":      true,
			"service": serviceToMap(cur, svc, secMap, sbActive, caddyActive, connHost, bracketIPv6Host(connHost)),
		}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
		return

	case "update":
		idx := -1
		for i := range next.Services {
			if next.Services[i].ID == p.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			jerr(w, 404, "未找到代理服务: "+p.ID)
			return
		}
		svc := next.Services[idx]
		normalizeProxyService(&svc)
		oldSvc := svc
		secMap := readAllSecretsMap()
		oldCreds := readServiceCredsFromMap(svc, secMap)
		creds := oldCreds
		credsChanged := false

		if p.Name != nil {
			name := strings.TrimSpace(*p.Name)
			if name == "" || utf8.RuneCountInString(name) > 64 || strings.ContainsAny(name, "\r\n\x00") {
				jerr(w, 400, "服务名称需为 1-64 字符且不能包含换行")
				return
			}
			svc.Name = name
		}
		if p.Port != nil {
			if !validPort(*p.Port) {
				jerr(w, 400, "端口必须在 1-65535 范围")
				return
			}
			svc.Port = *p.Port
		}
		if p.Enabled != nil {
			svc.Enabled = *p.Enabled
		}
		if svc.Type == "ss" {
			if p.Method != nil {
				creds.Method = ssMethodOrDefault(*p.Method)
				svc.Method = creds.Method
				credsChanged = true
			}
			if p.Key != nil {
				creds.Key = *p.Key
				credsChanged = true
			}
		} else if svc.Type == "anytls" {
			if pw := p.passOrPassword(); pw != nil {
				creds.Pass = *pw
				credsChanged = true
			}
		} else if svc.Type == "socks" || svc.Type == "naive" {
			if p.User != nil {
				creds.User = *p.User
				credsChanged = true
			}
			if pw := p.passOrPassword(); pw != nil {
				creds.Pass = *pw
				credsChanged = true
			}
		}
		if svc.Type == "naive" && p.Disguise != nil {
			d := strings.TrimSpace(*p.Disguise)
			if d != "" && !validateDisguise(d) {
				jerr(w, 400, "NaiveProxy 伪装配置非法（必须为 page 或合法 http(s) URL）")
				return
			}
			svc.Disguise = d
		}
		// 若启用时尚未初始化凭证，且本次未显式传空凭证，自动生成一套强密钥
		if svc.Enabled && !credsChanged {
			missing := (svc.Type == "ss" && creds.Key == "") ||
				(svc.Type == "anytls" && (creds.Pass == "" || creds.UUID == "")) ||
				((svc.Type == "socks" || svc.Type == "naive") && (creds.User == "" || creds.Pass == ""))
			if missing {
				gen, err := generateServiceCreds(svc.Type, svc.Method)
				if err != nil {
					jerr(w, 500, "生成服务密钥失败: "+err.Error())
					return
				}
				if svc.Type == "anytls" && creds.Pass != "" {
					gen.Pass = creds.Pass
				}
				creds = gen
				credsChanged = true
			}
		}
		if credsChanged {
			nm, nk, nu, np, msg := validateServiceCreds(svc.Type, creds.Method, creds.Key, creds.User, creds.Pass)
			if msg != "" {
				jerr(w, 400, msg)
				return
			}
			creds.Method, creds.Key, creds.User, creds.Pass = nm, nk, nu, np
			if svc.Type == "ss" {
				svc.Method = nm
			}
		}
		next.Services[idx] = svc
		syncLegacyServiceFields(&next)
		if msg := portConflicts(next); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		credsActuallyChanged := credsChanged && creds != oldCreds
		runtimeChanged := serviceRuntimeChanged(oldSvc, svc, oldCreds, creds)
		metaChanged := oldSvc != svc || credsActuallyChanged
		if metaChanged {
			applyFn := func() error {
				if !runtimeChanged {
					return nil
				}
				return applyServiceProcessForCurrentConfig(svc.Type)
			}
			genPaths := serviceGeneratedPaths(svc.Type)
			if !runtimeChanged {
				genPaths = nil
			}
			if err := applyConfigTransaction(next, func() error {
				if credsActuallyChanged {
					return writeServiceCreds(svc, creds)
				}
				return nil
			}, applyFn, genPaths); err != nil {
				jerr(w, 500, err.Error())
				return
			}
		}
		cur, freshSec := configAndSecretsSnapshot()
		var fwSync *fwSyncSummary
		if metaChanged {
			fwSync = syncFirewallForConfigChange(oldCfg, cur)
		}
		sbActive, caddyActive, _ := coreUnitsActive()
		connHost := nodeConnectHost(cur)
		resp := map[string]any{
			"ok":        true,
			"restarted": runtimeChanged,
			"service":   serviceToMap(cur, svc, freshSec, sbActive, caddyActive, connHost, bracketIPv6Host(connHost)),
		}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
		return

	case "regen":
		idx := -1
		for i := range next.Services {
			if next.Services[i].ID == p.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			jerr(w, 404, "未找到代理服务: "+p.ID)
			return
		}
		svc := next.Services[idx]
		normalizeProxyService(&svc)
		creds, err := generateServiceCreds(svc.Type, svc.Method)
		if err != nil {
			jerr(w, 500, "生成服务密钥失败: "+err.Error())
			return
		}
		applyFn := func() error {
			if !svc.Enabled {
				return nil
			}
			return applyServiceProcessForCurrentConfig(svc.Type)
		}
		genPaths := serviceGeneratedPaths(svc.Type)
		if !svc.Enabled {
			genPaths = nil
		}
		if err := applyConfigTransaction(next, func() error {
			return writeServiceCreds(svc, creds)
		}, applyFn, genPaths); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		cur, freshSec := configAndSecretsSnapshot()
		sbActive, caddyActive, _ := coreUnitsActive()
		connHost := nodeConnectHost(cur)
		jwrite(w, 200, map[string]any{
			"ok":      true,
			"service": serviceToMap(cur, svc, freshSec, sbActive, caddyActive, connHost, bracketIPv6Host(connHost)),
		})
		return

	case "delete":
		idx := -1
		for i := range next.Services {
			if next.Services[i].ID == p.ID {
				idx = i
				break
			}
		}
		if idx < 0 {
			jerr(w, 404, "未找到代理服务: "+p.ID)
			return
		}
		removed := next.Services[idx]
		next.Services = append(next.Services[:idx], next.Services[idx+1:]...)
		if next.Services == nil {
			next.Services = []ProxyService{}
		}
		syncLegacyServiceFields(&next)
		applyFn := func() error {
			if !removed.Enabled {
				return nil
			}
			return applyServiceProcessForCurrentConfig(removed.Type)
		}
		genPaths := serviceGeneratedPaths(removed.Type)
		if !removed.Enabled {
			genPaths = nil
		}
		if err := applyConfigTransaction(next, func() error {
			// 所有代理服务（含初始默认槽位与扩展实例）删除时均同步清理对应凭证，彻底清除残留。
			return writeSecretsBatch(serviceSecretKeys(removed), nil, nil)
		}, applyFn, genPaths); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		fwSync := syncFirewallForConfigChange(oldCfg, configGet())
		resp := map[string]any{
			"ok":           true,
			"deleted":      removed.ID,
			"deleted_name": removed.Name,
			"deleted_port": removed.Port,
		}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
		return
	}
}
