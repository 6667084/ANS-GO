package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	s.LandingID = strings.TrimSpace(s.LandingID)
	if strings.EqualFold(s.LandingID, "direct") {
		s.LandingID = ""
	}
	s.FailoverIDs = normalizeFailoverIDs(s.FailoverIDs)
	if s.Type == "ss" {
		s.Method = ssMethodOrDefault(s.Method)
		s.Disguise = ""
	} else if s.Type == "naive" {
		s.Method = ""
		s.Disguise = strings.TrimSpace(s.Disguise)
		s.LandingID = ""
		s.FailoverIDs = nil
	} else {
		s.Method = ""
		s.Disguise = ""
	}
	if s.LandingID == "" {
		s.FailoverIDs = nil
	} else if len(s.FailoverIDs) > 0 {
		filtered := make([]string, 0, len(s.FailoverIDs))
		for _, fid := range s.FailoverIDs {
			if fid != s.LandingID {
				filtered = append(filtered, fid)
			}
		}
		if len(filtered) == 0 {
			s.FailoverIDs = nil
		} else {
			s.FailoverIDs = filtered
		}
	}
}

func proxyServiceEqual(a, b ProxyService) bool {
	return a.ID == b.ID &&
		a.Type == b.Type &&
		a.Name == b.Name &&
		a.Enabled == b.Enabled &&
		a.Port == b.Port &&
		a.Method == b.Method &&
		a.Disguise == b.Disguise &&
		a.LandingID == b.LandingID &&
		stringSliceEqual(a.FailoverIDs, b.FailoverIDs)
}

func serviceReferencesLanding(s ProxyService, landingID string) bool {
	if s.Type == "naive" || landingID == "" {
		return false
	}
	if strings.TrimSpace(s.LandingID) == landingID {
		return true
	}
	for _, fid := range s.FailoverIDs {
		if strings.TrimSpace(fid) == landingID {
			return true
		}
	}
	return false
}

func landingUsedByServices(c Config, landingID string) []map[string]any {
	out := []map[string]any{}
	if landingID == "" {
		return out
	}
	for _, s := range effectiveServices(c) {
		if s.Type == "naive" {
			continue
		}
		role := ""
		if s.LandingID == landingID {
			role = "primary"
		} else {
			for _, fid := range s.FailoverIDs {
				if fid == landingID {
					role = "failover"
					break
				}
			}
		}
		if role != "" {
			out = append(out, map[string]any{
				"id":      s.ID,
				"name":    s.Name,
				"type":    s.Type,
				"port":    s.Port,
				"enabled": s.Enabled,
				"role":    role,
			})
		}
	}
	return out
}

func validateServiceLanding(c Config, s ProxyService) string {
	svcType := strings.ToLower(strings.TrimSpace(s.Type))
	lid := strings.TrimSpace(s.LandingID)
	if strings.EqualFold(lid, "direct") {
		lid = ""
	}
	fids := normalizeFailoverIDs(s.FailoverIDs)
	if svcType == "naive" {
		if lid != "" || len(fids) > 0 {
			return "NaiveProxy 由 Caddy 承载，仅支持本机直连，不能绑定 sing-box 落地节点"
		}
		return ""
	}
	if lid == "" {
		if len(fids) > 0 {
			return "请先选择主落地节点后再配置兜底落地"
		}
		return ""
	}
	byID := make(map[string]LandingService, len(c.Landings))
	for _, item := range c.Landings {
		normalizeLanding(&item)
		byID[item.ID] = item
	}
	primary, ok := byID[lid]
	if !ok {
		return fmt.Sprintf("代理服务「%s」指定的主落地节点 #%s 不存在", s.Name, lid)
	}
	if !primary.RemoteEnabled {
		return fmt.Sprintf("代理服务「%s」指定的主落地节点「%s」未启用远端出口，请先完善该落地节点的协议与连接信息", s.Name, primary.Name)
	}
	trialPrimary := primary
	if msg := validateLandingRemote(&trialPrimary); msg != "" {
		return fmt.Sprintf("代理服务「%s」的主落地节点「%s」配置无效：%s", s.Name, primary.Name, msg)
	}
	if len(fids) > maxFailoverIDs {
		return fmt.Sprintf("每个代理服务最多选择 %d 个兜底落地节点", maxFailoverIDs)
	}
	for _, fid := range fids {
		if fid == lid {
			return fmt.Sprintf("代理服务「%s」的兜底落地节点不能与主落地节点相同", s.Name)
		}
		if fid == "direct" {
			continue
		}
		target, exists := byID[fid]
		if !exists {
			return fmt.Sprintf("代理服务「%s」指定的兜底落地节点 #%s 不存在", s.Name, fid)
		}
		if !target.RemoteEnabled {
			return fmt.Sprintf("代理服务「%s」的兜底落地节点「%s」未启用远端出口", s.Name, target.Name)
		}
		trial := target
		if msg := validateLandingRemote(&trial); msg != "" {
			return fmt.Sprintf("代理服务「%s」的兜底落地节点「%s」配置无效：%s", s.Name, target.Name, msg)
		}
	}
	return ""
}

func validateAllServicesFailover(c Config) string {
	for _, s := range effectiveServices(c) {
		if msg := validateServiceLanding(c, s); msg != "" {
			return msg
		}
	}
	return ""
}

// migrateLegacyLandingInbounds 将历史版本中开启了独立 AnyTLS 入站的落地服务（landings_schema < 4）
// 平滑迁移为标准代理服务（services[]），原样保留端口、AnyTLS 密码/UUID 与主备出口链路，
// 同时把 landings[] 精简为纯远端出口节点（enabled=false, port=0）。
func migrateLegacyLandingInbounds(c *Config) ([]string, error) {
	if c == nil || c.LandingsSchema >= 4 {
		return nil, nil
	}
	migrateServices(c)
	// 先展开每条启用落地的完整级联故障转移链，再统一改写，避免后续清空影响上游展开。
	chains := make(map[string][]string, len(c.Landings))
	for _, l := range c.Landings {
		if !l.Enabled || !validPort(l.Port) {
			continue
		}
		if ch := resolveLandingFailoverChain(*c, l); len(ch) >= 2 {
			backups := make([]string, 0, len(ch)-1)
			for _, cand := range ch[1:] {
				if cand.ID != "" && cand.ID != l.ID {
					backups = append(backups, cand.ID)
				}
			}
			chains[l.ID] = backups
		}
	}

	// 迁移前先核算代理服务容量上限，避免部分迁移并丢失超出容量的旧落地入站。
	needPromote := 0
	for i := range c.Landings {
		tmp := c.Landings[i]
		normalizeLanding(&tmp)
		if tmp.Enabled && validPort(tmp.Port) {
			needPromote++
		}
	}
	if len(c.Services)+needPromote > maxServices {
		return nil, fmt.Errorf("历史落地入站共 %d 个，迁移后代理服务总数将达 %d 超过上限 %d；已保留原落地入站未做部分迁移，请先清理多余代理服务后重启面板", needPromote, len(c.Services)+needPromote, maxServices)
	}

	trial := cloneConfig(*c)

	// 先将存量代理服务（含暂未启用项）通过落地级联展开的完整故障转移链平铺到服务自身，
	// 防止后续清空落地 failover_ids 时截断已有级联链；若展开长度超限则整体中止。
	for i := range trial.Services {
		s := &trial.Services[i]
		if s.Type == "naive" || strings.TrimSpace(s.LandingID) == "" {
			continue
		}
		probeSvc := *s
		probeSvc.Enabled = true
		if full := resolveServiceFailoverChain(trial, probeSvc); len(full) >= 2 {
			backups := make([]string, 0, len(full)-1)
			for _, cand := range full[1:] {
				if cand.ID != "" && cand.ID != s.LandingID {
					backups = append(backups, cand.ID)
				}
			}
			if len(backups) > maxFailoverIDs {
				return nil, fmt.Errorf("代理服务「%s」级联兜底展开后共 %d 个（上限 %d），已保留原配置未做迁移", s.Name, len(backups), maxFailoverIDs)
			}
			s.FailoverIDs = backups
			normalizeProxyService(s)
		}
	}

	secMap := readAllSecretsMap()
	usedNames := map[string]bool{}
	for _, s := range trial.Services {
		usedNames[s.Name] = true
	}
	var promoted []string
	var secretOps []secretKV
	for i := range trial.Landings {
		l := &trial.Landings[i]
		normalizeLanding(l)
		if l.Enabled && validPort(l.Port) {
			newID := strconv.Itoa(trial.ServiceNextID)
			trial.ServiceNextID++
			name := strings.TrimSpace(l.Name)
			if name == "" {
				name = "落地-" + l.ID
			}
			if usedNames[name] {
				cand := name + " (AnyTLS)"
				if !usedNames[cand] {
					name = cand
				} else {
					name = fmt.Sprintf("%s-%s", name, newID)
				}
			}
			usedNames[name] = true
			svc := ProxyService{
				ID:      newID,
				Type:    "anytls",
				Name:    truncateRunes(name, 64),
				Enabled: true,
				Port:    l.Port,
			}
			if l.RemoteEnabled {
				checkL := *l
				if validateLandingRemote(&checkL) == "" {
					svc.LandingID = l.ID
					if backups := chains[l.ID]; len(backups) > 0 {
						if len(backups) > maxFailoverIDs {
							return nil, fmt.Errorf("历史落地 #%s「%s」故障转移链展开后共 %d 个（上限 %d），已保留原配置未做迁移", l.ID, l.Name, len(backups), maxFailoverIDs)
						}
						svc.FailoverIDs = backups
					}
				}
			}
			normalizeProxyService(&svc)

			pass := strings.TrimSpace(secMap["LANDING_"+l.ID+"_PASS"])
			uuidStr := strings.TrimSpace(secMap["LANDING_"+l.ID+"_UUID"])
			if pass == "" {
				var err error
				pass, err = randomHexBytes(12)
				if err != nil {
					return nil, err
				}
			}
			if uuidStr == "" {
				var err error
				uuidStr, err = randomUUIDv4()
				if err != nil {
					return nil, err
				}
			}
			secretOps = append(secretOps,
				secretKV{k: "SVC_" + newID + "_PASS", v: pass},
				secretKV{k: "SVC_" + newID + "_UUID", v: uuidStr},
			)
			trial.Services = append(trial.Services, svc)
			promoted = append(promoted, newID)
		}
		l.Enabled = false
		l.Port = 0
		l.FailoverIDs = nil
		l.FailoverID = ""
	}
	if msg := validateAllServicesFailover(trial); msg != "" {
		return nil, errors.New("落地迁移校验失败: " + msg)
	}
	if len(secretOps) > 0 {
		if err := writeSecretsBatch(nil, nil, secretOps); err != nil {
			return nil, err
		}
	}
	syncLegacyServiceFields(&trial)
	trial.LandingsSchema = 4
	*c = trial
	return promoted, nil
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

// stableIDLess 按稳定 ID 顺序严格全序比较（纯数字按数值升序优先，同值按字典序破平局，其次按字典序），与展示排序无关。
func stableIDLess(a, b string) bool {
	if a == b {
		return false
	}
	na, erra := strconv.Atoi(a)
	nb, errb := strconv.Atoi(b)
	if erra == nil && errb == nil {
		if na != nb {
			return na < nb
		}
		return a < b
	}
	if erra == nil {
		return true
	}
	if errb == nil {
		return false
	}
	return a < b
}

// pickStableServiceIndex 按稳定 ID 选出某协议的主槽位索引（默认槽位 ID 优先，其次最小稳定 ID），
// 不随展示排序或启停状态切换而漂移到其他实例。
func pickStableServiceIndex(services []ProxyService, proto string) int {
	for i, s := range services {
		if s.ID == proto && s.Type == proto {
			return i
		}
	}
	best := -1
	for i, s := range services {
		if s.Type != proto {
			continue
		}
		if best < 0 || stableIDLess(s.ID, services[best].ID) {
			best = i
		}
	}
	return best
}

// syncLegacyServiceFields 将 Services[] 中各协议的主槽位反向镜像到顶层旧字段，
// 保证只读旧字段的脚本或 API（如 panel.json 里的 ss_port/svc_ss_enabled）始终保持一致，
// 且不因用户拖动展示顺序而漂移。
func syncLegacyServiceFields(c *Config) {
	if c == nil || (c.ServicesSchema < 1 && len(c.Services) == 0) {
		return
	}
	pick := func(proto string) (ProxyService, bool) {
		if idx := pickStableServiceIndex(c.Services, proto); idx >= 0 {
			return c.Services[idx], true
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
	idx := pickStableServiceIndex(c.Services, proto)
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
	fids := normalizeFailoverIDs(s.FailoverIDs)
	if fids == nil {
		fids = []string{}
	}
	remoteVia := "direct"
	landingName := ""
	landingRemoteType := ""
	landingRemoteAddr := ""
	if s.Type != "naive" && s.LandingID != "" {
		for _, l := range c.Landings {
			if l.ID == s.LandingID {
				normalizeLanding(&l)
				landingName = l.Name
				if l.RemoteEnabled {
					landingRemoteType = l.RemoteType
					if l.RemoteType == "socks" {
						remoteVia = "socks5-landing"
					} else {
						remoteVia = "ss-landing"
					}
					if strings.TrimSpace(l.RemoteHost) != "" && validPort(l.RemotePort) {
						landingRemoteAddr = fmt.Sprintf("%s:%d", strings.TrimSpace(l.RemoteHost), l.RemotePort)
					}
				}
				break
			}
		}
	}
	m := map[string]any{
		"id":                  s.ID,
		"type":                s.Type,
		"name":                s.Name,
		"enabled":             s.Enabled,
		"port":                s.Port,
		"unit":                unit,
		"active":              active,
		"host":                host,
		"uri":                 uri,
		"is_default":          isDefaultServiceID(s.ID),
		"landing_id":          s.LandingID,
		"landing_name":        landingName,
		"landing_remote_type": landingRemoteType,
		"landing_remote_addr": landingRemoteAddr,
		"failover_ids":        fids,
		"remote_via":          remoteVia,
	}
	if chain := resolveServiceFailoverChain(c, s); len(chain) >= 2 {
		m["failover_chain"] = chain
		m["failover_state"] = failoverMgr.SnapshotForService(c, s)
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
	if oldSvc.LandingID != newSvc.LandingID || !stringSliceEqual(oldSvc.FailoverIDs, newSvc.FailoverIDs) {
		return true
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
	ID          string    `json:"id"`
	Type        *string   `json:"type"`
	Name        *string   `json:"name"`
	Port        *int      `json:"port"`
	Enabled     *bool     `json:"enabled"`
	Method      *string   `json:"method"`
	Key         *string   `json:"key"`
	User        *string   `json:"user"`
	Pass        *string   `json:"pass"`
	Password    *string   `json:"password"`
	Disguise    *string   `json:"disguise"`
	LandingID   *string   `json:"landing_id"`
	FailoverIDs *[]string `json:"failover_ids"`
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
		if p.LandingID != nil {
			svc.LandingID = strings.TrimSpace(*p.LandingID)
		}
		if p.FailoverIDs != nil {
			svc.FailoverIDs = normalizeFailoverIDs(*p.FailoverIDs)
		}
		if msg := validateServiceLanding(next, svc); msg != "" {
			jerr(w, 400, msg)
			return
		}
		normalizeProxyService(&svc)
		next.Services = append(next.Services, svc)
		syncLegacyServiceFields(&next)
		needAPISecret := false
		if len(resolveServiceFailoverChain(next, svc)) >= 2 {
			ensureSingBoxAPIPort(&next)
			needAPISecret = true
		}
		if msg := portConflicts(next); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		if err := applyConfigTransaction(next, func() error {
			if err := writeServiceCreds(svc, creds); err != nil {
				return err
			}
			if needAPISecret {
				return ensureSingBoxAPISecret()
			}
			return nil
		}, func() error {
			return applyServiceProcessForCurrentConfig(svc.Type)
		}, serviceGeneratedPaths(svc.Type)); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		if svc.Type != "naive" {
			failoverMgr.NotifyConfigChanged()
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
		if p.LandingID != nil {
			lid := strings.TrimSpace(*p.LandingID)
			if strings.EqualFold(lid, "direct") {
				lid = ""
			}
			svc.LandingID = lid
			if lid == "" && p.FailoverIDs == nil {
				svc.FailoverIDs = nil
			}
		}
		if p.FailoverIDs != nil {
			svc.FailoverIDs = normalizeFailoverIDs(*p.FailoverIDs)
		}
		if msg := validateServiceLanding(next, svc); msg != "" {
			jerr(w, 400, msg)
			return
		}
		normalizeProxyService(&svc)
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
		needAPISecret := false
		if len(resolveServiceFailoverChain(next, svc)) >= 2 {
			ensureSingBoxAPIPort(&next)
			needAPISecret = true
		}
		if msg := portConflicts(next); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		if oldSvc.Port != svc.Port && validPort(oldSvc.Port) && validPort(svc.Port) {
			migrateFirewallPolicyPort(&next, oldSvc.Port, svc.Port)
		}
		credsActuallyChanged := credsChanged && creds != oldCreds
		runtimeChanged := serviceRuntimeChanged(oldSvc, svc, oldCreds, creds) || next.SingBoxAPIPort != oldCfg.SingBoxAPIPort
		metaChanged := !proxyServiceEqual(oldSvc, svc) || credsActuallyChanged || next.SingBoxAPIPort != oldCfg.SingBoxAPIPort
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
					if err := writeServiceCreds(svc, creds); err != nil {
						return err
					}
				}
				if needAPISecret {
					return ensureSingBoxAPISecret()
				}
				return nil
			}, applyFn, genPaths); err != nil {
				jerr(w, 500, err.Error())
				return
			}
		}
		if runtimeChanged && svc.Type != "naive" {
			failoverMgr.NotifyConfigChanged()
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
		if firewallAutoCleanupEnabled(next) && validPort(removed.Port) && !isRequiredPort(next, removed.Port) {
			removeFirewallPolicy(&next, removed.Port)
		}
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
		if removed.Type != "naive" {
			failoverMgr.NotifyConfigChanged()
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

func serviceReorderHandler(w http.ResponseWriter, r *http.Request) {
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
		migrateServices(next)
		if len(next.Services) == 0 {
			if len(req.IDs) == 0 {
				outIDs = []string{}
				return false, nil
			}
			return false, httpStatusError{code: 400, msg: "当前没有可排序的代理服务"}
		}
		if len(req.IDs) != len(next.Services) {
			return false, httpStatusError{code: 400, msg: "排序列表必须包含全部现有代理服务，请刷新页面后重试"}
		}
		byID := make(map[string]ProxyService, len(next.Services))
		for _, s := range next.Services {
			byID[s.ID] = s
		}
		reordered := make([]ProxyService, 0, len(next.Services))
		ids := make([]string, 0, len(next.Services))
		seen := make(map[string]bool, len(next.Services))
		diff := false
		for i, raw := range req.IDs {
			id := strings.TrimSpace(raw)
			if id == "" || seen[id] {
				return false, httpStatusError{code: 400, msg: "排序列表包含空或重复的代理服务 ID"}
			}
			item, ok := byID[id]
			if !ok {
				return false, httpStatusError{code: 400, msg: "排序列表包含不存在的代理服务 ID: " + id}
			}
			seen[id] = true
			reordered = append(reordered, item)
			ids = append(ids, id)
			if next.Services[i].ID != id {
				diff = true
			}
		}
		outIDs = ids
		if !diff {
			return false, nil
		}
		next.Services = reordered
		syncLegacyServiceFields(next)
		return true, nil
	})
	if err != nil {
		var hErr httpStatusError
		if errors.As(err, &hErr) {
			jerr(w, hErr.code, hErr.msg)
			return
		}
		jerr(w, 500, "保存代理服务排序失败: "+err.Error())
		return
	}
	jwrite(w, 200, map[string]any{"ok": true, "changed": changed, "ids": outIDs})
}
