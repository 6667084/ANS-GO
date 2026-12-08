package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	_ "embed"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed web/qrcode.min.js
var qrcodeJS []byte

var (
	binGenConf        = "/usr/local/bin/ansgo-genconf"
	binAdmin          = "/usr/local/bin/ansgo-admin"
	binAcme           = "/root/.acme.sh/acme.sh"
	binCertIssue      = "/etc/ansgo-deploy/ansgo-cert-issue.sh"
	binManualCertSync = "/usr/local/bin/ansgo-sync-manual-cert"
	dockerRuntimeCert = "/etc/ssl/ansgo/fullchain.pem"
	dockerRuntimeKey  = "/etc/ssl/ansgo/privkey.pem"
)

// acmeAccountConf：Dynu 凭证经 acme.sh _saveaccountconf_mutable 持久化于此。
// 续期 cron 不带环境变量，必须事先写进这个文件，续期才能读到凭证。
// 设为变量（而非常量）便于测试覆盖路径（生产运行时值不变），与 confPath/secretsPath 同口径。
var acmeAccountConf = "/root/.acme.sh/account.conf"

var healthSlots = make(chan struct{}, 2)

func isDockerMode() bool {
	if os.Getenv("ANSGO_DOCKER") == "1" {
		return true
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	return false
}

func adminCmdHint(args string) string {
	prefix := ""
	if isDockerMode() {
		prefix = "docker exec ansgo "
		if args == "panel-pass" {
			prefix = "docker exec -it ansgo "
		}
	}
	return prefix + "ansgo-admin " + args
}

// ===================== 路由根 =====================

func rootHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	c := configGet()
	p := r.URL.Path

	// 访问不带尾斜杠 -> 跳转
	if p == strings.TrimRight(c.URLPath, "/") && p != "" {
		http.Redirect(w, r, c.URLPath, http.StatusFound)
		return
	}
	if !strings.HasPrefix(p, c.URLPath) {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(p, c.URLPath)
	if strings.HasPrefix(rel, "api/") {
		w.Header().Set("X-ANSGO-Version", version)
	}
	maxBody := int64(64 * 1024)
	if rel == "api/config/import" {
		maxBody = maxImportBodyBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)

	if strings.HasPrefix(rel, "api/system/") {
		handlers := map[string]http.HandlerFunc{
			"info": systemInfoHandler, "check-update": systemCheckUpdateHandler, "upgrade": systemUpgradeHandler,
			"upgrade-status": systemUpgradeStatusHandler, "auto-upgrade": systemAutoUpgradeHandler, "cleanup": systemCleanupHandler,
		}
		if h, ok := handlers[strings.TrimPrefix(rel, "api/system/")]; ok {
			requireAuth(h)(w, r)
			return
		}
	}
	switch {
	case rel == "" || rel == "/" || rel == "index.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// v1.5.32：HTML 禁止缓存。面板 SPA 是单 HTML（JS 内联），升级后二进制内嵌的新版
		// HTML 必须立即下发，否则浏览器用缓存的旧 HTML（旧 JS）→ 看起来"升级没生效"。
		// qrcode.min.js 仍可长缓存（内容稳定，文件名不变但体积大）。
		w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
		title := panelDisplayTitle(c)
		page := strings.Replace(string(indexHTML), "<title>ANS-GO 管理面板</title>", "<title>"+html.EscapeString(title)+"</title>", 1)
		page = strings.Replace(page, "__ANSGO_VERSION__", html.EscapeString(version), 1)
		w.Write([]byte(page))
	case rel == "static/qrcode.min.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(qrcodeJS)
	case rel == "api/auth":
		authCheckHandler(w, r)
	case rel == "api/login":
		loginHandler(w, r)
	case rel == "api/logout":
		requireAuth(logoutHandler)(w, r)
	case rel == "api/dashboard":
		requireAuth(dashboardHandler)(w, r)
	case rel == "api/node":
		requireAuth(nodeHandler)(w, r)
	case rel == "api/service":
		requireAuth(serviceHandler)(w, r)
	case rel == "api/services":
		requireAuth(servicesHandler)(w, r)
	case rel == "api/services/update":
		requireAuth(serviceUpdateHandler)(w, r)
	case rel == "api/services/delete":
		requireAuth(serviceDeleteHandler)(w, r)
	case rel == "api/services/regen":
		requireAuth(serviceRegenHandler)(w, r)
	case rel == "api/services/reorder":
		requireAuth(serviceReorderHandler)(w, r)
	case rel == "api/services/failover-switch":
		requireAuth(serviceFailoverSwitchHandler)(w, r)
	case rel == "api/port":
		requireAuth(portHandler)(w, r)
	case rel == "api/regen":
		requireAuth(regenHandler)(w, r)
	case rel == "api/key":
		requireAuth(keyHandler)(w, r)
	case rel == "api/cert":
		requireAuth(certHandler)(w, r)
	case rel == "api/cert/renew":
		requireAuth(certRenewHandler)(w, r)
	case rel == "api/cert/config":
		requireAuth(certConfigHandler)(w, r)
	case rel == "api/cert/reload":
		requireAuth(certReloadHandler)(w, r)
	case rel == "api/cert/issue":
		requireAuth(certIssueHandler)(w, r)
	case rel == "api/settings":
		requireAuth(settingsHandler)(w, r)
	case rel == "api/detect-public-ip":
		requireAuth(detectPublicIPHandler)(w, r)
	case rel == "api/landing":
		requireAuth(landingHandler)(w, r)
	case rel == "api/group2":
		requireAuth(group2Handler)(w, r)
	case rel == "api/landings":
		requireAuth(landingsHandler)(w, r)
	case rel == "api/landings/update":
		requireAuth(landingUpdateHandler)(w, r)
	case rel == "api/landings/delete":
		requireAuth(landingDeleteHandler)(w, r)
	case rel == "api/landings/regen":
		requireAuth(landingRegenHandler)(w, r)
	case rel == "api/landings/reorder":
		requireAuth(landingReorderHandler)(w, r)
	case rel == "api/landings/failover-switch":
		requireAuth(landingFailoverSwitchHandler)(w, r)
	case rel == "api/landings/probe":
		requireAuth(landingProbeHandler)(w, r)
	case rel == "api/notify":
		requireAuth(notifyHandler)(w, r)
	case rel == "api/notify/test":
		requireAuth(notifyTestHandler)(w, r)
	case rel == "api/config/overview":
		requireAuth(configOverviewHandler)(w, r)
	case rel == "api/config/export":
		requireAuth(configExportHandler)(w, r)
	case rel == "api/config/import":
		requireAuth(configImportHandler)(w, r)
	case rel == "api/svc-install":
		requireAuth(svcInstallHandler)(w, r)
	case rel == "api/health":
		requireAuth(healthHandler)(w, r)
	case rel == "api/repair":
		requireAuth(repairHandler)(w, r)
	case rel == "api/logs":
		requireAuth(logsHandler)(w, r)
	case rel == "api/firewall":
		requireAuth(firewallHandler)(w, r)
	case rel == "api/firewall/sync":
		requireAuth(firewallSyncHandler)(w, r)
	case rel == "api/firewall/rule":
		requireAuth(firewallRuleHandler)(w, r)
	case rel == "api/firewall/settings":
		requireAuth(firewallSettingsHandler)(w, r)
	default:
		http.NotFound(w, r)
	}
}

// ===================== 认证 =====================

func deployModeString() string {
	if isDockerMode() {
		return "docker"
	}
	return "metal"
}

func authCheckHandler(w http.ResponseWriter, r *http.Request) {
	c := configGet()
	if cookie, err := r.Cookie("bv_sess"); err == nil && sessionValid(cookie.Value) {
		// 仅在已鉴权响应附带 deploy_mode，遵循未鉴权页不暴露部署形态的安全约定；
		// 同时避免节点/服务页为读取 deploy_mode 触发完整的 /api/system/info 磁盘与 systemd 查询。
		jwrite(w, 200, map[string]any{"authed": true, "user": c.AdminUser, "version": version, "deploy_mode": deployModeString()})
		return
	}
	jwrite(w, 200, map[string]any{"authed": false, "version": version})
}

func loginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	// 先在占用全局 bcrypt 并发槽位前解码请求体，防止慢连接耗尽 4 个登录槽位造成 429 拒绝服务。
	var b struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误")
		return
	}
	ip := clientIP(r)
	fails, until := lockStatus(ip)
	if time.Now().Unix() < until {
		jerr(w, 429, fmt.Sprintf("该 IP 已被锁定，约 %d 分钟后解除", (until-time.Now().Unix())/60+1))
		return
	}
	select {
	case loginSlots <- struct{}{}:
		defer func() { <-loginSlots }()
	default:
		jerr(w, 429, "登录请求过多，请稍后重试")
		return
	}
	epochBefore := credEpoch.Load()
	c := configGet()
	userOK := subtle.ConstantTimeCompare([]byte(b.User), []byte(c.AdminUser)) == 1
	hasValidHash := c.AdminPassHash != "" && !strings.HasPrefix(c.AdminPassHash, "PLACEHOLDER")
	hashToCheck := c.AdminPassHash
	if !userOK || !hasValidHash {
		hashToCheck = dummyBcryptHash
	}
	passOK := bcryptOK(hashToCheck, b.Pass)
	match := userOK && hasValidHash && passOK
	if match {
		// 若校验期间管理员账号或密码发生变更，拒绝用旧凭据签发新会话。
		if credEpoch.Load() != epochBefore {
			jerr(w, 409, "管理员凭据刚刚已更新，请使用新凭据重新登录")
			return
		}
		lockReset(ip)
		tok, err := sessionCreate(ip, c.SessionHours)
		if err != nil {
			jerr(w, 500, "会话创建失败")
			return
		}
		setSessionCookie(w, tok, c.SessionHours, c.URLPath)
		jwrite(w, 200, map[string]any{"ok": true})
		return
	}
	locked, lockErr := lockRecordFail(ip, c.LoginLockThreshold, c.LoginLockMinutes)
	if lockErr != nil {
		jerr(w, 500, "写入登录锁定失败")
		return
	}
	if locked {
		notifyMgr.EmitLoginLock(ip, c.LoginLockThreshold, c.LoginLockMinutes)
		jerr(w, 429, fmt.Sprintf("连续错误达 %d 次，该 IP 已锁定 %d 分钟", c.LoginLockThreshold, c.LoginLockMinutes))
		return
	}
	fails, _ = lockStatus(ip)
	remain := c.LoginLockThreshold - fails
	if remain < 0 {
		remain = 0
	}
	jerr(w, 401, fmt.Sprintf("用户名或密码错误，剩余尝试 %d 次", remain))
}

func logoutHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	if cookie, err := r.Cookie("bv_sess"); err == nil {
		sessionDelete(cookie.Value)
	}
	clearSessionCookie(w, configGet().URLPath)
	jwrite(w, 200, map[string]bool{"ok": true})
}

// ===================== 仪表盘 =====================

func coreUnitsActive() (sbActive, caddyActive, panelActive bool) {
	out, _ := command("systemctl", "is-active", "sing-box", "caddy", "ansgo-panel").Output()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) >= 3 {
		return strings.TrimSpace(lines[0]) == "active",
			strings.TrimSpace(lines[1]) == "active",
			strings.TrimSpace(lines[2]) == "active"
	}
	return svcActive("sing-box") == "active",
		svcActive("caddy") == "active",
		svcActive("ansgo-panel") == "active"
}

func dashboardHandler(w http.ResponseWriter, r *http.Request) {
	c := configGet()
	sbActive, caddyActive, panelActive := coreUnitsActive()
	ssEnabled := c.SvcSSEnabled == "true"
	anytlsEnabled := c.SvcAnyTLSEnabled == "true"
	socksEnabled := c.SvcSocksEnabled == "true"
	naiveEnabled := c.SvcNaiveEnabled == "true"
	caddyNeeded := needCaddy(c)
	sbNeeded := needSingBox(c)
	svcStatus := func(enabled, carrierActive bool) string {
		if enabled && carrierActive {
			return "active"
		}
		return "inactive"
	}
	svcs := effectiveServices(c)
	items := make([]map[string]any, 0, len(svcs))
	for _, s := range svcs {
		unit := serviceUnit(s.Type)
		carrier := sbActive
		if unit == "caddy" {
			carrier = caddyActive
		}
		fids := normalizeFailoverIDs(s.FailoverIDs)
		if fids == nil {
			fids = []string{}
		}
		itemMap := map[string]any{
			"id":           s.ID,
			"type":         s.Type,
			"name":         s.Name,
			"enabled":      s.Enabled,
			"active":       svcStatus(s.Enabled, carrier),
			"port":         s.Port,
			"unit":         unit,
			"is_default":   isDefaultServiceID(s.ID),
			"landing_id":   s.LandingID,
			"failover_ids": fids,
		}
		if chain := resolveServiceFailoverChain(c, s); len(chain) >= 2 {
			itemMap["failover_chain"] = chain
			itemMap["failover_state"] = failoverMgr.SnapshotForService(c, s)
		}
		items = append(items, itemMap)
	}
	_, ipHint := resolveServerIP(c)
	resp := map[string]any{
		"services": map[string]string{
			"naive":    svcStatus(naiveEnabled, caddyActive),
			"ss":       svcStatus(ssEnabled, sbActive),
			"anytls":   svcStatus(anytlsEnabled, sbActive),
			"socks":    svcStatus(socksEnabled, sbActive),
			"panel":    map[bool]string{true: "active", false: "inactive"}[panelActive],
			"caddy":    svcStatus(caddyNeeded, caddyActive),
			"sing-box": svcStatus(sbNeeded, sbActive),
		},
		"service_items":      items,
		"services_schema":    c.ServicesSchema,
		"firewall_auto_sync": firewallAutoSyncEnabled(c),
		"svc_enabled":        map[string]bool{"ss": ssEnabled, "anytls": anytlsEnabled, "socks": socksEnabled, "naive": naiveEnabled},
		"ports":            map[string]int{"naive": c.NaivePort, "anytls": c.AnyTLSPort, "socks": c.SocksPort, "ss": c.SSPort, "panel": c.PanelPort},
		"domain":           c.Domain,
		"url":              fmt.Sprintf("https://%s:%d%s", c.Domain, c.PanelPort, c.URLPath),
		"deploy_mode":      deployModeString(),
		"server_ip_hint":   ipHint,
		"mem":              memInfo(),
		"load":             loadAvg(),
		"uptime":           uptimeHours(),
		"tcp":              tcpEstabCount(),
		"cert":             certInfoFull(c),
		"landings_enabled": len(enabledLandings(c)),
	}
	jwrite(w, 200, resp)
}

// ===================== 节点信息 =====================

// 服务器出口 IP 解析（v1.5.18 修正 VPC 问题）。
// 优先级：① 用户在面板设置填写的 server_ip（最高，VPC 下唯一可靠来源）
//
//	② UDP "连接" 8.8.8.8:80 探测本机出口 IP（仅当为公网时才采用）
//	③ 空（前端回退域名）
//
// VPC/NAT 网络下，UDP 探测只能拿到内网网卡 IP（10./172.16-31./192.168./100.64.），
// 公网 IP 在 NAT 网关上做 SNAT，本机无从得知。故对内网 IP 直接丢弃并回退域名，
// 同时通过 server_ip_hint 字段告知前端「需用户手动填写公网 IP」。
// 不调任何第三方公网 API（避免默认外发 + 符合 §13 隐私偏好）。
var (
	probeIPCache string // UDP 探测到的本机出口 IP（可能为空或内网）
	probeIPOnce  sync.Once
)

func probeLocalIP() string {
	probeIPOnce.Do(func() {
		conn, err := net.Dial("udp", "8.8.8.8:80")
		if err != nil {
			return
		}
		defer conn.Close()
		if a, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			probeIPCache = a.IP.String()
		}
	})
	return probeIPCache
}

// isPrivateIP 判定一个 IP 字符串是否为内网/保留/不可用作连接目标的地址。
// 覆盖：RFC1918 / CGNAT / ULA(fc00::/7) / 回环 / 链路本地 / 未指定(0.0.0.0、::) /
// 组播 / IPv4 保留段 240.0.0.0/4（含广播 255.255.255.255）。
// 非法 IP 字符串视为不可用（返回 true）。注：TEST-NET 文档段（192.0.2/198.51.100/
// 203.0.113）不在此列——真实 echo 不可能返回它们，测试用其作受控 mock 公网 IP。
func isPrivateIP(s string) bool {
	ip := net.ParseIP(s)
	if ip == nil {
		return true // 非法 IP 视为不可用
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10 (CGNAT，IsPrivate 不覆盖)
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		// 240.0.0.0/4 保留段（含 255.255.255.255 广播）
		if ip4[0] >= 240 {
			return true
		}
	}
	return false
}

// resolveServerIP 按「手动填写 > 公网探测」优先级返回展示用 IP + hint。
func resolveServerIP(c Config) (ip string, hint string) {
	// ① 用户手动填写的公网 IP（最高优先级）
	if manual := strings.TrimSpace(c.ServerIP); manual != "" {
		return manual, ""
	}
	// ② UDP 探测本机出口
	probe := probeLocalIP()
	if probe != "" && !isPrivateIP(probe) {
		return probe, ""
	}
	// ③ 探测失败或为内网 → 返回空，提示前端引导用户手动填写
	if probe != "" && isPrivateIP(probe) {
		return "", "检测到内网 IP（" + probe + "），VPC/NAT 网络下无法自动获取公网 IP，请在「面板设置」填写公网 IP"
	}
	return "", "无法探测服务器 IP，请在「面板设置」填写公网 IP（留空则连接地址显示域名）"
}

// nodeConnectHost 返回节点 URI 的连接主机：优先 resolveServerIP 解析出的连接 IP
// （手动 server_ip > UDP 探测出口；与节点页「连接地址」展示同源），
// 解析不出则回退域名。返回未加括号的原始文本（IPv6 由 bracketIPv6Host 处理）。
func nodeConnectHost(c Config) string {
	if ip, _ := resolveServerIP(c); ip != "" {
		return ip
	}
	return c.Domain
}

// bracketIPv6Host 给 URI authority 中的主机按需加 []（仅 IPv6 需要，IPv4/域名原样）。
// RFC 3986：authority 里 IPv6 文本必须写成 [hextext]，否则客户端会把冒号误解析。
func bracketIPv6Host(host string) string {
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		return "[" + host + "]"
	}
	return host
}

func nodeHandler(w http.ResponseWriter, r *http.Request) {
	c, secMap := configAndSecretsSnapshot()
	sec := secretsFromMap(secMap)
	uris := buildURIsFromMap(c, sec, secMap)
	ip, hint := resolveServerIP(c)
	// host 字段与 URI 连接主机对齐（优先连接 IP，回退域名）；naive 保留域名；
	// sni 字段始终为域名（与 URI 的 sni= 参数一致）。
	connHost := nodeConnectHost(c)
	bracketHost := bracketIPv6Host(connHost)
	svcs := effectiveServices(c)
	svcList := make([]map[string]any, 0, len(svcs))
	for _, s := range svcs {
		creds := readServiceCredsFromMap(s, secMap)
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
		entry := map[string]any{
			"id":                  s.ID,
			"type":                s.Type,
			"name":                s.Name,
			"enabled":             s.Enabled,
			"port":                s.Port,
			"host":                host,
			"uri":                 buildServiceURI(c, s, creds, bracketHost),
			"is_default":          isDefaultServiceID(s.ID),
			"landing_id":          s.LandingID,
			"landing_name":        landingName,
			"landing_remote_type": landingRemoteType,
			"landing_remote_addr": landingRemoteAddr,
			"failover_ids":        fids,
			"remote_via":          remoteVia,
		}
		if chain := resolveServiceFailoverChain(c, s); len(chain) >= 2 {
			entry["failover_chain"] = chain
			entry["failover_state"] = failoverMgr.SnapshotForService(c, s)
		}
		switch s.Type {
		case "ss":
			entry["method"] = creds.Method
			entry["key"] = creds.Key
			entry["password"] = creds.Key
		case "anytls":
			entry["pass"] = creds.Pass
			entry["password"] = creds.Pass
			entry["sni"] = c.Domain
		case "socks":
			entry["user"] = creds.User
			entry["pass"] = creds.Pass
			entry["password"] = creds.Pass
		case "naive":
			entry["user"] = creds.User
			entry["pass"] = creds.Pass
			entry["password"] = creds.Pass
			entry["sni"] = c.Domain
			entry["disguise"] = s.Disguise
		}
		svcList = append(svcList, entry)
	}
	// v1.5.26: 落地服务列表（替代旧 anytls2 单条）
	landings := []map[string]any{}
	for _, L := range c.Landings {
		normalizeLanding(&L)
		pass := secMap["LANDING_"+L.ID+"_PASS"]
		via := "direct"
		if L.RemoteEnabled && L.RemoteHost != "" && L.RemotePort != 0 {
			if L.RemoteType == "socks" {
				via = "socks5-landing"
			} else {
				via = "ss-landing"
			}
		}
		fids := effectiveFailoverIDs(L)
		if fids == nil {
			fids = []string{}
		}
		firstFailover := ""
		if len(fids) > 0 {
			firstFailover = fids[0]
		}
		entry := map[string]any{
			"id":           L.ID,
			"name":         L.Name,
			"uri":          uris["landing-"+L.ID],
			"port":         L.Port,
			"password":     pass,
			"sni":          c.Domain,
			"enabled":      L.Enabled,
			"host":         connHost,
			"via":          via,
			"remote_type":  L.RemoteType,
			"failover_ids": fids,
			"failover_id":  firstFailover,
		}
		if st := failoverMgr.Snapshot(c, L); st != nil {
			entry["failover_state"] = st
			if st.FailedOver && st.ActiveName != "" {
				entry["via"] = via + "（已转移 → " + st.ActiveName + "）"
			}
		}
		landings = append(landings, entry)
	}
	resp := map[string]any{
		"domain":         c.Domain,
		"server_ip":      ip,
		"server_ip_hint": hint,
		"ss":             map[string]any{"uri": uris["ss"], "method": c.SSMethod, "port": c.SSPort, "password": sec.SSKey, "enabled": c.SvcSSEnabled == "true", "host": connHost},
		"anytls":         map[string]any{"uri": uris["anytls"], "port": c.AnyTLSPort, "password": sec.AnyTLSPass, "sni": c.Domain, "enabled": c.SvcAnyTLSEnabled == "true", "host": connHost},
		"socks":          map[string]any{"uri": uris["socks"], "port": c.SocksPort, "user": sec.SocksUser, "pass": sec.SocksPass, "password": sec.SocksPass, "enabled": c.SvcSocksEnabled == "true", "host": connHost},
		"naive":          map[string]any{"uri": uris["naive"], "port": c.NaivePort, "user": sec.NaiveUser, "pass": sec.NaivePass, "password": sec.NaivePass, "sni": c.Domain, "enabled": c.SvcNaiveEnabled == "true", "host": c.Domain},
		"services":        svcList,
		"services_schema": c.ServicesSchema,
		"landings":        landings,
	}
	jwrite(w, 200, resp)
}

// ===================== 服务控制 =====================

func needCaddy(c Config) bool {
	if c.CaddyEnable == "true" {
		return true
	}
	for _, s := range effectiveServices(c) {
		if s.Enabled && s.Type == "naive" {
			return true
		}
	}
	return false
}

func applyCaddyState(need bool) (string, error) {
	out, gerr := command(binGenConf, "caddy").CombinedOutput()
	if gerr != nil {
		return "", fmt.Errorf("生成配置失败（正式配置未替换，服务未重启）: %w: %s", gerr, strings.TrimSpace(string(out)))
	}
	if need {
		if enOut, err := command("systemctl", "enable", "caddy").CombinedOutput(); err != nil {
			return "", commandError("systemctl enable caddy", enOut, err)
		}
		return restartVerify("caddy")
	}
	if stopOut, err := command("systemctl", "stop", "caddy").CombinedOutput(); err != nil {
		return "", commandError("systemctl stop caddy", stopOut, err)
	}
	if disOut, err := command("systemctl", "disable", "caddy").CombinedOutput(); err != nil {
		return "", commandError("systemctl disable caddy", disOut, err)
	}
	return "inactive", nil
}

func serviceHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct{ Target, Action string }
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	if b.Action != "start" && b.Action != "stop" && b.Action != "restart" {
		jerr(w, 400, "action 必须为 start/stop/restart")
		return
	}
	if strings.HasPrefix(b.Target, "svc-") {
		sid := strings.TrimPrefix(b.Target, "svc-")
		c := cloneConfig(configGet())
		migrateServices(&c)
		idx := -1
		for i := range c.Services {
			if c.Services[i].ID == sid {
				idx = i
				break
			}
		}
		if idx < 0 {
			jerr(w, 404, "未找到代理服务: "+sid)
			return
		}
		svc := c.Services[idx]
		if b.Action == "restart" {
			unit := serviceUnit(svc.Type)
			if err := systemctl("restart", unit); err != nil {
				jwrite(w, 500, map[string]any{"ok": false, "errors": []string{unit + ": " + err.Error()}})
				return
			}
			jwrite(w, 200, map[string]any{"ok": true, "target": b.Target, "action": b.Action})
			return
		}
		original := cloneConfig(c)
		c.Services[idx].Enabled = b.Action == "start"
		syncLegacyServiceFields(&c)
		if b.Action == "start" {
			if msg := portConflicts(c); msg != "" {
				jerr(w, 400, "端口冲突: "+msg)
				return
			}
			if err := ensureServiceCredsPresent(c.Services[idx]); err != nil {
				jerr(w, 500, "初始化服务凭证失败: "+err.Error())
				return
			}
		}
		if err := configSet(c); err != nil {
			jerr(w, 500, "保存配置失败: "+err.Error())
			return
		}
		applyErr := applyServiceProcess(svc.Type, c)
		if applyErr != nil {
			restoreErr := configSet(original)
			var svcRestoreErr error
			if restoreErr == nil {
				svcRestoreErr = applyServiceProcess(svc.Type, original)
			}
			if rerr := errors.Join(restoreErr, svcRestoreErr); rerr != nil {
				jerr(w, 500, fmt.Sprintf("%v；旧配置恢复未完全成功: %v", applyErr, rerr))
				return
			}
			jerr(w, 500, fmt.Sprintf("%v；已回滚服务开关与旧配置", applyErr))
			return
		}
		fwSync := syncFirewallForConfigChange(original, c)
		resp := map[string]any{"ok": true, "target": b.Target, "action": b.Action}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
		return
	}
	if (b.Target == "ss" || b.Target == "anytls" || b.Target == "socks" || b.Target == "naive") && (b.Action == "stop" || b.Action == "start") {
		c := cloneConfig(configGet())
		original := cloneConfig(c)
		en := boolStr(b.Action == "start")
		switch b.Target {
		case "ss":
			c.SvcSSEnabled = en
		case "anytls":
			c.SvcAnyTLSEnabled = en
		case "socks":
			c.SvcSocksEnabled = en
		case "naive":
			c.SvcNaiveEnabled = en
		}
		syncLegacyChangeToServices(&c, b.Target)
		if b.Action == "start" {
			if msg := portConflicts(c); msg != "" {
				jerr(w, 400, "端口冲突: "+msg)
				return
			}
			if svc, ok := findServiceByID(c, b.Target); ok {
				if err := ensureServiceCredsPresent(svc); err != nil {
					jerr(w, 500, "初始化服务凭证失败: "+err.Error())
					return
				}
			}
		}
		if err := configSet(c); err != nil {
			jerr(w, 500, "保存配置失败: "+err.Error())
			return
		}
		var applyErr error
		if b.Target == "naive" {
			_, applyErr = applyCaddyState(needCaddy(c))
		} else {
			_, applyErr = applySingBoxState(needSingBox(c))
		}
		if applyErr != nil {
			restoreErr := configSet(original)
			var svcRestoreErr error
			if restoreErr == nil {
				if b.Target == "naive" {
					_, svcRestoreErr = applyCaddyState(needCaddy(original))
				} else {
					_, svcRestoreErr = applySingBoxState(needSingBox(original))
				}
			}
			if rerr := errors.Join(restoreErr, svcRestoreErr); rerr != nil {
				jerr(w, 500, fmt.Sprintf("%v；旧配置恢复未完全成功: %v", applyErr, rerr))
				return
			}
			jerr(w, 500, fmt.Sprintf("%v；已回滚服务开关与旧配置", applyErr))
			return
		}
		fwSync := syncFirewallForConfigChange(original, c)
		resp := map[string]any{"ok": true, "target": b.Target, "action": b.Action}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
		return
	}
	var svcs []string
	switch b.Target {
	case "ss", "anytls", "socks":
		svcs = []string{"sing-box"}
	case "naive":
		svcs = []string{"caddy"}
	case "panel":
		svcs = []string{"ansgo-panel"}
	case "all":
		svcs = []string{"caddy", "sing-box", "ansgo-panel"}
	default:
		jerr(w, 400, "target 非法")
		return
	}
	var errs []string
	for _, svc := range svcs {
		if err := systemctl(b.Action, svc); err != nil {
			errs = append(errs, svc+": "+err.Error())
		}
	}
	if len(errs) > 0 {
		jwrite(w, 500, map[string]any{"ok": false, "errors": errs})
		return
	}
	jwrite(w, 200, map[string]bool{"ok": true})
}

// ===================== 端口管理 =====================

func portHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct {
		Target string `json:"target"`
		Port   int    `json:"port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	if !validPort(b.Port) {
		jerr(w, 400, "端口非法（1-65535）")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	oldCfg := cloneConfig(configGet())
	c := cloneConfig(oldCfg)
	switch b.Target {
	case "panel":
		if b.Port != c.PanelPort {
			if err := portProbeFn(b.Port); err != nil {
				jerr(w, 400, err.Error())
				return
			}
		}
		c.PanelPort = b.Port
		if msg := portConflicts(c); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		if err := configSet(c); err != nil {
			jerr(w, 500, "保存配置失败: "+err.Error())
			return
		}
		sessionDeleteAll()
		clearSessionCookie(w, c.URLPath)
		fwSync := syncFirewallForConfigChange(oldCfg, c)
		newURL := fmt.Sprintf("https://%s:%d%s", c.Domain, b.Port, c.URLPath)
		scheduleSelfRestart(3)
		resp := map[string]any{"ok": true, "restart_in": 3, "new_url": newURL, "msg": fmt.Sprintf("面板将在 3 秒后重启到新端口 %d，请用新地址重新访问（会话已重置，需重新登录）。", b.Port)}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
	case "ss", "anytls", "socks":
		var oldPort int
		if b.Target == "ss" {
			oldPort = c.SSPort
			c.SSPort = b.Port
		} else if b.Target == "anytls" {
			oldPort = c.AnyTLSPort
			c.AnyTLSPort = b.Port
		} else {
			oldPort = c.SocksPort
			c.SocksPort = b.Port
		}
		syncLegacyChangeToServices(&c, b.Target)
		migrateFirewallPolicyPort(&c, oldPort, b.Port)
		if msg := portConflicts(c); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		if err := applyProto(c, "sing-box"); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		fwSync := syncFirewallForConfigChange(oldCfg, c)
		resp := map[string]any{"ok": true}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
	case "naive":
		oldPort := c.NaivePort
		c.NaivePort = b.Port
		syncLegacyChangeToServices(&c, "naive")
		migrateFirewallPolicyPort(&c, oldPort, b.Port)
		if msg := portConflicts(c); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		if err := applyProto(c, "caddy"); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		fwSync := syncFirewallForConfigChange(oldCfg, c)
		resp := map[string]any{"ok": true}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
	default:
		jerr(w, 400, "target 非法")
	}
}

// applyProto: 快照旧配置 → 写配置 → genconf + restart + 验证 active；任一步失败完整回滚。
func applyProto(c Config, confTarget string) error {
	old := configGet()
	if err := configSet(c); err != nil {
		return err
	}
	if _, err := genconfRestartVerify(confTarget); err != nil {
		restoreErr := configSet(old)
		if restoreErr == nil {
			_, restoreErr = genconfRestartVerify(confTarget)
		}
		if restoreErr != nil {
			return fmt.Errorf("%w；旧配置恢复未完全成功: %v", err, restoreErr)
		}
		return fmt.Errorf("%w；已恢复旧端口配置", err)
	}
	return nil
}

// genconfRestartVerify 同步执行：genconf → systemctl restart → 验证服务 active。
// v1.5.24：替代旧的「异步 go func + 忽略错误」模式。任一步失败立即返回错误，
// 调用方据此回滚 secrets.env / 报错给用户，避免「secrets 已改但 Caddyfile 未跟上 /
// caddy 重启失败」导致的不一致（NaiveProxy probe_resistance 会让这种不一致表现为
// 「反代正常但代理不能用」——极具迷惑性）。
// confTarget: "caddy" | "sing-box"。返回 (active状态, 错误)。
func genconfRestartVerify(confTarget string) (active string, err error) {
	out, gerr := command(binGenConf, confTarget).CombinedOutput()
	if gerr != nil {
		return "", fmt.Errorf("生成配置失败（正式配置未替换，服务未重启）: %w: %s", gerr, strings.TrimSpace(string(out)))
	}
	return restartVerify(confTarget)
}

var restartSettleWait = 200 * time.Millisecond

func restartVerify(svc string) (string, error) {
	if rerr := systemctl("restart", svc); rerr != nil {
		return "", fmt.Errorf("重启 %s 失败: %w", svc, rerr)
	}
	// 验证：等待最多 4 秒确认服务进入 active，并做短暂二次复核以拦截
	// Type=simple 进程启动瞬间 active 随即因外部端口冲突退出的假阳性。
	for i := 0; i < 8; i++ {
		st := svcActive(svc)
		if st == "active" {
			if restartSettleWait > 0 {
				time.Sleep(restartSettleWait)
			}
			if svcActive(svc) == "active" {
				return "active", nil
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	final := svcActive(svc)
	return final, fmt.Errorf("%s 重启后未稳定保持 active（当前 %s），可能配置错误或端口冲突；查看 %s", svc, final, adminCmdHint("logs "+svc))
}

// ===================== 密钥管理（委托 ansgo-admin）=====================

func regenHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct {
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	if b.Target != "ss" && b.Target != "anytls" && b.Target != "socks" && b.Target != "naive" && b.Target != "g2" {
		jerr(w, 400, "target 必须为 ss/anytls/socks/naive/g2")
		return
	}
	adminArgs := []string{"regen", b.Target}
	if b.Target == "g2" {
		adminArgs = []string{"regen2"}
	}
	out, err := command(binAdmin, adminArgs...).CombinedOutput()
	if err != nil {
		jerr(w, 500, "regen 失败: "+string(out))
		return
	}
	c := configGet()
	sec := readSecrets()
	uris := buildURIs(c, sec)
	jwrite(w, 200, map[string]any{"ok": true, "log": string(out), "uris": uris})
}

// ===================== 手动设置密钥（直接写 secrets.env）=====================

// setSecret 原子写入单个 secrets.env 字段：存在则替换，不存在则追加。
// 不走 ansgo-admin 的 sed 路径（避免 `|` 等特殊字符破坏 sed 分隔符），直接全文重写。
// 与 readSecrets 共用 cfgMu 锁以保证读写互斥。
func setSecret(key, value string) error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	return setSecretLocked(key, value)
}

// formatSecretValue 对首尾本身是成对相同引号的值用另一种引号包裹写入，
// 保证与 secretValue 和 ansgo-genconf（仅剥离外层一对相同引号）精确无损往返。
func formatSecretValue(value string) string {
	if len(value) >= 2 && value[0] == value[len(value)-1] {
		if value[0] == '"' {
			return "'" + value + "'"
		}
		if value[0] == '\'' {
			return `"` + value + `"`
		}
	}
	return value
}

func setSecretLocked(key, value string) error {
	if strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("凭证不能包含换行或 NUL")
	}
	encoded := formatSecretValue(value)
	data, err := os.ReadFile(secretsPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		data = []byte{}
	}
	var lines []string
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			lines = append(lines, line)
			continue
		}
		kv := strings.SplitN(trimmed, "=", 2)
		if len(kv) == 2 && strings.TrimSpace(kv[0]) == key {
			lines = append(lines, key+"="+encoded)
			found = true
		} else {
			lines = append(lines, line)
		}
	}
	if !found {
		lines = append(lines, key+"="+encoded)
	}
	out := strings.Join(lines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return atomicWrite(secretsPath, []byte(out))
}

// setLandingPassword 保存单个落地服务的 AnyTLS 密码。
// v1.5.28：落地服务页一直展示「AnyTLS 密码」输入框，但旧版 saveLanding
// 没有把该字段提交给后端，后端 update 也没有写 LANDING_<id>_PASS。
// 用户改密码后客户端拿到的是未生效密码，表现为新增/修改后的落地 AnyTLS 不可用。
func setLandingPassword(id, pass string) error {
	id = strings.TrimSpace(id)
	pass = strings.TrimSpace(pass)
	if id == "" {
		return fmt.Errorf("落地服务 id 不能为空")
	}
	if pass == "" {
		return fmt.Errorf("落地 AnyTLS 密码不能为空")
	}
	return setSecret("LANDING_"+id+"_PASS", pass)
}

func cloneConfig(c Config) Config {
	out := c
	if c.Services != nil {
		out.Services = make([]ProxyService, len(c.Services))
		for i, s := range c.Services {
			if s.FailoverIDs != nil {
				s.FailoverIDs = append([]string{}, s.FailoverIDs...)
			}
			out.Services[i] = s
		}
	}
	if c.Landings != nil {
		out.Landings = make([]LandingService, len(c.Landings))
		for i, l := range c.Landings {
			if l.FailoverIDs != nil {
				l.FailoverIDs = append([]string{}, l.FailoverIDs...)
			}
			if l.FailoverRemotes != nil {
				l.FailoverRemotes = append([]FailoverRemote{}, l.FailoverRemotes...)
			}
			out.Landings[i] = l
		}
	}
	if c.FirewallPolicies != nil {
		out.FirewallPolicies = make([]FirewallPolicy, len(c.FirewallPolicies))
		for i, p := range c.FirewallPolicies {
			if p.Sources != nil {
				p.Sources = append([]string{}, p.Sources...)
			}
			out.FirewallPolicies[i] = p
		}
	}
	return out
}

func hasControlOrSpace(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// keyHandler 手动设置各协议密钥（与 regen 的随机生成互补）。
// POST {target, method?, key?, pass?, user?}
//   - ss      : 写 SS_METHOD + SS_KEY（校验 SS2022 密钥长度）
//   - anytls  : 写 ANYTLS_PASS
//   - naive   : 写 NAIVE_USER + NAIVE_PASS
//   - socks   : 写 SOCKS_USER + SOCKS_PASS
//
// 落地服务密钥（原 anytls2）已移到 api/landings/regen（v1.5.26）。
func keyHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct{ Target, Method, Key, Pass, User string }
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	var (
		confTarget string
		nextCfg    = configGet()
		oldCfg     = cloneConfig(nextCfg)
		cfgChanged bool
		secretOps  []struct{ k, v string }
	)
	switch b.Target {
	case "ss":
		method := strings.TrimSpace(b.Method)
		if method == "" {
			method = "2022-blake3-aes-128-gcm"
		}
		normKey, msg := normalizeSS2022Key(method, b.Key)
		if msg != "" {
			jerr(w, 400, msg)
			return
		}
		secretOps = append(secretOps,
			struct{ k, v string }{"SS_METHOD", method},
			struct{ k, v string }{"SS_KEY", normKey},
		)
		if nextCfg.SSMethod != method {
			nextCfg.SSMethod = method
			syncLegacyChangeToServices(&nextCfg, "ss")
			cfgChanged = true
		}
		confTarget = "sing-box"
	case "anytls":
		if strings.TrimSpace(b.Pass) == "" || strings.ContainsAny(b.Pass, "\r\n\x00") {
			jerr(w, 400, "AnyTLS 密码不能为空或包含换行")
			return
		}
		secretOps = append(secretOps, struct{ k, v string }{"ANYTLS_PASS", b.Pass})
		confTarget = "sing-box"
	case "socks":
		u := strings.TrimSpace(b.User)
		pw := strings.TrimSpace(b.Pass)
		if u == "" || pw == "" {
			jerr(w, 400, "SOCKS5 用户名和密码均不能为空")
			return
		}
		if strings.ContainsAny(u, ": \t\r\n") || strings.ContainsAny(pw, ": \t\r\n") {
			jerr(w, 400, "SOCKS5 用户名/密码不能包含冒号或空白字符")
			return
		}
		secretOps = append(secretOps,
			struct{ k, v string }{"SOCKS_USER", u},
			struct{ k, v string }{"SOCKS_PASS", pw},
		)
		confTarget = "sing-box"
	case "naive":
		u := strings.TrimSpace(b.User)
		pw := strings.TrimSpace(b.Pass)
		if u == "" || pw == "" {
			jerr(w, 400, "NaiveProxy 用户名和密码均不能为空")
			return
		}
		// NaiveProxy 凭证写入 Caddyfile basic_auth 指令：拒绝所有会破坏或注入
		// Caddyfile 语法的空白、控制字符及特殊符号。
		const forbiddenNaiveChars = "{}:\"'#\\$"
		if hasControlOrSpace(u) || hasControlOrSpace(pw) ||
			strings.ContainsAny(u, forbiddenNaiveChars) || strings.ContainsAny(pw, forbiddenNaiveChars) {
			jerr(w, 400, "NaiveProxy 用户名/密码不能包含空白、控制字符或 {}:\"'#\\$ 等特殊字符（会破坏 Caddyfile 语法）")
			return
		}
		secretOps = append(secretOps,
			struct{ k, v string }{"NAIVE_USER", u},
			struct{ k, v string }{"NAIVE_PASS", pw},
		)
		confTarget = "caddy"
	default:
		jerr(w, 400, "target 必须为 ss/anytls/socks/naive（落地服务密钥请用 api/landings/regen）")
		return
	}

	secSnap, err := snapshot(secretsPath)
	if err != nil {
		jerr(w, 500, "读取旧凭证快照失败: "+err.Error())
		return
	}
	rollback := func(reapply bool) error {
		var rerr error
		rerr = errors.Join(rerr, secSnap.restore())
		if cfgChanged {
			rerr = errors.Join(rerr, configSet(oldCfg))
		}
		if reapply && rerr == nil {
			_, applyErr := genconfRestartVerify(confTarget)
			rerr = errors.Join(rerr, applyErr)
		}
		return rerr
	}

	for _, op := range secretOps {
		if err := setSecret(op.k, op.v); err != nil {
			rerr := rollback(false)
			msg := fmt.Sprintf("写入 %s 失败: %v", op.k, err)
			if rerr != nil {
				msg += fmt.Sprintf("；回滚失败: %v", rerr)
			}
			jerr(w, 500, msg)
			return
		}
	}
	if cfgChanged {
		if err := configSet(nextCfg); err != nil {
			rerr := rollback(false)
			msg := fmt.Sprintf("保存配置失败: %v", err)
			if rerr != nil {
				msg += fmt.Sprintf("；回滚失败: %v", rerr)
			}
			jerr(w, 500, msg)
			return
		}
	}

	// 同步 genconf + restart + 验证 active；失败必须回滚 secrets.env 与 panel.json。
	if active, err := genconfRestartVerify(confTarget); err != nil {
		log.Printf("keyHandler: 应用 %s 配置失败: %v（active=%s）", confTarget, err, active)
		rerr := rollback(true)
		errMsg := err.Error()
		if rerr != nil {
			errMsg = fmt.Sprintf("%s；旧配置与凭证恢复未完全成功: %v", errMsg, rerr)
		} else {
			errMsg = fmt.Sprintf("%s；已回滚旧配置与凭证", errMsg)
		}
		jwrite(w, 500, map[string]any{
			"ok":    false,
			"error": errMsg,
			"hint":  "应用新凭证失败，已回滚旧配置与凭证。请通过 SSH 执行 " + adminCmdHint("logs "+confTarget) + " 检查错误日志。",
			"uris":  buildURIs(configGet(), readSecrets()),
		})
		return
	}
	c := configGet()
	sec := readSecrets()
	jwrite(w, 200, map[string]any{"ok": true, "uris": buildURIs(c, sec)})
}

// ===================== 证书 =====================

// dynuConfigured 报告当前是否已配置 Dynu API Key。
func dynuConfigured(c Config) bool {
	return c.DynuAPIKey != ""
}

// acmeEmailOrDefault 返回 acme 注册邮箱，缺省回退 admin@<域名>（与 cert-issue.sh 一致）。
func acmeEmailOrDefault(c Config) string {
	if e := strings.TrimSpace(c.AcmeEmail); e != "" {
		return e
	}
	if c.Domain != "" {
		return "admin@" + c.Domain
	}
	return "admin@example.com"
}

// shellSingleQuote 使用 POSIX 单引号转义（' -> '\''），确保写入 account.conf 时绝不发生 shell 注入。
func shellSingleQuote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

// validateAcmeCred 严格校验写入 acme.sh account.conf 的 Dynu 凭证：
// 允许空串（未填/清空），非空时拒绝控制字符、空白以及 shell 元字符。
func validateAcmeCred(label, v string) string {
	if v == "" {
		return ""
	}
	if len(v) > 256 {
		return label + " 长度不得超过 256 字符"
	}
	const forbidden = "'\"`$\\;|&<>()"
	if hasControlOrSpace(v) || strings.ContainsAny(v, forbidden) {
		return label + " 不能包含空白、控制字符或引号/反引号/$/\\ 等 shell 特殊字符"
	}
	return ""
}

// validateAcmeEmail 严格校验 ACME 注册邮箱格式与 shell 安全性。
func validateAcmeEmail(v string) string {
	if v == "" {
		return ""
	}
	if len(v) > 254 {
		return "acme_email 长度不得超过 254 字符"
	}
	if msg := validateAcmeCred("acme_email", v); msg != "" {
		return msg
	}
	addr, err := mail.ParseAddress(v)
	if err != nil || addr.Address != v {
		return "acme_email 邮箱格式无效"
	}
	at := strings.IndexByte(v, '@')
	if at <= 0 || at >= len(v)-1 || strings.Count(v, "@") != 1 {
		return "acme_email 邮箱格式无效"
	}
	domain := v[at+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return "acme_email 邮箱域名格式无效"
	}
	return ""
}

// writeAcmeAccountConf 把 Dynu 凭证 + 邮箱写进 acme.sh 的 account.conf，
// 使续期 cron（不带环境变量）也能读到凭证。
//
// account.conf 是 KEY='VALUE' 的 shell 脚本片段（acme.sh 用 source 加载）。
// 本函数：读取现有内容 → 按行 upsert 指定键（POSIX 单引号转义）→ 原子写回。
// 空字段不写（保留 acme.sh 已持久化的旧值，不主动清除）。
func writeAcmeAccountConf(c Config) error {
	kv := map[string]string{}
	if v := strings.TrimSpace(c.AcmeEmail); v != "" {
		kv["ACCOUNT_EMAIL"] = v
	}
	if v := strings.TrimSpace(c.DynuAPIKey); v != "" {
		kv["DYNU_API_KEY"] = v
	}
	if len(kv) == 0 {
		return nil
	}
	for k, v := range kv {
		if strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("%s 不能包含换行或 NUL", k)
		}
	}
	data, _ := os.ReadFile(acmeAccountConf)
	lines := strings.Split(string(data), "\n")
	written := make(map[string]bool)
	var out []string
	for _, ln := range lines {
		key := ""
		if eq := strings.IndexByte(ln, '='); eq > 0 {
			key = strings.TrimSpace(ln[:eq])
		}
		if newv, ok := kv[key]; ok {
			out = append(out, fmt.Sprintf("%s=%s", key, shellSingleQuote(newv)))
			written[key] = true
			continue
		}
		out = append(out, ln)
	}
	// 追加新增键（稳定顺序：ACCOUNT_EMAIL, DYNU_API_KEY）
	order := []string{"ACCOUNT_EMAIL", "DYNU_API_KEY"}
	seen := map[string]bool{}
	for _, k := range order {
		if _, ok := kv[k]; ok && !written[k] && !seen[k] {
			out = append(out, fmt.Sprintf("%s=%s", k, shellSingleQuote(kv[k])))
			seen[k] = true
		}
	}
	content := strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
	return atomicWrite(acmeAccountConf, []byte(content))
}

var certIssueLog = "/var/log/ansgo/cert-issue.log"

// 记录日志边界，脚本轮转后从新内容读取；单次响应至多 64KB。
type certLogStart struct {
	offset int64
	anchor string
}

func certLogBoundary() certLogStart {
	f, err := os.Open(certIssueLog)
	if err != nil {
		return certLogStart{}
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return certLogStart{}
	}
	n := min(st.Size(), 64)
	b := make([]byte, n)
	_, _ = f.ReadAt(b, st.Size()-n)
	return certLogStart{st.Size(), string(b)}
}
func certLogSince(start certLogStart, fallback []byte) string {
	f, err := os.Open(certIssueLog)
	if err != nil {
		return string(fallback[:min(len(fallback), 64*1024)])
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	b := make([]byte, len(start.anchor))
	_, _ = f.ReadAt(b, start.offset-int64(len(b)))
	if st.Size() < start.offset || string(b) != start.anchor {
		start.offset = 0
	}
	offset := max(start.offset, st.Size()-64*1024)
	_, _ = f.Seek(offset, io.SeekStart)
	out, _ := io.ReadAll(io.LimitReader(f, 64*1024))
	if len(out) == 0 {
		return string(fallback[:min(len(fallback), 64*1024)])
	}
	return string(out)
}

func certRestartResponse(w http.ResponseWriter, c Config, out, msg string) {
	scheduleSelfRestart(3)
	jwrite(w, 200, map[string]any{"ok": true, "log": out, "cert": certInfoFull(c),
		"restart_in": 3, "new_url": fmt.Sprintf("https://%s:%d%s", c.Domain, c.PanelPort, c.URLPath), "msg": msg})
}

func certSnapshots(c Config) ([]fileSnapshot, error) {
	cert, key := certPaths(c)
	var saved []fileSnapshot
	for _, path := range []string{cert, key} {
		s, err := snapshot(path)
		if err != nil {
			return nil, err
		}
		saved = append(saved, s)
	}
	return saved, nil
}

func restoreCertSnapshots(saved []fileSnapshot) error {
	var err error
	for _, s := range saved {
		err = errors.Join(err, s.restore())
	}
	return err
}

// manual 的源配置一直生效到签发、密钥对校验及配置应用全部成功。
func issueAndActivateCert(w http.ResponseWriter, c Config) {
	if !dynuConfigured(c) {
		jerr(w, 400, "尚未配置 Dynu API Key，请先填写后再签发")
		return
	}
	// 先保存凭证，失败重试时仍可使用；保留当前证书模式与路径。
	current := configGet()
	current.DynuAPIKey, current.AcmeEmail = c.DynuAPIKey, c.AcmeEmail
	if err := configSet(current); err != nil {
		jerr(w, 500, err.Error())
		return
	}
	c.CertMode = "acme"
	saved, err := certSnapshots(c)
	if err != nil {
		jerr(w, 500, "无法备份目标证书: "+err.Error())
		return
	}
	out, err := runCertIssue(c)
	cert, key := certPaths(c)
	if err == nil {
		_, err = tls.LoadX509KeyPair(cert, key)
	}
	if err == nil {
		err = applyConfigTransaction(c, func() error { return nil }, func() error {
			if err := reloadProxyServices(); err != nil {
				// Docker manual 与 ACME 共用固定路径，恢复旧配置前先恢复旧证书。
				return errors.Join(err, restoreCertSnapshots(saved))
			}
			return nil
		},
			[]string{"/etc/sing-box/config.json", "/etc/caddy/Caddyfile"})
	}
	if err != nil {
		err = errors.Join(err, restoreCertSnapshots(saved))
		jwrite(w, 500, map[string]any{"ok": false, "log": out, "error": err.Error(), "msg": "签发或应用失败，证书模式未切换"})
		return
	}
	certRestartResponse(w, c, out, "证书已签发并切换到 ACME，面板将在 3 秒后重启。")
}

// runCertIssue 调用 ansgo-cert-issue.sh 签发证书（同步阻塞，约 1-3 分钟）。
// 凭证从 Config 注入环境变量（与 install.sh 同语义），不再依赖调用方传环境。
// 返回 (日志, 错误)。
func runCertIssue(c Config) (string, error) {
	// 先把凭证写进 account.conf，保证续期 cron 可用（issue 流程也会通过环境读到）。
	_ = writeAcmeAccountConf(c)

	start := certLogBoundary()
	cmd := command("bash", binCertIssue)
	cmd.Env = append(os.Environ(),
		"DOMAIN="+c.Domain,
		"EMAIL="+acmeEmailOrDefault(c),
		"DYNU_API_KEY="+c.DynuAPIKey,
		"ANSGO_SKIP_PANEL_RESTART=1",
		"ANSGO_SKIP_PROXY_RESTART=1",
	)
	out, err := cmd.CombinedOutput()
	return certLogSince(start, out), err
}

func certHandler(w http.ResponseWriter, r *http.Request) {
	c := configGet()
	jwrite(w, 200, certInfoFull(c))
}

func certRenewHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	c := configGet()
	if c.CertMode == "manual" {
		jerr(w, 400, "当前为手动证书模式，无法通过 acme.sh 续期。请在服务器替换证书文件后点击「重新加载证书」。")
		return
	}
	// v1.5.27：续期前确保 account.conf 含最新凭证（manual→acme 切换后续期也能读到）。
	_ = writeAcmeAccountConf(c)
	saved, err := certSnapshots(c)
	if err != nil {
		jerr(w, 500, "无法备份当前证书: "+err.Error())
		return
	}
	start := certLogBoundary()
	renew := command(binAcme, "--renew", "-d", c.Domain, "--ecc", "--force")
	renew.Env = append(os.Environ(), "ANSGO_SKIP_PANEL_RESTART=1", "ANSGO_SKIP_PROXY_RESTART=1")
	out, err := renew.CombinedOutput()
	if err == nil {
		cert, key := certPaths(c)
		_, err = tls.LoadX509KeyPair(cert, key)
	}
	applied := err == nil
	if applied {
		err = reloadProxyServices()
	}
	logOut := certLogSince(start, out)
	if err != nil {
		err = errors.Join(err, restoreCertSnapshots(saved))
		if applied {
			err = errors.Join(err, reloadProxyServices())
		}
		jwrite(w, 500, map[string]any{"ok": false, "log": logOut, "error": err.Error()})
		return
	}
	certRestartResponse(w, c, logOut, "证书已续期，面板将在 3 秒后重启。")
}

// certReloadHandler 手动证书模式下，用户在服务器替换证书文件后点此触发三服务重新读取。
// 不跑 acme.sh，直接调 ansgo-cert-reload（restart caddy/sing-box/ansgo-panel）。
func certReloadHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	c := configGet()
	// Docker manual 模式：服务使用容器内 /etc/ssl/ansgo/ 副本，宿主证书由计划任务同步到
	// 固定挂载目录 /host/manual-certs。先跑同步脚本（仅在证书变化时才替换）再 reload，
	// 让「同步并重新加载」按钮具备真实同步能力，而不是只 reload 旧副本。
	if c.CertMode == "manual" && isDockerMode() {
		if _, err := os.Stat(binManualCertSync); err != nil {
			jerr(w, 500, "容器内未找到同步脚本 "+binManualCertSync+"，请通过升级脚本更新镜像。")
			return
		}
		// 检查同步源是否就绪（/host/manual-certs 由宿主计划任务填充）
		srcFull := "/host/manual-certs/fullchain.pem"
		srcKey := "/host/manual-certs/privkey.pem"
		if _, err := os.Stat(srcFull); err != nil {
			jerr(w, 400, "尚未发现同步源 "+srcFull+"。请在证书管理页复制「系统自动任务一键安装」或「宝塔计划任务脚本」到宿主机执行后再点此按钮。")
			return
		}
		if _, err := os.Stat(srcKey); err != nil {
			jerr(w, 400, "尚未发现同步源 "+srcKey+"。请在证书管理页复制「系统自动任务一键安装」或「宝塔计划任务脚本」到宿主机执行后再点此按钮。")
			return
		}
		syncOut, syncErr := command("/bin/bash", binManualCertSync).CombinedOutput()
		if syncErr != nil {
			if exit, ok := syncErr.(*exec.ExitError); !ok || exit.ExitCode() != 10 {
				jerr(w, 500, "同步证书失败: "+string(syncOut))
				return
			}
		}
		log.Printf("cert reload (docker manual): ansgo-sync-manual-cert: %s", string(syncOut))
	}
	fullchain, privkey := certPaths(c)
	if _, err := tls.LoadX509KeyPair(fullchain, privkey); err != nil {
		jerr(w, 400, "证书/私钥无效或不匹配: "+err.Error())
		return
	}
	if err := reloadProxyServices(); err != nil {
		jerr(w, 500, err.Error())
		return
	}
	newURL := fmt.Sprintf("https://%s:%d%s", c.Domain, c.PanelPort, c.URLPath)
	scheduleSelfRestart(3)
	jwrite(w, 200, map[string]any{
		"ok":         true,
		"restart_in": 3,
		"new_url":    newURL,
		"msg":        "证书已重新加载，面板将在 3 秒后重启。",
		"cert":       certInfoFull(c),
	})
}

// certConfigHandler 读取/设置证书来源模式（acme | manual）+ Dynu API Key
//
// GET  -> {mode, fullchain, privkey, cert_info, domain,
//
//	       dynu:{has_api_key}, dynu_configured, acme_email}
//	Dynu 凭证绝不回传明文（敏感），只回传是否存在（boolean），前端据此显示「已配置/未配置」。
//
// POST -> {mode?, fullchain?, privkey?, dynu_api_key?, acme_email?}
//   - 仅当字段非 nil 时更新；传空串可清除该字段。
//   - manual 模式校验两文件可读。
//   - 切到 acme 或更新了 Dynu API Key 时，把凭证写进 acme.sh account.conf（供续期 cron 使用）。
//   - 保存后重生成配置 + 重启 caddy/sing-box/面板。
func certConfigHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		c := configGet()
		runtimeFullchain, runtimePrivkey := certPaths(c)
		jwrite(w, 200, map[string]any{
			"mode":              c.CertMode,
			"fullchain":         c.CertFullchain,
			"privkey":           c.CertPrivkey,
			"host_fullchain":    c.CertHostFullchain,
			"host_privkey":      c.CertHostPrivkey,
			"runtime_fullchain": runtimeFullchain,
			"runtime_privkey":   runtimePrivkey,
			"docker_mode":       isDockerMode(),
			"cert_info":         certInfoFull(c),
			"domain":            c.Domain,
			"dynu": map[string]bool{
				"has_api_key": c.DynuAPIKey != "",
			},
			"dynu_configured": dynuConfigured(c),
			"acme_email":      c.AcmeEmail,
		})
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	c := configGet()
	original := cloneConfig(c)
	// POST
	var b struct {
		Mode          *string `json:"mode"`
		Fullchain     *string `json:"fullchain"`
		Privkey       *string `json:"privkey"`
		HostFullchain *string `json:"host_fullchain"`
		HostPrivkey   *string `json:"host_privkey"`
		DynuAPIKey    *string `json:"dynu_api_key"`
		AcmeEmail     *string `json:"acme_email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	acmeAccountChanged := false
	if b.Mode != nil {
		m := strings.TrimSpace(*b.Mode)
		if m != "acme" && m != "manual" {
			jerr(w, 400, "mode 必须为 acme 或 manual")
			return
		}
		c.CertMode = m
	}
	if b.Fullchain != nil {
		c.CertFullchain = strings.TrimSpace(*b.Fullchain)
	}
	if b.Privkey != nil {
		c.CertPrivkey = strings.TrimSpace(*b.Privkey)
	}
	if b.HostFullchain != nil {
		c.CertHostFullchain = strings.TrimSpace(*b.HostFullchain)
	}
	if b.HostPrivkey != nil {
		c.CertHostPrivkey = strings.TrimSpace(*b.HostPrivkey)
	}
	if b.DynuAPIKey != nil {
		v := strings.TrimSpace(*b.DynuAPIKey)
		if msg := validateAcmeCred("dynu_api_key", v); msg != "" {
			jerr(w, 400, msg)
			return
		}
		if v != c.DynuAPIKey {
			acmeAccountChanged = true
		}
		c.DynuAPIKey = v
	}
	if b.AcmeEmail != nil {
		v := strings.TrimSpace(*b.AcmeEmail)
		if msg := validateAcmeEmail(v); msg != "" {
			jerr(w, 400, msg)
			return
		}
		if v != c.AcmeEmail {
			acmeAccountChanged = true
		}
		c.AcmeEmail = v
	}
	if original.CertMode == "manual" && c.CertMode == "acme" {
		issueAndActivateCert(w, c)
		return
	}
	// manual 模式必须两路径齐全。Docker 部署下用户填写的是宿主源路径，容器服务仍使用 /etc/ssl/ansgo/ 副本；
	// 因此不在容器内直接读取宿主源路径，而是由同步脚本/计划任务导入固定挂载目录。
	if c.CertMode == "manual" {
		if isDockerMode() {
			if c.CertHostFullchain == "" && c.CertHostPrivkey == "" {
				// 兼容旧前端/旧 API：把 fullchain/privkey 当作宿主源路径接收。
				c.CertHostFullchain = strings.TrimSpace(c.CertFullchain)
				c.CertHostPrivkey = strings.TrimSpace(c.CertPrivkey)
			}
			if c.CertHostFullchain == "" || c.CertHostPrivkey == "" {
				jerr(w, 400, "Docker 手动模式需同时提供宿主机证书与私钥的完整文件路径")
				return
			}
			c.CertFullchain = dockerRuntimeCert
			c.CertPrivkey = dockerRuntimeKey
		} else {
			if c.CertFullchain == "" || c.CertPrivkey == "" {
				jerr(w, 400, "手动模式需同时提供证书与私钥的完整文件路径")
				return
			}
			if _, err := os.ReadFile(c.CertFullchain); err != nil {
				jerr(w, 400, "证书文件无法读取: "+err.Error())
				return
			}
			if _, err := os.ReadFile(c.CertPrivkey); err != nil {
				jerr(w, 400, "私钥文件无法读取: "+err.Error())
				return
			}
		}
	}
	tlsChanged := c.CertMode != original.CertMode || c.CertFullchain != original.CertFullchain || c.CertPrivkey != original.CertPrivkey
	if tlsChanged {
		cert, key := certPaths(c)
		if err := validateCertPairFiles(cert, key); err != nil {
			jerr(w, 400, err.Error())
			return
		}
	}
	// v1.5.27：acme 模式且凭证或注册邮箱有变更 → 纳入事务写进 account.conf 并传播写入失败。
	var acmeSnap fileSnapshot
	hasAcmeSnap := false
	if c.CertMode == "acme" && acmeAccountChanged {
		if s, sErr := snapshot(acmeAccountConf); sErr == nil {
			acmeSnap = s
			hasAcmeSnap = true
		}
		if err := os.MkdirAll(filepath.Dir(acmeAccountConf), 0700); err != nil {
			jerr(w, 500, "准备 ACME 账户目录失败: "+err.Error())
			return
		}
		if err := writeAcmeAccountConf(c); err != nil {
			jerr(w, 500, "写入 ACME 账户配置失败: "+err.Error())
			return
		}
	}
	var saveErr error
	if tlsChanged {
		saveErr = applyConfigTransaction(c, func() error { return nil }, reloadProxyServices, []string{"/etc/sing-box/config.json", "/etc/caddy/Caddyfile"})
	} else {
		saveErr = configSet(c)
	}
	if saveErr != nil {
		if hasAcmeSnap {
			_ = acmeSnap.restore()
		}
		jerr(w, 500, "证书设置应用失败: "+saveErr.Error())
		return
	}
	if !tlsChanged {
		jwrite(w, 200, map[string]any{"ok": true, "cert": certInfoFull(c)})
		return
	}

	newURL := fmt.Sprintf("https://%s:%d%s", c.Domain, c.PanelPort, c.URLPath)
	scheduleSelfRestart(3)
	jwrite(w, 200, map[string]any{
		"ok": true, "restart_in": 3, "new_url": newURL,
		"msg":  "证书设置已保存，三服务将在 3 秒后重启（面板会断开，请用新证书重新访问）。",
		"cert": certInfoFull(c),
	})
}

// certIssueHandler 触发一次完整 acme 签发流程（ansgo-cert-issue.sh）。
// 适用场景：manual→acme 切换后、或证书丢失/DNS 变更后，用已保存的 Dynu 凭证重新签发。
// v1.5.27：补全「首次 manual 部署后切 acme 没法签发」的遗漏。
//
// 同步阻塞执行（约 1-3 分钟 DNS-01 签发），失败返回 acme.sh 日志供前端展示。
func certIssueHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	c := configGet()
	// 兼容空请求；manual 模式可直接提交凭证并签发，无需先改用尚不存在的证书。
	var body struct {
		DynuAPIKey *string `json:"dynu_api_key"`
		AcmeEmail  *string `json:"acme_email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		jerr(w, 400, "请求格式错误")
		return
	}
	if body.DynuAPIKey != nil {
		v := strings.TrimSpace(*body.DynuAPIKey)
		if msg := validateAcmeCred("dynu_api_key", v); msg != "" {
			jerr(w, 400, msg)
			return
		}
		c.DynuAPIKey = v
	}
	if body.AcmeEmail != nil {
		v := strings.TrimSpace(*body.AcmeEmail)
		if msg := validateAcmeEmail(v); msg != "" {
			jerr(w, 400, msg)
			return
		}
		c.AcmeEmail = v
	}
	issueAndActivateCert(w, c)
}

// ===================== 面板设置 =====================

// validateDisguise 严格校验写入 Caddyfile 的伪装站配置，防止 Caddyfile 注入。
func validateDisguise(v string) bool {
	if v == "page" || v == "file" || v == "file_server" {
		return true
	}
	if !strings.HasPrefix(v, "proxy:") {
		return false
	}
	rawURL := strings.TrimPrefix(v, "proxy:")
	if rawURL == "" || len(rawURL) > 512 {
		return false
	}
	if hasControlOrSpace(rawURL) || strings.ContainsAny(rawURL, "{}#\"'\\$") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if p := u.Port(); p != "" {
		pn, err := strconv.Atoi(p)
		if err != nil || !validPort(pn) {
			return false
		}
	}
	host := u.Hostname()
	if net.ParseIP(host) == nil {
		for _, r := range host {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-') {
				return false
			}
		}
		if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.HasPrefix(host, "-") || strings.Contains(host, "..") {
			return false
		}
	}
	return true
}

func settingsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		c := configGet()
		ip, hint := resolveServerIP(c)
		jwrite(w, 200, map[string]any{
			"domain":               c.Domain,
			"server_ip":            c.ServerIP,
			"server_ip_resolved":   ip,
			"server_ip_hint":       hint,
			"panel_port":           c.PanelPort,
			"panel_title":          c.PanelTitle,
			"url_path":             c.URLPath,
			"admin_user":           c.AdminUser,
			"session_hours":        c.SessionHours,
			"login_lock_threshold": c.LoginLockThreshold,
			"login_lock_minutes":   c.LoginLockMinutes,
			"ss_port":              c.SSPort, "anytls_port": c.AnyTLSPort, "socks_port": c.SocksPort, "naive_port": c.NaivePort,
			"disguise_panel": c.DisguisePanel,
			"disguise_naive": c.DisguiseNaive,
			"caddy_enable":   c.CaddyEnable,
			"cert_mode":      c.CertMode,
			"cert_days_left": certInfoFull(c)["days_left"],
			"backup_keep":    backupKeep(c),
		})
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	c := configGet()
	originalPanelPort := c.PanelPort
	var b struct {
		URLPath            *string `json:"url_path"`
		PanelTitle         *string `json:"panel_title"`
		SessionHours       *int    `json:"session_hours"`
		AdminUser          *string `json:"admin_user"`
		AdminPass          *string `json:"admin_pass"`
		PanelPort          *int    `json:"panel_port"`
		LoginLockThreshold *int    `json:"login_lock_threshold"`
		LoginLockMinutes   *int    `json:"login_lock_minutes"`
		DisguisePanel      *string `json:"disguise_panel"`
		DisguiseNaive      *string `json:"disguise_naive"`
		ServerIP           *string `json:"server_ip"`
		BackupKeep         *int    `json:"backup_keep"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	if b.BackupKeep != nil {
		if *b.BackupKeep < 1 || *b.BackupKeep > 30 {
			jerr(w, 400, "backup_keep 必须为 1-30")
			return
		}
		c.BackupKeep = *b.BackupKeep
	}
	needRestart := false
	needCaddyReload := false
	credChanged := false
	// v1.5.21 修复：仅在 url_path 真正变化时才触发重启；v1.10.0 增加严格路径校验，拒绝 ?/# 等分隔符。
	if b.URLPath != nil {
		newPath, pathErr := validateURLPath(*b.URLPath)
		if pathErr != "" {
			jerr(w, 400, pathErr)
			return
		}
		if newPath != c.URLPath {
			c.URLPath = newPath
			needRestart = true
		}
	}
	if b.PanelTitle != nil {
		c.PanelTitle = strings.TrimSpace(*b.PanelTitle)
		if c.PanelTitle == "" {
			c.PanelTitle = "ANS-GO 管理面板"
		}
	}
	if b.SessionHours != nil {
		c.SessionHours = clamp(*b.SessionHours, 1, 720)
	}
	if b.AdminUser != nil && strings.TrimSpace(*b.AdminUser) != "" {
		newUser := strings.TrimSpace(*b.AdminUser)
		if newUser != c.AdminUser {
			c.AdminUser = newUser
			credChanged = true
		}
	}
	if b.AdminPass != nil && *b.AdminPass != "" {
		hash, err := bcryptHash(*b.AdminPass)
		if err != nil {
			jerr(w, 500, "密码哈希失败")
			return
		}
		c.AdminPassHash = hash
		credChanged = true
	}
	if b.PanelPort != nil && *b.PanelPort != c.PanelPort {
		if !validPort(*b.PanelPort) {
			jerr(w, 400, "面板端口非法")
			return
		}
		if err := portProbeFn(*b.PanelPort); err != nil {
			jerr(w, 400, err.Error())
			return
		}
		c.PanelPort = *b.PanelPort
		if msg := portConflicts(c); msg != "" {
			jerr(w, 400, "端口冲突: "+msg)
			return
		}
		needRestart = true
	}
	if b.LoginLockThreshold != nil {
		c.LoginLockThreshold = clamp(*b.LoginLockThreshold, 1, 100)
	}
	if b.LoginLockMinutes != nil {
		c.LoginLockMinutes = clamp(*b.LoginLockMinutes, 1, 1440)
	}
	if b.DisguisePanel != nil && *b.DisguisePanel != "" {
		if !validateDisguise(*b.DisguisePanel) {
			jerr(w, 400, "直访伪装格式错误：应为 proxy:<URL> 或 page")
			return
		}
		if c.DisguisePanel != *b.DisguisePanel {
			c.DisguisePanel = *b.DisguisePanel
			needCaddyReload = true
		}
	}
	if b.DisguiseNaive != nil && *b.DisguiseNaive != "" {
		if !validateDisguise(*b.DisguiseNaive) {
			jerr(w, 400, "Naive伪装格式错误：应为 proxy:<URL> 或 page")
			return
		}
		if c.DisguiseNaive != *b.DisguiseNaive {
			c.DisguiseNaive = *b.DisguiseNaive
			needCaddyReload = true
		}
	}
	// v1.5.18：服务器公网 IP（VPC 下手动填写）。
	// 字段存在性语义：未提交（nil，前端未编辑不提交该字段）→ 完全不动 ServerIP
	//（锁内重放也跳过）；显式提交空串 → 清空（回退自动探测/域名）；非空 → 校验后生效。
	if b.ServerIP != nil {
		ip := strings.TrimSpace(*b.ServerIP)
		if ip != "" {
			// 校验为合法 IPv4/IPv6，且非回环/链路本地
			parsed := net.ParseIP(ip)
			if parsed == nil {
				jerr(w, 400, "服务器 IP 格式非法（须为 IPv4 或 IPv6）")
				return
			}
			if parsed.IsLoopback() || parsed.IsLinkLocalUnicast() || parsed.IsLinkLocalMulticast() {
				jerr(w, 400, "服务器 IP 不能是回环或链路本地地址")
				return
			}
		}
		c.ServerIP = ip
	}
	// 写回前记录完整快照，以便 Caddy 重载失败时将 panel.json 完整回滚。
	prev := configGet()
	// 写回走锁内重放（configSetApplySettings）：以最新内存配置为 base 只覆盖
	// 设置页字段；请求处理期间并发落盘的探测 server_ip / 落地 / 端口 / 证书
	// 变更不被旧快照抹掉。ServerIP 仅在请求显式提交时才重放。
	if err := configSetApplySettings(c, b.ServerIP != nil); err != nil {
		jerr(w, 500, "保存失败: "+err.Error())
		return
	}
	if needCaddyReload && needCaddy(c) {
		if _, err := genconfRestartVerify("caddy"); err != nil {
			restoreErr := configSet(prev)
			if restoreErr == nil {
				_, restoreErr = genconfRestartVerify("caddy")
			}
			if restoreErr != nil {
				jerr(w, 500, fmt.Sprintf("%v；旧配置恢复未完全成功: %v", err, restoreErr))
				return
			}
			jerr(w, 500, fmt.Sprintf("%v；已回滚伪装与面板设置", err))
			return
		}
	}
	if credChanged {
		credEpoch.Add(1)
		sessionDeleteAll()
		clearSessionCookie(w, c.URLPath)
	}
	var fwSync *fwSyncSummary
	if b.PanelPort != nil && c.PanelPort != originalPanelPort {
		fwSync = syncFirewallForConfigChange(prev, c)
	}
	if needRestart {
		sessionDeleteAll()
		clearSessionCookie(w, prev.URLPath)
		newURL := fmt.Sprintf("https://%s:%d%s", c.Domain, c.PanelPort, c.URLPath)
		scheduleSelfRestart(3)
		resp := map[string]any{"ok": true, "restart_in": 3, "new_url": newURL, "msg": "设置已保存，面板将在 3 秒后重启（如改了端口/路径需用新地址重新登录）。"}
		if fwSync != nil {
			resp["firewall"] = fwSync
		}
		jwrite(w, 200, resp)
		return
	}
	if credChanged {
		jwrite(w, 200, map[string]any{"ok": true, "relogin": true, "msg": "管理员账号或密码已修改，全部旧会话已失效，请重新登录。"})
		return
	}
	jwrite(w, 200, map[string]bool{"ok": true})
}

// detectPublicIPHandler 主动检测公网 IP（v1.5.18）。
// 仅当用户在面板设置页点「🔍 自动检测公网 IP」按钮时才触发外发请求。
// 与启动自动探测共用 fetchPublicIP（同一套校验：直连不走环境代理、超时、
// 响应限长、拒绝内网/非法地址），区别是本接口只把候选 IP 返回给前端，
// 由用户确认后在「💾 保存」里提交，绝不直接写配置。
func detectPublicIPHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		jerr(w, 405, "方法不允许")
		return
	}
	ip, source, err := fetchPublicIP(r.Context(), false, publicIPProbeTimeout)
	if err != nil {
		log.Printf("手动公网 IP 检测失败: %v", err)
		jerr(w, 503, "所有公网 IP 检测服务均不可达（可能服务器无法访问外网），请手动填写 IP")
		return
	}
	jwrite(w, 200, map[string]any{"ok": true, "ip": ip, "source": source})
}

// publicIPEchoEndpoints 依次尝试的公网 echo 服务（互为兜底）。
var publicIPEchoEndpoints = []string{
	"https://api.ipify.org?format=text",
	"https://ifconfig.me/ip",
	"https://4.icanhazip.com",
}

const (
	// publicIPProbeTimeout 单个 echo 服务的请求超时。
	publicIPProbeTimeout = 6 * time.Second
	// publicIPMaxBodyLength echo 响应体最大字节数（IP 文本最长 45 字符），
	// 超长视为异常响应拒绝，防被劫持端点倾倒数据。
	publicIPMaxBodyLength = 64
)

// publicIPProbeTotalTimeout 一次完整探测（全部端点串行）的总超时。
// var 而非常量便于测试注入更短时限。
var publicIPProbeTotalTimeout = 3 * publicIPProbeTimeout

// newDirectHTTPClient 探测专用客户端，约束：
//   - Proxy=nil 显式禁用 HTTP_PROXY/HTTPS_PROXY：经代理出站拿到的是代理出口
//     IP 而非本机公网 IP，且生产机常见 HTTP_PROXY 指向本机会直接失败；
//   - 禁跟随重定向：echo 端点不该重定向，防被劫持端点把探测导向任意目标；
//   - DisableKeepAlives：探测为一次性请求，不留 keepalive 连接残留；
//   - ipv4Only 时强制 tcp4 拨号（IPv4-only 探测从拨号层保证，而非只过滤响应）。
func newDirectHTTPClient(timeout time.Duration, ipv4Only bool) *http.Client {
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	if ipv4Only {
		d := &net.Dialer{}
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp4", addr)
		}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// fetchPublicIP 依次请求 publicIPEchoEndpoints，返回第一个通过校验的公网 IP。
// 校验：HTTP 200、响应体限长、可解析为 IP、非内网/保留地址；ipv4Only=true 时
// 额外强制 tcp4 拨号且只接受 IPv4 响应。err 聚合各端点失败原因便于排障。
func fetchPublicIP(ctx context.Context, ipv4Only bool, timeout time.Duration) (string, string, error) {
	if len(publicIPEchoEndpoints) == 0 {
		return "", "", fmt.Errorf("无可用公网 IP 检测服务")
	}
	client := newDirectHTTPClient(timeout, ipv4Only)
	defer client.CloseIdleConnections()
	var lastErr error
	for _, ep := range publicIPEchoEndpoints {
		ip, err := fetchEchoEndpoint(ctx, client, ep, ipv4Only)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", ep, err)
			continue
		}
		return ip, ep, nil
	}
	return "", "", fmt.Errorf("全部 %d 个公网 IP 检测服务均失败: %v", len(publicIPEchoEndpoints), lastErr)
}

// fetchEchoEndpoint 请求单个 echo 服务并校验响应为可用的公网 IP。
func fetchEchoEndpoint(ctx context.Context, client *http.Client, ep string, ipv4Only bool) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// 多读 1 字节用于判断超长
	body, err := io.ReadAll(io.LimitReader(resp.Body, publicIPMaxBodyLength+1))
	if err != nil {
		return "", err
	}
	if len(body) > publicIPMaxBodyLength {
		return "", fmt.Errorf("响应超长（>%d 字节）", publicIPMaxBodyLength)
	}
	cand := strings.TrimSpace(string(body))
	parsed := net.ParseIP(cand)
	if parsed == nil {
		return "", fmt.Errorf("响应不是合法 IP: %q", cand)
	}
	if isPrivateIP(cand) {
		return "", fmt.Errorf("响应为内网/保留地址: %s", cand)
	}
	if ipv4Only && parsed.To4() == nil {
		return "", fmt.Errorf("响应为 IPv6（本次探测要求 IPv4）: %s", cand)
	}
	return cand, nil
}

// autoProbeServerIPOnStartup 启动时 server_ip 为空的异步自动探测入口。
// 失败只记日志，不阻塞启动；下次重启（仍为空时）重试。
func autoProbeServerIPOnStartup() {
	if err := probeAndPersistServerIP(context.Background()); err != nil {
		log.Printf("启动自动探测公网 IPv4 未成功（面板运行不受影响，可在「面板设置」手动填写）: %v", err)
	}
}

// probeAndPersistServerIP 探测公网 IPv4 并在 server_ip 仍为空时原子持久化。
// caller ctx 无 deadline 时套 18s 总超时（3 端点 × 单端点 6s）；
// 落盘经 configSetServerIPIfEmpty 锁内复查，已有值不覆盖。
func probeAndPersistServerIP(ctx context.Context) error {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, publicIPProbeTotalTimeout)
		defer cancel()
	}
	ip, source, err := fetchPublicIP(ctx, true, publicIPProbeTimeout)
	if err != nil {
		return err
	}
	set, err := configSetServerIPIfEmpty(ip)
	if err != nil {
		return fmt.Errorf("探测到 IPv4 %s 但写盘失败: %w", ip, err)
	}
	if !set {
		log.Printf("自动探测到 %s，但 server_ip 已有值，不覆盖（来源 %s）", ip, source)
		return nil
	}
	log.Printf("已自动探测并保存服务器公网 IPv4: %s（来源 %s）", ip, source)
	return nil
}

// ===================== 日志 =====================

func logsHandler(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("target")
	if target == "" {
		target = "all"
	}
	svc := svcOfLog(target)
	n := r.URL.Query().Get("n")
	if n == "" {
		n = "200"
	}
	count, parseErr := strconv.Atoi(n)
	if parseErr != nil || count < 1 || count > 1000 {
		jerr(w, 400, "n 必须为 1-1000 的整数")
		return
	}
	n = strconv.Itoa(count)
	out, err := command("journalctl", "-u", svc, "-n", n, "--no-pager", "--output=cat").CombinedOutput()
	if err != nil && len(out) == 0 {
		jerr(w, 500, "读取日志失败")
		return
	}
	jwrite(w, 200, map[string]string{"logs": string(out)})
}

// ===================== 服务健康检测（v1.5.12）=====================

func probeLandingRemote(L LandingService, timeout time.Duration) (string, int64) {
	normalizeLanding(&L)
	if !L.RemoteEnabled {
		return "skip", 0
	}
	if strings.TrimSpace(L.RemoteHost) == "" || L.RemotePort <= 0 {
		return "no", 0
	}
	start := time.Now()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(L.RemoteHost, strconv.Itoa(L.RemotePort)), timeout)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		return "no", ms
	}
	_ = conn.Close()
	return "yes", ms
}

type timeDiag struct {
	NowLocal        string `json:"now_local"`
	NowUTC          string `json:"now_utc"`
	Timezone        string `json:"timezone"`
	Offset          string `json:"offset"`
	NTPSynchronized string `json:"ntp_synchronized"`
	Detail          string `json:"detail,omitempty"`
}

type landingRemoteProbeDetail struct {
	Status   string    `json:"status"`
	Protocol string    `json:"protocol"`
	Addr     string    `json:"addr"`
	MS       int64     `json:"ms"`
	Reason   string    `json:"reason"`
	Time     *timeDiag `json:"time_diag,omitempty"`
}

func currentTimeDiag() *timeDiag {
	now := time.Now()
	name, offset := now.Zone()
	tz := name
	if loc := now.Location(); loc != nil && loc.String() != "" && loc.String() != "Local" {
		tz = loc.String()
	}
	d := &timeDiag{
		NowLocal:        now.Format(time.RFC3339),
		NowUTC:          now.UTC().Format(time.RFC3339),
		Timezone:        tz,
		Offset:          formatUTCOffset(offset),
		NTPSynchronized: "unknown",
	}
	// Docker 容器共享宿主机内核时钟且镜像中已精简 timedatectl，直接返回避免无效 fork 超时。
	if isDockerMode() {
		d.NTPSynchronized = "host"
		d.Detail = "当前为 Docker 容器，容器共享宿主内核时间；NTP 同步状态请在宿主机检查"
		return d
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	out, err := commandContext(ctx, "timedatectl", "show", "-p", "Timezone", "-p", "NTPSynchronized", "--value").Output()
	if err != nil {
		d.Detail = "timedatectl 不可用、超时或当前环境不支持，无法确认 NTP 同步状态"
		return d
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > 0 && strings.TrimSpace(lines[0]) != "" {
		d.Timezone = strings.TrimSpace(lines[0])
	}
	if len(lines) > 1 && strings.TrimSpace(lines[1]) != "" {
		d.NTPSynchronized = strings.TrimSpace(lines[1])
	}
	return d
}

func formatUTCOffset(offset int) string {
	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}
	return fmt.Sprintf("UTC%s%02d:%02d", sign, offset/3600, (offset%3600)/60)
}

var (
	probeHTTPURLs = []string{
		"http://cp.cloudflare.com/generate_204",
		"https://www.cloudflare.com/cdn-cgi/trace",
		"https://example.com/",
	}
	ssProbeSlots = make(chan struct{}, 2)
)

type remoteEndpointSpec struct {
	Role     string // "primary" | "backup" | "fallback"
	ID       string
	Name     string
	Tag      string
	Protocol string // "ss" | "socks" | "direct"
	Host     string
	Port     int
	Method   string
	User     string
	Password string
}

type landingNodeProbeResult struct {
	Role     string    `json:"role"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Tag      string    `json:"tag,omitempty"`
	Protocol string    `json:"protocol"`
	Addr     string    `json:"addr,omitempty"`
	Status   string    `json:"status"`
	MS       int64     `json:"ms"`
	Active   bool      `json:"active,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	Time     *timeDiag `json:"time_diag,omitempty"`
}

type socks5FatalError struct {
	msg string
}

func (e *socks5FatalError) Error() string { return e.msg }

func probeRemoteEndpointDetail(spec remoteEndpointSpec, timeout time.Duration) landingRemoteProbeDetail {
	return probeRemoteEndpointDetailCtx(context.Background(), spec, timeout)
}

func probeRemoteEndpointDetailCtx(parent context.Context, spec remoteEndpointSpec, timeout time.Duration) landingRemoteProbeDetail {
	if parent == nil {
		parent = context.Background()
	}
	proto := strings.ToLower(strings.TrimSpace(spec.Protocol))
	if proto == "" {
		proto = "ss"
	}
	p := landingRemoteProbeDetail{Status: "skip", Protocol: proto}
	if proto == "direct" {
		p.Status = "yes"
		p.Reason = "本机直连兜底"
		return p
	}
	host := strings.TrimSpace(spec.Host)
	p.Addr = net.JoinHostPort(host, strconv.Itoa(spec.Port))
	if host == "" || !validPort(spec.Port) {
		p.Status = "no"
		p.Reason = "远端配置缺少有效地址或端口（1-65535）"
		return p
	}
	if proto == "ss" {
		p.Time = currentTimeDiag()
		if strings.TrimSpace(spec.Method) == "" {
			spec.Method = "2022-blake3-aes-128-gcm"
		}
		if strings.TrimSpace(spec.Password) == "" {
			p.Status = "no"
			p.Reason = "Shadowsocks 远端需填写密钥"
			return p
		}
		normKey, msg := normalizeSS2022Key(spec.Method, spec.Password)
		if msg != "" {
			p.Status = "no"
			p.Reason = "远端 Shadowsocks 配置错误：" + msg
			return p
		}
		spec.Password = normKey
	} else if proto == "socks" {
		if strings.TrimSpace(spec.User) == "" || spec.Password == "" {
			p.Status = "no"
			p.Reason = "SOCKS5 远端需填写用户名和密码"
			return p
		}
		if len(spec.User) > 255 || len(spec.Password) > 255 {
			p.Status = "no"
			p.Reason = "SOCKS5 用户名和密码长度不得超过 255 字节"
			return p
		}
	}
	start := time.Now()
	tcpTimeout := timeout / 3
	if tcpTimeout < 500*time.Millisecond {
		tcpTimeout = 500 * time.Millisecond
	}
	if tcpTimeout > 1500*time.Millisecond {
		tcpTimeout = 1500 * time.Millisecond
	}
	dialCtx, dialCancel := context.WithTimeout(parent, tcpTimeout)
	var d net.Dialer
	conn, err := d.DialContext(dialCtx, "tcp", p.Addr)
	dialCancel()
	p.MS = time.Since(start).Milliseconds()
	if err != nil {
		p.Status = "no"
		p.Reason = "远端 TCP 不可达：" + err.Error()
		return p
	}
	_ = conn.Close()
	probeTimeout := timeout - time.Since(start)
	if probeTimeout < time.Second {
		probeTimeout = time.Second
	}
	if proto == "socks" {
		ok, ms, reason := probeRemoteSocks5ViaDialerCtx(parent, host, spec.Port, spec.User, spec.Password, probeTimeout)
		p.MS += ms
		if ok {
			p.Status = "yes"
			p.Reason = "远端 SOCKS5 协议代理成功"
			return p
		}
		p.Status = "no"
		p.Reason = reason
		if p.Reason == "" {
			p.Reason = "远端 SOCKS5 协议探测失败：请检查用户名/密码或远端出口连通性"
		}
		return p
	}
	if proto != "ss" {
		p.Status = "yes"
		p.Reason = "远端 TCP 可达"
		return p
	}
	ok, ms, reason := probeRemoteShadowsocksEndpointCtx(parent, host, spec.Port, spec.Method, spec.Password, probeTimeout)
	p.MS += ms
	if ok {
		p.Status = "yes"
		p.Reason = "远端 Shadowsocks 协议代理成功"
		return p
	}
	p.Status = "no"
	p.Reason = reason
	if p.Reason == "" {
		p.Reason = "远端 Shadowsocks 协议探测失败：请检查 method/password 是否一致、远端服务是否为 Shadowsocks、远端 SS2022 服务器时间是否已同步"
	}
	return p
}

func probeLandingRemoteDetail(L LandingService, timeout time.Duration) landingRemoteProbeDetail {
	normalizeLanding(&L)
	if !L.RemoteEnabled {
		return landingRemoteProbeDetail{Status: "skip", Protocol: "tcp"}
	}
	return probeRemoteEndpointDetail(remoteEndpointSpec{
		Role:     "primary",
		ID:       L.ID,
		Name:     L.Name,
		Tag:      landingOutboundTag(L.ID),
		Protocol: L.RemoteType,
		Host:     L.RemoteHost,
		Port:     L.RemotePort,
		Method:   L.RemoteMethod,
		User:     L.RemoteUser,
		Password: L.RemotePassword,
	}, timeout)
}

func probeRemoteShadowsocksViaSingBox(L LandingService, timeout time.Duration) (bool, int64, string) {
	normalizeLanding(&L)
	return probeRemoteShadowsocksEndpoint(L.RemoteHost, L.RemotePort, L.RemoteMethod, L.RemotePassword, timeout)
}

func probeRemoteShadowsocksEndpoint(host string, remotePort int, method, password string, timeout time.Duration) (bool, int64, string) {
	return probeRemoteShadowsocksEndpointCtx(context.Background(), host, remotePort, method, password, timeout)
}

func probeRemoteShadowsocksEndpointCtx(parent context.Context, host string, remotePort int, method, password string, timeout time.Duration) (bool, int64, string) {
	if parent == nil {
		parent = context.Background()
	}
	if strings.TrimSpace(method) == "" {
		method = "2022-blake3-aes-128-gcm"
	}
	singBox := "/usr/local/bin/sing-box"
	if _, err := os.Stat(singBox); err != nil {
		if alt, lookErr := exec.LookPath("sing-box"); lookErr == nil {
			singBox = alt
		} else {
			return false, 0, "无法执行 sing-box 协议探测：未找到 sing-box 二进制"
		}
	}
	// 限制同时启动的临时 sing-box 探测进程数，并透传请求取消上下文，避免断开连接后继续占槽位。
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	select {
	case ssProbeSlots <- struct{}{}:
		defer func() { <-ssProbeSlots }()
	case <-ctx.Done():
		return false, 0, "等待探测槽位超时"
	}

	port, err := pickLocalTCPPort()
	if err != nil {
		return false, 0, "无法分配本地临时检测端口：" + err.Error()
	}
	probeDir := "/etc/ansgo/probe-tmp"
	if err := os.MkdirAll(probeDir, 0700); err != nil {
		probeDir = ""
	} else {
		_ = os.Chmod(probeDir, 0700)
		cleanupProbeTempDir(probeDir, 10*time.Minute)
	}
	tmp, err := os.CreateTemp(probeDir, "ansgo-ss-probe-*.json")
	if err != nil {
		return false, 0, "无法创建临时检测配置：" + err.Error()
	}
	_ = tmp.Chmod(0600)
	cfgPath := tmp.Name()
	defer os.Remove(cfgPath)
	cfg := map[string]any{
		"log":       map[string]any{"level": "warn"},
		"inbounds":  []map[string]any{{"type": "mixed", "listen": "127.0.0.1", "listen_port": port}},
		"outbounds": []map[string]any{{"type": "shadowsocks", "tag": "probe-ss-out", "server": host, "server_port": remotePort, "method": method, "password": password}},
	}
	enc := json.NewEncoder(tmp)
	if err := enc.Encode(cfg); err != nil {
		tmp.Close()
		return false, 0, "无法写入临时检测配置：" + err.Error()
	}
	_ = tmp.Close()
	cmd := commandContext(ctx, singBox, "run", "-c", cfgPath)
	var out boundedBuffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		return false, 0, "无法启动 sing-box 协议探测：" + err.Error()
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()
	waitTimeout := timeout / 4
	if waitTimeout < 500*time.Millisecond {
		waitTimeout = 500 * time.Millisecond
	}
	if waitTimeout > 1500*time.Millisecond {
		waitTimeout = 1500 * time.Millisecond
	}
	if !waitTCP("127.0.0.1", port, waitTimeout) {
		return false, 0, "sing-box 临时检测客户端未能监听本地端口；日志：" + sanitizeProbeLog(out.String())
	}
	proxyURL, _ := url.Parse("http://127.0.0.1:" + strconv.Itoa(port))
	tr := &http.Transport{Proxy: http.ProxyURL(proxyURL), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	return probeHTTPThroughClient(ctx, client, timeout, &out)
}

func dialSocks5Target(ctx context.Context, proxyAddr, user, pass, targetAddr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	}
	fail := func(err error) (net.Conn, error) {
		_ = conn.Close()
		return nil, err
	}
	// RFC 1928: 配置了凭据时强制仅协商用户名/密码认证（0x02），避免错误凭据被无认证服务端误放行。
	greet := []byte{0x05, 0x01, 0x02}
	if user == "" && pass == "" {
		greet = []byte{0x05, 0x01, 0x00}
	}
	if _, err := conn.Write(greet); err != nil {
		return fail(err)
	}
	var resp [2]byte
	if _, err := io.ReadFull(conn, resp[:]); err != nil {
		return fail(err)
	}
	if resp[0] != 0x05 {
		return fail(&socks5FatalError{msg: "远端端口响应不是有效的 SOCKS5 协议"})
	}
	switch resp[1] {
	case 0x00:
		// 无需认证
	case 0x02:
		if len(user) > 255 || len(pass) > 255 {
			return fail(&socks5FatalError{msg: "SOCKS5 用户名或密码超过 255 字节"})
		}
		auth := make([]byte, 0, 3+len(user)+len(pass))
		auth = append(auth, 0x01, byte(len(user)))
		auth = append(auth, user...)
		auth = append(auth, byte(len(pass)))
		auth = append(auth, pass...)
		if _, err := conn.Write(auth); err != nil {
			return fail(err)
		}
		var aresp [2]byte
		if _, err := io.ReadFull(conn, aresp[:]); err != nil {
			return fail(err)
		}
		if aresp[1] != 0x00 {
			return fail(&socks5FatalError{msg: "远端 SOCKS5 用户名或密码认证失败"})
		}
	case 0xFF:
		return fail(&socks5FatalError{msg: "远端 SOCKS5 拒绝当前认证方式"})
	default:
		return fail(&socks5FatalError{msg: fmt.Sprintf("远端 SOCKS5 返回不支持的认证方式 0x%02x", resp[1])})
	}

	thost, tportStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return fail(err)
	}
	tport, err := strconv.Atoi(tportStr)
	if err != nil || !validPort(tport) {
		return fail(fmt.Errorf("无效目标端口: %s", tportStr))
	}
	req := make([]byte, 0, 7+len(thost))
	req = append(req, 0x05, 0x01, 0x00)
	if ip := net.ParseIP(thost); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 0x01)
			req = append(req, ip4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(thost) > 255 {
			return fail(errors.New("目标域名过长"))
		}
		req = append(req, 0x03, byte(len(thost)))
		req = append(req, thost...)
	}
	req = append(req, byte(tport>>8), byte(tport))
	if _, err := conn.Write(req); err != nil {
		return fail(err)
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return fail(err)
	}
	if hdr[0] != 0x05 {
		return fail(&socks5FatalError{msg: "远端 SOCKS5 CONNECT 响应协议异常"})
	}
	if hdr[1] != 0x00 {
		return fail(errors.New(socks5ReplyReason(hdr[1])))
	}
	// 消费 BND.ADDR + BND.PORT
	var discardLen int
	switch hdr[3] {
	case 0x01:
		discardLen = 4 + 2
	case 0x04:
		discardLen = 16 + 2
	case 0x03:
		var lbuf [1]byte
		if _, err := io.ReadFull(conn, lbuf[:]); err != nil {
			return fail(err)
		}
		discardLen = int(lbuf[0]) + 2
	default:
		return fail(&socks5FatalError{msg: fmt.Sprintf("远端 SOCKS5 返回未知地址类型 0x%02x", hdr[3])})
	}
	buf := make([]byte, discardLen)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return fail(err)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func socks5ReplyReason(code byte) string {
	switch code {
	case 0x01:
		return "远端 SOCKS5 服务端常规故障"
	case 0x02:
		return "远端 SOCKS5 规则不允许连接到目标"
	case 0x03:
		return "远端 SOCKS5 报告目标网络不可达"
	case 0x04:
		return "远端 SOCKS5 报告目标主机不可达"
	case 0x05:
		return "远端 SOCKS5 报告目标拒绝连接"
	case 0x06:
		return "远端 SOCKS5 报告 TTL 过期"
	case 0x07:
		return "远端 SOCKS5 不支持 CONNECT 命令"
	default:
		return fmt.Sprintf("远端 SOCKS5 CONNECT 失败（错误码 0x%02x）", code)
	}
}

func probeRemoteSocks5ViaDialer(host string, port int, user, pass string, timeout time.Duration) (bool, int64, string) {
	return probeRemoteSocks5ViaDialerCtx(context.Background(), host, port, user, pass, timeout)
}

func probeRemoteSocks5ViaDialerCtx(parent context.Context, host string, port int, user, pass string, timeout time.Duration) (bool, int64, string) {
	if parent == nil {
		parent = context.Background()
	}
	proxyAddr := net.JoinHostPort(host, strconv.Itoa(port))
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	tr := &http.Transport{
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			return dialSocks5Target(dctx, proxyAddr, user, pass, addr)
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	ok, ms, err := probeHTTPViaClient(ctx, client, timeout)
	if ok {
		return true, ms, ""
	}
	return false, ms, classifySocks5ProbeError(err)
}

func classifySocks5ProbeError(err error) string {
	if err == nil {
		return "远端 SOCKS5 协议探测失败"
	}
	var fatal *socks5FatalError
	if errors.As(err, &fatal) {
		return fatal.msg
	}
	s := strings.TrimSpace(err.Error())
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(s, "远端 SOCKS5"):
		return s
	case strings.Contains(lower, "connection refused"):
		return "远端 SOCKS5 端口拒绝连接：请检查服务是否监听、端口是否正确"
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded"):
		return "远端 SOCKS5 协议探测超时：请检查远端防火墙或远端出口连通性"
	case strings.Contains(lower, "eof"):
		return "远端 SOCKS5 连接意外中断：请检查协议类型及用户名/密码"
	default:
		return "远端 SOCKS5 协议探测失败：" + s
	}
}

func probeHTTPViaClient(ctx context.Context, client *http.Client, timeout time.Duration) (bool, int64, error) {
	var lastErr error
	startAll := time.Now()
	deadline := time.Now().Add(timeout)
	for _, probeURL := range probeHTTPURLs {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr == nil {
				lastErr = errors.New("i/o timeout")
			}
			return false, time.Since(startAll).Milliseconds(), lastErr
		}
		if remaining > 1500*time.Millisecond {
			remaining = 1500 * time.Millisecond
		}
		reqCtx, cancel := context.WithTimeout(ctx, remaining)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, probeURL, nil)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		resp, err := client.Do(req)
		ms := time.Since(startAll).Milliseconds()
		if err != nil {
			cancel()
			lastErr = err
			var fatal *socks5FatalError
			if errors.As(err, &fatal) {
				return false, ms, err
			}
			continue
		}
		_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return true, ms, nil
		}
		lastErr = fmt.Errorf("%s 返回 HTTP %d", probeURL, resp.StatusCode)
	}
	if lastErr == nil {
		lastErr = errors.New("探测失败")
	}
	return false, time.Since(startAll).Milliseconds(), lastErr
}

func probeHTTPThroughClient(ctx context.Context, client *http.Client, timeout time.Duration, logs *boundedBuffer) (bool, int64, string) {
	ok, ms, err := probeHTTPViaClient(ctx, client, timeout)
	if ok {
		return true, ms, ""
	}
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	logText := ""
	if logs != nil {
		logText = logs.String()
	}
	return false, ms, classifySSProbeError(errText, logText)
}

func collectLandingEndpointSpecs(c Config, L LandingService) []remoteEndpointSpec {
	normalizeLanding(&L)
	if !L.RemoteEnabled {
		return nil
	}
	byID := make(map[string]LandingService, len(c.Landings))
	for _, item := range c.Landings {
		normalizeLanding(&item)
		byID[item.ID] = item
	}
	primaryName := strings.TrimSpace(L.Name)
	if primaryName == "" {
		if L.ID != "" && L.ID != "draft" {
			primaryName = "落地 #" + L.ID
		} else {
			primaryName = "主远端"
		}
	}
	primaryTag := ""
	if L.ID != "" && L.ID != "draft" {
		primaryTag = landingOutboundTag(L.ID)
	}
	specs := []remoteEndpointSpec{{
		Role:     "primary",
		ID:       L.ID,
		Name:     primaryName,
		Tag:      primaryTag,
		Protocol: L.RemoteType,
		Host:     L.RemoteHost,
		Port:     L.RemotePort,
		Method:   L.RemoteMethod,
		User:     L.RemoteUser,
		Password: L.RemotePassword,
	}}
	seenTags := map[string]bool{}
	if primaryTag != "" {
		seenTags[primaryTag] = true
	}
	visited := map[string]bool{}
	if L.ID != "" && L.ID != "draft" {
		visited[L.ID] = true
	}
	queue := []LandingService{}
	hitDirect := false

	appendTargets := func(ids []string) {
		for _, fid := range ids {
			if len(specs) >= 64 || hitDirect {
				return
			}
			if fid == "direct" {
				if !seenTags["direct"] {
					seenTags["direct"] = true
					specs = append(specs, remoteEndpointSpec{
						Role:     "fallback",
						ID:       "direct",
						Name:     "本机直连",
						Tag:      "direct",
						Protocol: "direct",
					})
				}
				hitDirect = true
				return
			}
			if visited[fid] {
				continue
			}
			target, ok := byID[fid]
			if !ok || !target.RemoteEnabled {
				continue
			}
			visited[fid] = true
			name := strings.TrimSpace(target.Name)
			if name == "" {
				name = "落地 #" + target.ID
			}
			ttag := landingOutboundTag(target.ID)
			if !seenTags[ttag] {
				seenTags[ttag] = true
				specs = append(specs, remoteEndpointSpec{
					Role:     "backup",
					ID:       target.ID,
					Name:     name,
					Tag:      ttag,
					Protocol: target.RemoteType,
					Host:     target.RemoteHost,
					Port:     target.RemotePort,
					Method:   target.RemoteMethod,
					User:     target.RemoteUser,
					Password: target.RemotePassword,
				})
				queue = append(queue, target)
			}
		}
	}

	appendTargets(effectiveFailoverIDs(L))
	for !hitDirect && len(queue) > 0 && len(specs) < 64 {
		cur := queue[0]
		queue = queue[1:]
		appendTargets(effectiveFailoverIDs(cur))
	}
	return specs
}

func collectServiceEndpointSpecs(c Config, s ProxyService) []remoteEndpointSpec {
	normalizeProxyService(&s)
	if s.Type == "naive" || s.LandingID == "" {
		return nil
	}
	byID := make(map[string]LandingService, len(c.Landings))
	for _, item := range c.Landings {
		normalizeLanding(&item)
		byID[item.ID] = item
	}
	primary, ok := byID[s.LandingID]
	if !ok || !primary.RemoteEnabled {
		return nil
	}
	primaryName := strings.TrimSpace(primary.Name)
	if primaryName == "" {
		primaryName = "落地 #" + primary.ID
	}
	primaryTag := landingOutboundTag(primary.ID)
	specs := []remoteEndpointSpec{{
		Role:     "primary",
		ID:       primary.ID,
		Name:     primaryName,
		Tag:      primaryTag,
		Protocol: primary.RemoteType,
		Host:     primary.RemoteHost,
		Port:     primary.RemotePort,
		Method:   primary.RemoteMethod,
		User:     primary.RemoteUser,
		Password: primary.RemotePassword,
	}}
	seenTags := map[string]bool{primaryTag: true}
	visited := map[string]bool{primary.ID: true}
	for _, fid := range s.FailoverIDs {
		if len(specs) >= 64 {
			break
		}
		if fid == "direct" {
			if !seenTags["direct"] {
				seenTags["direct"] = true
				specs = append(specs, remoteEndpointSpec{
					Role: "fallback", ID: "direct", Name: "本机直连", Tag: "direct", Protocol: "direct",
				})
			}
			break
		}
		if visited[fid] {
			continue
		}
		target, ok := byID[fid]
		if !ok || !target.RemoteEnabled {
			continue
		}
		visited[fid] = true
		name := strings.TrimSpace(target.Name)
		if name == "" {
			name = "落地 #" + target.ID
		}
		ttag := landingOutboundTag(target.ID)
		if !seenTags[ttag] {
			seenTags[ttag] = true
			specs = append(specs, remoteEndpointSpec{
				Role:     "backup",
				ID:       target.ID,
				Name:     name,
				Tag:      ttag,
				Protocol: target.RemoteType,
				Host:     target.RemoteHost,
				Port:     target.RemotePort,
				Method:   target.RemoteMethod,
				User:     target.RemoteUser,
				Password: target.RemotePassword,
			})
		}
	}
	return specs
}

func probeServiceAllEndpoints(ctx context.Context, c Config, s ProxyService, timeout time.Duration, refreshFailover bool) ([]landingNodeProbeResult, *failoverState) {
	specs := collectServiceEndpointSpecs(c, s)
	if len(specs) == 0 {
		return nil, nil
	}
	var st *failoverState
	clashByTag := map[string]failoverNodeState{}
	if refreshFailover && len(resolveServiceFailoverChain(c, s)) >= 2 {
		if fresh, err := failoverMgr.CheckServiceNow(ctx, s.ID); err == nil && fresh != nil {
			st = fresh
		} else {
			st = failoverMgr.SnapshotForService(c, s)
		}
		if st != nil {
			for _, n := range st.Nodes {
				if n.Tag != "" {
					clashByTag[n.Tag] = n
				}
			}
		}
	}
	return probeEndpointSpecsConcurrent(ctx, specs, timeout, clashByTag, st), st
}

func probeEndpointSpecsConcurrent(ctx context.Context, specs []remoteEndpointSpec, timeout time.Duration, clashByTag map[string]failoverNodeState, st *failoverState) []landingNodeProbeResult {
	results := make([]landingNodeProbeResult, len(specs))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, sp := range specs {
		wg.Add(1)
		go func(idx int, spec remoteEndpointSpec) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = landingNodeProbeResult{
					Role: spec.Role, ID: spec.ID, Name: spec.Name, Protocol: spec.Protocol,
					Status: "skip", Reason: "请求已取消",
				}
				return
			}
			addr := ""
			if spec.Protocol != "direct" && strings.TrimSpace(spec.Host) != "" && validPort(spec.Port) {
				addr = net.JoinHostPort(strings.TrimSpace(spec.Host), strconv.Itoa(spec.Port))
			}
			if spec.Tag != "" {
				if cn, ok := clashByTag[spec.Tag]; ok && cn.Checked && cn.Healthy {
					reason := "本机直连兜底"
					var td *timeDiag
					if spec.Protocol == "ss" {
						reason = "远端 Shadowsocks 协议代理成功"
						if idx == 0 {
							td = currentTimeDiag()
						}
					} else if spec.Protocol == "socks" {
						reason = "远端 SOCKS5 协议代理成功"
					}
					results[idx] = landingNodeProbeResult{
						Role: spec.Role, ID: spec.ID, Name: spec.Name, Tag: spec.Tag,
						Protocol: spec.Protocol, Addr: addr, Status: "yes", MS: cn.DelayMS,
						Reason: reason, Time: td,
					}
					return
				}
			}
			d := probeRemoteEndpointDetailCtx(ctx, spec, timeout)
			results[idx] = landingNodeProbeResult{
				Role: spec.Role, ID: spec.ID, Name: spec.Name, Tag: spec.Tag,
				Protocol: d.Protocol, Addr: d.Addr, Status: d.Status, MS: d.MS,
				Reason: d.Reason, Time: d.Time,
			}
		}(i, sp)
	}
	wg.Wait()
	activeTag := ""
	if st != nil {
		activeTag = st.ActiveTag
	}
	for i := range results {
		if activeTag != "" {
			results[i].Active = results[i].Tag == activeTag
		} else if i == 0 {
			results[i].Active = true
		}
	}
	return results
}

func probeLandingAllEndpoints(ctx context.Context, c Config, L LandingService, timeout time.Duration, refreshFailover bool) ([]landingNodeProbeResult, *failoverState) {
	specs := collectLandingEndpointSpecs(c, L)
	if len(specs) == 0 {
		return nil, nil
	}
	var st *failoverState
	clashByTag := map[string]failoverNodeState{}
	if refreshFailover && L.ID != "" && L.ID != "draft" && len(resolveLandingFailoverChain(c, L)) >= 2 {
		if fresh, err := failoverMgr.CheckLandingNow(ctx, L.ID); err == nil && fresh != nil {
			st = fresh
		} else {
			st = failoverMgr.Snapshot(c, L)
		}
		if st != nil {
			for _, n := range st.Nodes {
				if n.Tag != "" {
					clashByTag[n.Tag] = n
				}
			}
		}
	}
	return probeEndpointSpecsConcurrent(ctx, specs, timeout, clashByTag, st), st
}

func summarizeLandingEndpoints(nodes []landingNodeProbeResult, st *failoverState) string {
	if len(nodes) == 0 {
		return "未启用远端出口（走 direct）"
	}
	primary := nodes[0]
	backups := nodes[1:]
	backupTotal := len(backups)
	backupOK := 0
	var firstFail *landingNodeProbeResult
	for i := range backups {
		if backups[i].Status == "yes" {
			backupOK++
		} else if firstFail == nil {
			firstFail = &backups[i]
		}
	}
	if primary.Status == "yes" {
		if backupTotal == 0 {
			if primary.Protocol == "ss" && primary.Reason != "" {
				return primary.Reason + "；提示：时区只影响显示，Shadowsocks 2022 依赖系统时间/NTP 同步"
			}
			if primary.Reason != "" {
				return primary.Reason
			}
			return "主远端出口正常"
		}
		if backupOK == backupTotal {
			return fmt.Sprintf("主节点与全部 %d 个备用节点均正常", backupTotal)
		}
		failDetail := firstFail.Name
		if firstFail.Reason != "" {
			failDetail += "：" + firstFail.Reason
		}
		return fmt.Sprintf("主节点正常，但 %d/%d 个备用节点异常（%s）", backupTotal-backupOK, backupTotal, failDetail)
	}
	if backupTotal == 0 {
		return "本机落地入站正常，但远端落地出口异常（" + primary.Addr + "）：" + primary.Reason
	}
	if st != nil && st.FailedOver && !st.AllDown && st.ActiveName != "" {
		return "主节点异常（" + primary.Addr + "），当前已自动故障转移至「" + st.ActiveName + "」：" + primary.Reason
	}
	if backupOK > 0 {
		return fmt.Sprintf("主节点异常（%s），当前 %d/%d 个备用节点可用：%s", primary.Addr, backupOK, backupTotal, primary.Reason)
	}
	return fmt.Sprintf("主节点与全部 %d 个备用节点均异常：%s", backupTotal, primary.Reason)
}

func classifySSProbeError(clientErr, logs string) string {
	logs = sanitizeProbeLog(logs)
	msg := clientErr + " " + logs
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "bad timestamp"):
		return "远端 Shadowsocks 2022 时间戳校验失败：请同步远端服务器系统时间/NTP 后重试"
	case strings.Contains(lower, "decode psk") || strings.Contains(lower, "bad key") || strings.Contains(lower, "decrypt") || strings.Contains(lower, "authentication"):
		return "远端 Shadowsocks 协议认证/加密失败：请检查 method/password 是否与远端服务一致"
	case strings.Contains(lower, "connection refused"):
		return "远端端口拒绝连接：请检查远端服务是否监听、端口是否正确"
	case strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "timeout"):
		return "远端 Shadowsocks 协议探测超时：请检查远端防火墙、网络连通性或远端出口"
	default:
		return "远端 Shadowsocks 协议探测失败：请检查 method/password 是否一致、远端服务是否为 Shadowsocks、远端 SS2022 服务器时间是否已同步；错误：" + strings.TrimSpace(clientErr)
	}
}

func cleanupProbeTempDir(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "ansgo-ss-probe-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil || info.ModTime().Before(cutoff) {
			_ = os.Remove(path)
		}
	}
}

func sanitizeProbeLog(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	patterns := []*regexp.Regexp{
		regexp.MustCompile(`(?i)("password"\s*:\s*")[^"]*(")`),
		regexp.MustCompile(`(?i)(password\s*=\s*)\S+`),
		regexp.MustCompile(`(?i)("remote_password"\s*:\s*")[^"]*(")`),
	}
	for _, re := range patterns {
		s = re.ReplaceAllString(s, `${1}<redacted>${2}`)
	}
	if len(s) > 800 {
		s = s[:800] + "..."
	}
	return s
}

func pickLocalTCPPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func waitTCP(host string, port int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// healthHandler 检测单个服务的运行状态：
//  1. systemd 是否 active（systemctl is-active）
//  2. 配置端口是否在 LISTEN（ss -tln）
//  3. 本机 TCP 自连能否握手（net.DialTimeout）
//
// POST {target: ss|anytls|naive|panel|caddy|group2}
// 返回 {ok, target, enabled, active, port, port_listening, tcp_connect, tcp_ms, summary}
func healthHandler(w http.ResponseWriter, r *http.Request) {
	select {
	case healthSlots <- struct{}{}:
		defer func() { <-healthSlots }()
	default:
		jerr(w, 429, "健康检测进行中，请稍后重试")
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct {
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	c := configGet()
	type svcInfo struct {
		unit, port string
		enabled    bool
		protos     []string
	}
	info := svcInfo{}
	var landingForProbe *LandingService
	var serviceForProbe *ProxyService
	isSS2022Target := false
	caddyActive := needCaddy(c)
	switch b.Target {
	case "ss":
		info = svcInfo{"sing-box", strconv.Itoa(c.SSPort), c.SvcSSEnabled == "true", []string{"tcp", "udp"}}
		isSS2022Target = strings.HasPrefix(c.SSMethod, "2022-")
		if s, ok := findServiceByID(c, "ss"); ok {
			serviceForProbe = &s
		}
	case "anytls":
		info = svcInfo{"sing-box", strconv.Itoa(c.AnyTLSPort), c.SvcAnyTLSEnabled == "true", []string{"tcp"}}
		if s, ok := findServiceByID(c, "anytls"); ok {
			serviceForProbe = &s
		}
	case "socks":
		info = svcInfo{"sing-box", strconv.Itoa(c.SocksPort), c.SvcSocksEnabled == "true", []string{"tcp", "udp"}}
		if s, ok := findServiceByID(c, "socks"); ok {
			serviceForProbe = &s
		}
	case "naive":
		info = svcInfo{"caddy", strconv.Itoa(c.NaivePort), c.SvcNaiveEnabled == "true", []string{"tcp", "udp"}}
	case "panel":
		info = svcInfo{"ansgo-panel", strconv.Itoa(c.PanelPort), true, []string{"tcp"}}
	case "caddy":
		port := "443"
		if c.CaddyEnable != "true" {
			var chosen ProxyService
			hasChosen := false
			for _, s := range effectiveServices(c) {
				if s.Enabled && s.Type == "naive" && validPort(s.Port) {
					if !hasChosen || s.ID == "naive" || (chosen.ID != "naive" && stableIDLess(s.ID, chosen.ID)) {
						chosen = s
						hasChosen = true
					}
				}
			}
			if hasChosen {
				port = strconv.Itoa(chosen.Port)
			}
		}
		info = svcInfo{"caddy", port, caddyActive, []string{"tcp", "udp"}}
	case "anytls2":
		// v1.5.26 兼容：旧前端书签可能仍用 anytls2，按稳定 ID 映射主落地，避免展示排序影响旧接口
		if L, ok := legacyPrimaryLanding(c.Landings); ok {
			landingForProbe = &L
			info = svcInfo{"sing-box", strconv.Itoa(L.Port), L.Enabled, []string{"tcp"}}
		} else {
			info = svcInfo{"sing-box", "0", false, []string{"tcp"}}
		}
	default:
		if strings.HasPrefix(b.Target, "svc-") {
			sid := strings.TrimPrefix(b.Target, "svc-")
			svc, ok := findServiceByID(c, sid)
			if !ok {
				jerr(w, 400, "未找到代理服务: "+sid)
				return
			}
			serviceForProbe = &svc
			info = svcInfo{serviceUnit(svc.Type), strconv.Itoa(svc.Port), svc.Enabled, serviceProtocols(svc.Type)}
			if svc.Type == "ss" && strings.HasPrefix(ssMethodOrDefault(svc.Method), "2022-") {
				isSS2022Target = true
			}
		} else if strings.HasPrefix(b.Target, "landing-") {
			lid := strings.TrimPrefix(b.Target, "landing-")
			var L *LandingService
			for i := range c.Landings {
				if c.Landings[i].ID == lid {
					L = &c.Landings[i]
					break
				}
			}
			if L == nil {
				jerr(w, 400, "未找到落地服务: "+lid)
				return
			}
			landingForProbe = L
			info = svcInfo{"sing-box", strconv.Itoa(L.Port), L.Enabled, []string{"tcp"}}
		} else {
			jerr(w, 400, "target 必须为 ss/anytls/socks/naive/panel/caddy/svc-<id>/landing-<id>")
			return
		}
	}
	var serviceTimeDiag *timeDiag
	if isSS2022Target {
		serviceTimeDiag = currentTimeDiag()
	}
	active := svcActive(info.unit)
	portListening := "no"
	if pNum, err := strconv.Atoi(info.port); err == nil && pNum > 0 {
		if isTCPPortListening(pNum) {
			portListening = "yes"
		}
	}
	tcpConnect := "no"
	tcpMs := int64(0)
	if portListening == "yes" {
		start := time.Now()
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+info.port, time.Second)
		tcpMs = time.Since(start).Milliseconds()
		if err == nil {
			conn.Close()
			tcpConnect = "yes"
		}
	}
	landingProbe := landingRemoteProbeDetail{Status: "skip"}
	var landingNodes []landingNodeProbeResult
	var landingFailover *failoverState
	if landingForProbe != nil {
		if info.enabled && active == "active" && portListening == "yes" && tcpConnect == "yes" {
			if landingForProbe.RemoteEnabled {
				landingNodes, landingFailover = probeLandingAllEndpoints(r.Context(), c, *landingForProbe, 4*time.Second, true)
			} else {
				landingFailover = failoverMgr.Snapshot(c, *landingForProbe)
			}
		} else if !info.enabled && landingForProbe.RemoteEnabled {
			// 纯出口落地节点（无独立入站）：直接检测其远端出口连通性
			landingNodes, _ = probeLandingAllEndpoints(r.Context(), c, *landingForProbe, 4*time.Second, false)
		} else {
			landingFailover = failoverMgr.Snapshot(c, *landingForProbe)
		}
	} else if serviceForProbe != nil && serviceForProbe.Type != "naive" && serviceForProbe.LandingID != "" {
		if info.enabled && active == "active" && portListening == "yes" && tcpConnect == "yes" {
			landingNodes, landingFailover = probeServiceAllEndpoints(r.Context(), c, *serviceForProbe, 4*time.Second, true)
		} else {
			landingFailover = failoverMgr.SnapshotForService(c, *serviceForProbe)
		}
	}
	if len(landingNodes) > 0 {
		p0 := landingNodes[0]
		landingProbe = landingRemoteProbeDetail{
			Status:   p0.Status,
			Protocol: p0.Protocol,
			Addr:     p0.Addr,
			MS:       p0.MS,
			Reason:   p0.Reason,
			Time:     p0.Time,
		}
		if landingProbe.Time == nil {
			for _, nd := range landingNodes {
				if nd.Time != nil {
					landingProbe.Time = nd.Time
					break
				}
			}
		}
	}
	landingRemote := landingProbe.Status
	landingRemoteMs := landingProbe.MS
	landingRemoteAddr := landingProbe.Addr
	summary := "正常"
	if !info.enabled {
		if landingForProbe != nil && landingForProbe.RemoteEnabled && len(landingNodes) > 0 {
			summary = summarizeLandingEndpoints(landingNodes, landingFailover)
		} else if landingForProbe != nil {
			summary = "落地节点未启用远端出口"
		} else {
			summary = "服务未启用（请先在服务管理页安装）"
		}
	} else if active != "active" {
		summary = info.unit + " 服务未运行（systemctl 状态: " + active + "）"
	} else if portListening != "yes" {
		summary = "端口 " + info.port + " 未监听（检查服务日志）"
	} else if tcpConnect != "yes" {
		summary = "端口监听但 TCP 握手失败（防火墙或服务异常）"
	} else if len(landingNodes) > 0 {
		summary = summarizeLandingEndpoints(landingNodes, landingFailover)
	} else if isSS2022Target && serviceTimeDiag != nil && serviceTimeDiag.NTPSynchronized == "no" {
		summary = "端口/TCP 正常；但 Shadowsocks 2022 依赖系统时间/NTP，当前显示未同步，如无法使用请先同步服务器时间"
	}
	var fwHealth *fwPortHealth
	if pNum, err := strconv.Atoi(info.port); err == nil && validPort(pNum) {
		fwHealth = checkPortFirewallHealth(c, pNum, info.protos)
	}
	if info.enabled && active == "active" && portListening == "yes" && tcpConnect == "yes" && fwHealth != nil && (fwHealth.Allowed == "no" || fwHealth.Allowed == "partial") {
		miss := strings.ToUpper(strings.Join(fwHealth.Missing, "/"))
		if summary == "正常" {
			summary = fmt.Sprintf("本机端口正常，但防火墙(%s)尚未放行 %s/%s，可在「系统维护 → 防火墙管理」一键同步", fwHealth.Backend, info.port, miss)
		} else {
			summary += fmt.Sprintf("；另检测到防火墙(%s)未放行 %s/%s", fwHealth.Backend, info.port, miss)
		}
	}
	timeForResp := landingProbe.Time
	if timeForResp == nil {
		timeForResp = serviceTimeDiag
	}
	pureOutbound := landingForProbe != nil && !info.enabled && !validPort(landingForProbe.Port)
	resp := map[string]any{"ok": true, "target": b.Target, "unit": info.unit, "enabled": info.enabled, "active": active, "port": info.port, "port_listening": portListening, "tcp_connect": tcpConnect, "tcp_ms": tcpMs, "pure_outbound": pureOutbound, "landing_remote": landingRemote, "landing_remote_ms": landingRemoteMs, "landing_remote_addr": landingRemoteAddr, "landing_remote_protocol": landingProbe.Protocol, "landing_remote_reason": landingProbe.Reason, "time_diag": timeForResp, "summary": summary}
	if fwHealth != nil {
		resp["firewall"] = fwHealth
	}
	if len(landingNodes) > 0 {
		resp["landing_nodes"] = landingNodes
	}
	if landingFailover != nil {
		resp["failover_state"] = landingFailover
	}
	jwrite(w, 200, resp)
}

// landingProbeHandler 对落地草稿（新建或编辑中的未保存表单）无副作用地并发检测主节点和全部备用节点。
// POST {id?, name?, remote_enabled, remote_type, remote_ss?, remote_socks?, failover_remotes?, failover_id?}
func landingProbeHandler(w http.ResponseWriter, r *http.Request) {
	select {
	case healthSlots <- struct{}{}:
		defer func() { <-healthSlots }()
	default:
		jerr(w, 429, "健康检测进行中，请稍后重试")
		return
	}
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var p landingPatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	c := configGet()
	migrateLandings(&c)
	draft := LandingService{ID: "draft", Name: "主远端", Enabled: true, Port: 23461, RemoteType: "ss"}
	if p.ID != "" {
		for _, existing := range c.Landings {
			if existing.ID == p.ID {
				draft = existing
				break
			}
		}
	}
	// 仅覆盖远端及故障转移相关字段，不强制要求草稿已填好名称/入站端口或已保存。
	normalizeLanding(&draft)
	if p.Name != nil && strings.TrimSpace(*p.Name) != "" {
		draft.Name = strings.TrimSpace(*p.Name)
	}
	if p.RemoteEnabled != nil {
		draft.RemoteEnabled = *p.RemoteEnabled
	}
	if p.RemoteType != nil {
		draft.RemoteType = strings.ToLower(strings.TrimSpace(*p.RemoteType))
	}
	if p.FailoverIDs != nil {
		draft.FailoverIDs = normalizeFailoverIDs(*p.FailoverIDs)
		draft.FailoverID = ""
	} else if p.FailoverID != nil {
		fid := strings.TrimSpace(*p.FailoverID)
		if fid == "" {
			draft.FailoverIDs = nil
		} else {
			draft.FailoverIDs = []string{fid}
		}
		draft.FailoverID = ""
	}
	draft.FailoverRemotes = nil
	if p.SS != nil {
		if p.SS.Host != nil {
			draft.RemoteSS.Host = *p.SS.Host
		}
		if p.SS.Port != nil {
			draft.RemoteSS.Port = *p.SS.Port
		}
		if p.SS.Method != nil {
			draft.RemoteSS.Method = *p.SS.Method
		}
		if p.SS.Password != nil {
			draft.RemoteSS.Password = *p.SS.Password
		}
	}
	if p.Socks != nil {
		if p.Socks.Host != nil {
			draft.RemoteSocks.Host = *p.Socks.Host
		}
		if p.Socks.Port != nil {
			draft.RemoteSocks.Port = *p.Socks.Port
		}
		if p.Socks.User != nil {
			draft.RemoteSocks.User = *p.Socks.User
		}
		if p.Socks.Password != nil {
			draft.RemoteSocks.Password = *p.Socks.Password
		}
	}
	if draft.RemoteType == "socks" {
		if p.Host != nil {
			draft.RemoteSocks.Host = *p.Host
		}
		if p.RemotePort != nil {
			draft.RemoteSocks.Port = *p.RemotePort
		}
		if p.User != nil {
			draft.RemoteSocks.User = *p.User
		}
		if p.RemotePassword != nil {
			draft.RemoteSocks.Password = *p.RemotePassword
		}
	} else {
		if p.Host != nil {
			draft.RemoteSS.Host = *p.Host
		}
		if p.RemotePort != nil {
			draft.RemoteSS.Port = *p.RemotePort
		}
		if p.Method != nil {
			draft.RemoteSS.Method = *p.Method
		}
		if p.RemotePassword != nil {
			draft.RemoteSS.Password = *p.RemotePassword
		}
	}
	normalizeLanding(&draft)
	if draft.RemoteType != "ss" && draft.RemoteType != "socks" {
		jerr(w, 400, "remote_type 必须为 ss 或 socks")
		return
	}
	if len(effectiveFailoverIDs(draft)) > maxFailoverIDs {
		jerr(w, 400, fmt.Sprintf("每个落地最多选择 %d 个兜底节点", maxFailoverIDs))
		return
	}
	if !draft.RemoteEnabled {
		jwrite(w, 200, map[string]any{
			"ok":             true,
			"remote_enabled": false,
			"nodes":          []landingNodeProbeResult{},
			"summary":        "当前为 direct 直连模式，无需检测远端出口",
		})
		return
	}
	// 草稿预检测不触发运行中故障转移状态机变更
	draftForProbe := draft
	nodes, _ := probeLandingAllEndpoints(r.Context(), c, draftForProbe, 4*time.Second, false)
	var timeForResp *timeDiag
	for _, nd := range nodes {
		if nd.Time != nil {
			timeForResp = nd.Time
			break
		}
	}
	allOK := len(nodes) > 0
	for _, nd := range nodes {
		if nd.Status != "yes" {
			allOK = false
			break
		}
	}
	jwrite(w, 200, map[string]any{
		"ok":             true,
		"remote_enabled": true,
		"all_ok":         allOK,
		"nodes":          nodes,
		"time_diag":      timeForResp,
		"summary":        summarizeLandingEndpoints(nodes, nil),
	})
}

// repairHandler 一键修复代理服务配置（v1.5.24）。
// 解决场景：NaiveProxy「反代正常但代理不能用」——通常因 secrets.env 与 Caddyfile
// 不同步（旧版 keyHandler 异步写 secrets 再 genconf，中途失败留下不一致）+
// probe_resistance 认证失败静默走伪装，极具迷惑性。
// 动作：重新从 secrets.env 生成对应服务配置（caddy/sing-box/all）+ 重启 + 验证 active。
// POST {target: caddy|sing-box|all}  默认 all。
func repairHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct{ Target string }
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	target := strings.TrimSpace(b.Target)
	if target == "" {
		target = "all"
	}
	if target != "caddy" && target != "sing-box" && target != "all" {
		jerr(w, 400, "target 必须为 caddy|sing-box|all")
		return
	}
	results := map[string]any{}
	anyErr := false
	targets := []string{target}
	if target == "all" {
		targets = []string{"caddy", "sing-box"}
	}
	for _, t := range targets {
		active, err := genconfRestartVerify(t)
		if err != nil {
			anyErr = true
			results[t] = map[string]any{"ok": false, "active": active, "error": err.Error()}
		} else {
			results[t] = map[string]any{"ok": true, "active": active}
		}
	}
	if anyErr {
		jwrite(w, 500, map[string]any{"ok": false, "results": results, "hint": "部分服务修复失败，查看上方 error。可在服务器 SSH 执行 " + adminCmdHint("restart all") + " 兜底。"})
		return
	}
	jwrite(w, 200, map[string]any{"ok": true, "results": results, "msg": "配置已从 secrets.env 重新生成并重启验证，secrets↔配置已同步。请用节点信息页的最新凭证配置客户端。"})
}

// ===================== 辅助 =====================

func svcOfLog(t string) string {
	switch t {
	case "ss", "anytls", "socks", "sing-box":
		return "sing-box"
	case "naive", "caddy":
		return "caddy"
	case "panel", "ansgo-panel":
		return "ansgo-panel"
	}
	return "ansgo-panel"
}

func systemctl(action, svc string) error {
	if action == "restart" || action == "start" {
		// 显式操作先清除启动限速；systemd 自动重启仍受 unit 的限速保护。
		_ = command("systemctl", "reset-failed", svc).Run()
	}
	return command("systemctl", action, svc).Run()
}

// svcActive 返回 systemctl is-active 的真实状态文本。
// 关键：systemctl is-active 对 inactive/failed/activating 都返回非0退出码，
// 但 stdout 仍输出正确的状态字符串。早期版本因 err!=nil 丢弃 stdout 直接返回
// "unknown"，把 caddy 重启循环中的 "activating"、未启动的 "inactive"、崩溃的
// "failed" 全部归为 unknown，丢失诊断信息、误导排查（v1.5.14 修复）。
// 仅当 stdout 为空（极少见，如 unit 不存在）才回退 unknown。
func svcActive(svc string) string {
	out, err := command("systemctl", "is-active", svc).Output()
	s := strings.TrimSpace(string(out))
	if s == "" {
		if err != nil {
			return "unknown"
		}
		return "unknown"
	}
	return s
}

func validPort(p int) bool { return p > 0 && p < 65536 }

// portConflicts 检查所有本机监听端口是否有重复。
// v1.5.29：caddy / sing-box / 面板虽是独立进程，但在裸金属与 Docker host 网络下
// 处于同一网络命名空间，跨进程同端口同样会 bind: address already in use。
// 旧版只检查「同进程内部」冲突，漏掉 naive(caddy) 与 landing(sing-box) 同端口，
// 导致 caddy 进入 activating/restart loop。
// 返回冲突描述，空串表示无冲突。
func portConflicts(c Config) string {
	ports := map[int][]string{}
	add := func(port int, name string) {
		if port > 0 {
			ports[port] = append(ports[port], name)
		}
	}
	if c.PanelPort > 0 {
		add(c.PanelPort, "panel")
	}
	if c.CaddyEnable == "true" {
		add(443, ":443 伪装站")
		add(80, ":80 跳转")
	}
	for _, s := range effectiveServices(c) {
		if !s.Enabled {
			continue
		}
		label := fmt.Sprintf("%s(%s)", s.Type, serviceUnit(s.Type))
		if !isDefaultServiceID(s.ID) {
			label = fmt.Sprintf("svc-%s(%s)(%s)", s.ID, s.Name, serviceUnit(s.Type))
		}
		add(s.Port, label)
	}
	// v1.5.26: 多落地服务端口（每个启用落地的 anytls 端口）
	for _, L := range c.Landings {
		if L.Enabled {
			add(L.Port, "landing-"+L.ID+"("+L.Name+")(sing-box)")
		}
	}
	if hasActiveFailover(c) {
		add(effectiveSingBoxAPIPort(c), "sing-box-api(127.0.0.1)")
	}
	var errs []string
	for port, names := range ports {
		if len(names) > 1 {
			errs = append(errs, fmt.Sprintf("端口 %d 被 %s 同时占用（同一主机网络命名空间内不能重复监听）", port, strings.Join(names, "+")))
		}
	}
	return strings.Join(errs, "; ")
}
func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ---- bcrypt 包装（避免在多处 import bcrypt）----
func bcryptHash(plain string) (string, error) {
	return genBcrypt(plain)
}
func bcryptOK(hash, plain string) bool {
	return cmpBcrypt(hash, plain)
}

// ---- 密钥读取 ----
type secretData struct {
	SSMethod, SSKey, AnyTLSPass, AnyTLSUUID, SocksUser, SocksPass, NaiveUser, NaivePass string
}

// secrets.env 是字面 KEY=value；仅兼容历史成对包裹的引号，不做 shell 展开。
func secretValue(v string) string {
	if len(v) >= 2 && v[0] == v[len(v)-1] && (v[0] == '\'' || v[0] == '"') {
		return v[1 : len(v)-1]
	}
	return v
}

func secretsFromMap(m map[string]string) secretData {
	s := secretData{
		SSMethod:   m["SS_METHOD"],
		SSKey:      m["SS_KEY"],
		AnyTLSPass: m["ANYTLS_PASS"],
		AnyTLSUUID: m["ANYTLS_UUID"],
		SocksUser:  m["SOCKS_USER"],
		SocksPass:  m["SOCKS_PASS"],
		NaiveUser:  m["NAIVE_USER"],
		NaivePass:  m["NAIVE_PASS"],
	}
	if s.SSMethod == "" {
		s.SSMethod = "2022-blake3-aes-128-gcm"
	}
	return s
}

func readSecrets() secretData {
	return secretsFromMap(readAllSecretsMap())
}

// readLandingSecrets 读取单个落地服务的 anytls 凭证（v1.5.26）。
// secrets.env 里存为 LANDING_<id>_PASS / LANDING_<id>_UUID。
// 返回 (pass, uuid, found)；found=false 表示凭证尚未生成。
func readLandingSecrets(id string) (pass, uuid string, found bool) {
	m := readAllSecretsMap()
	pass = m["LANDING_"+id+"_PASS"]
	uuid = m["LANDING_"+id+"_UUID"]
	found = pass != "" && uuid != ""
	return
}

// enabledLandings 返回启用的落地服务列表（v1.5.26）。
func enabledLandings(c Config) []LandingService {
	var out []LandingService
	for _, L := range c.Landings {
		if L.Enabled {
			out = append(out, L)
		}
	}
	return out
}

func buildURIs(c Config, s secretData) map[string]string {
	return buildURIsFromMap(c, s, readAllSecretsMap())
}

func buildURIsFromMap(c Config, s secretData, secMap map[string]string) map[string]string {
	u := map[string]string{}
	// 连接主机：优先连接 IP（IPv6 需加 [] 括号），解析不出回退域名。
	// SNI 参数始终保留域名（证书按域名签发）；NaiveProxy 整体保留域名
	//（其伪装/TLS 链路与域名强绑定，不参与 IP 直连）。
	host := bracketIPv6Host(nodeConnectHost(c))
	if s.SSKey != "" {
		ui := base64.RawURLEncoding.EncodeToString([]byte(c.SSMethod + ":" + s.SSKey))
		u["ss"] = fmt.Sprintf("ss://%s@%s:%d#%s", ui, host, c.SSPort, nodeFragment(c, "SS"))
	}
	if s.AnyTLSPass != "" {
		u["anytls"] = fmt.Sprintf("anytls://%s@%s:%d/?sni=%s#%s", url.User(s.AnyTLSPass).String(), host, c.AnyTLSPort, c.Domain, nodeFragment(c, "AT"))
	}
	if s.SocksUser != "" {
		u["socks"] = fmt.Sprintf("socks5://%s:%s@%s:%d#%s", url.QueryEscape(s.SocksUser), url.QueryEscape(s.SocksPass), host, c.SocksPort, nodeFragment(c, "SK"))
	}
	if s.NaiveUser != "" {
		u["naive"] = fmt.Sprintf("naive+https://%s:%s@%s:%d#%s", url.QueryEscape(s.NaiveUser), url.QueryEscape(s.NaivePass), c.Domain, c.NaivePort, nodeFragment(c, "NV"))
	}
	for _, svc := range effectiveServices(c) {
		if uri := buildServiceURI(c, svc, readServiceCredsFromMap(svc, secMap), host); uri != "" {
			u["svc-"+svc.ID] = uri
		}
	}
	// v1.5.26: 多落地服务 URI（key=landing-<id>）
	for _, L := range c.Landings {
		if !L.Enabled || L.Port == 0 {
			continue
		}
		pass := secMap["LANDING_"+L.ID+"_PASS"]
		uuid := secMap["LANDING_"+L.ID+"_UUID"]
		if pass == "" || uuid == "" {
			continue
		}
		// 名称做 URL fragment 安全处理（# 后的字符），去掉空白
		name := sanitizeLandingName(L.Name)
		if name == "unnamed" && L.ID != "" {
			name = L.ID
		}
		frag := nodeFragment(c, "LD-"+name)
		u["landing-"+L.ID] = fmt.Sprintf("anytls://%s@%s:%d/?sni=%s#%s", url.User(pass).String(), host, L.Port, c.Domain, frag)
	}
	return u
}

// sanitizeLandingName 把落地服务名称里的空白/特殊字符替换，用于 URL fragment 安全。
func sanitizeLandingName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "unnamed"
	}
	var b strings.Builder
	for _, r := range name {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '#' || r == '?' || r == '/' {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isTCPPortListening 优先直接解析 /proc/net/tcp{,6} 中的 TCP_LISTEN (0A) 记录，
// 零子进程开销；仅当 procfs 不可读时（如非 Linux 环境）回退 ss -tln。
func isTCPPortListening(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	wantHex := fmt.Sprintf(":%04X", port)
	readAny := false
	for _, p := range procNetTCPPaths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		readAny = true
		sc := bufio.NewScanner(f)
		sc.Scan() // 跳过表头
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) >= 4 && fields[3] == "0A" && strings.HasSuffix(strings.ToUpper(fields[1]), wantHex) {
				f.Close()
				return true
			}
		}
		f.Close()
	}
	if readAny {
		return false
	}
	portStr := strconv.Itoa(port)
	out, _ := command("sh", "-c", "ss -tln 2>/dev/null | awk 'NR>1{print $4}'").Output()
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), ":"+portStr) {
			return true
		}
	}
	return false
}

// ---- 系统指标 ----
var (
	procMemInfoPath = "/proc/meminfo"
	cgroupV2MaxPath = "/sys/fs/cgroup/memory.max"
	cgroupV2CurPath = "/sys/fs/cgroup/memory.current"
	cgroupV1LimPath = "/sys/fs/cgroup/memory/memory.limit_in_bytes"
	cgroupV1UsePath = "/sys/fs/cgroup/memory/memory.usage_in_bytes"
	procNetTCPPaths = []string{"/proc/net/tcp", "/proc/net/tcp6"}
)

func readCgroupPairKB(limitPath, usagePath string, hostTotalKB int64) (totalKB, usedKB int64, ok bool) {
	limRaw, err := os.ReadFile(limitPath)
	if err != nil {
		return 0, 0, false
	}
	limStr := strings.TrimSpace(string(limRaw))
	if limStr == "" || limStr == "max" {
		return 0, 0, false
	}
	limBytes, err := strconv.ParseInt(limStr, 10, 64)
	if err != nil || limBytes <= 0 || limBytes >= (1<<60) {
		return 0, 0, false
	}
	totalKB = limBytes / 1024
	if totalKB <= 0 || (hostTotalKB > 0 && totalKB >= hostTotalKB) {
		return 0, 0, false
	}
	useRaw, err := os.ReadFile(usagePath)
	if err != nil {
		return 0, 0, false
	}
	useBytes, err := strconv.ParseInt(strings.TrimSpace(string(useRaw)), 10, 64)
	if err != nil || useBytes < 0 {
		return 0, 0, false
	}
	usedKB = useBytes / 1024
	if usedKB > totalKB {
		usedKB = totalKB
	}
	return totalKB, usedKB, true
}

func memInfo() map[string]int64 {
	m := map[string]int64{}
	if f, err := os.Open(procMemInfoPath); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var k string
			var v int64
			fmt.Sscanf(sc.Text(), "%s %d", &k, &v)
			switch k {
			case "MemTotal:":
				m["total"] = v
			case "MemAvailable:":
				m["avail"] = v
			}
		}
		f.Close()
		m["used"] = m["total"] - m["avail"]
	}
	if isDockerMode() {
		hostTotal := m["total"]
		if cgTotal, cgUsed, ok := readCgroupPairKB(cgroupV2MaxPath, cgroupV2CurPath, hostTotal); ok {
			m["total"] = cgTotal
			m["used"] = cgUsed
			m["avail"] = cgTotal - cgUsed
		} else if cgTotal, cgUsed, ok := readCgroupPairKB(cgroupV1LimPath, cgroupV1UsePath, hostTotal); ok {
			m["total"] = cgTotal
			m["used"] = cgUsed
			m["avail"] = cgTotal - cgUsed
		}
	}
	return m
}

func loadAvg() []float64 {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	p := strings.Fields(string(data))
	out := []float64{}
	for i := 0; i < 3 && i < len(p); i++ {
		if f, err := strconv.ParseFloat(p[i], 64); err == nil {
			out = append(out, f)
		}
	}
	return out
}

func uptimeHours() float64 {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	p := strings.Fields(string(data))
	if len(p) > 0 {
		if f, err := strconv.ParseFloat(p[0], 64); err == nil {
			return f / 3600.0
		}
	}
	return 0
}

// 统计 ESTABLISHED 的 TCP 连接数（/proc/net/tcp + /proc/net/tcp6 状态 01）
func tcpEstabCount() int {
	n := 0
	for _, path := range procNetTCPPaths {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		first := true
		for sc.Scan() {
			if first {
				first = false
				continue
			}
			fields := strings.Fields(sc.Text())
			if len(fields) >= 4 && fields[3] == "01" {
				n++
			}
		}
		f.Close()
	}
	return n
}

// certInfo 解析指定证书文件（完整路径，非目录）返回到期等信息。
// 调用方需先用 certPaths(c) 取得 fullchain 完整路径再传入。
func certInfo(certFile string) map[string]any {
	info := map[string]any{}
	data, err := os.ReadFile(certFile)
	if err != nil {
		info["error"] = err.Error()
		return info
	}
	var cert0 *x509.Certificate
	rest := data
	for {
		block, r := pem.Decode(rest)
		if block == nil {
			break
		}
		rest = r
		if block.Type == "CERTIFICATE" {
			c, err := x509.ParseCertificate(block.Bytes)
			if err == nil {
				cert0 = c
				break
			}
		}
	}
	if cert0 == nil {
		info["error"] = "无法解析证书"
		return info
	}
	days := int(time.Until(cert0.NotAfter).Hours() / 24)
	info["subject"] = cert0.Subject.CommonName
	info["issuer"] = cert0.Issuer.CommonName
	info["issuer_org"] = strings.Join(cert0.Issuer.Organization, ", ")
	info["not_before"] = cert0.NotBefore.Format("2006-01-02")
	info["not_after"] = cert0.NotAfter.Format("2006-01-02")
	info["days_left"] = days
	return info
}

// validateCertPairFiles 校验目标证书与私钥不仅匹配，且叶证书当前处于有效期内（未过期、未提前生效）。
func validateCertPairFiles(certFile, keyFile string) error {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("目标证书尚未就绪或私钥不匹配: %w", err)
	}
	if len(pair.Certificate) == 0 {
		return errors.New("目标证书文件不包含有效 X.509 证书")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return fmt.Errorf("解析证书失败: %w", err)
	}
	now := time.Now()
	if now.After(leaf.NotAfter) {
		return fmt.Errorf("目标证书已于 %s 过期，请先续期后再切换", leaf.NotAfter.Format("2006-01-02"))
	}
	if now.Before(leaf.NotBefore) {
		return fmt.Errorf("目标证书尚未生效（生效时间 %s）", leaf.NotBefore.Format("2006-01-02"))
	}
	return nil
}
func certInfoFull(c Config) map[string]any {
	fullchain, _ := certPaths(c)
	return certInfo(fullchain)
}

// ===================== 多落地服务 CRUD（v1.5.26）=====================
// 替代旧的单个硬编码 AnyTLS-2（landingHandler 远端 SS + group2Handler 启用）。
// 现在每个落地服务 = 一个 anytls 入站 + 可选一个远端出站（SS/SOCKS5）。
// 所有写操作走同步事务（v1.5.24 教训）：genconf → restart → verify active，
// 任一步失败立即报错，绝不 fire-and-forget。

// landingToMap 把一个 LandingService 转成 API 响应用的 map（含从 secrets 读出的 password/uuid）。
func landingToMap(L LandingService) map[string]any {
	return landingToMapForConfig(configGet(), L)
}

func landingToMapForConfig(c Config, L LandingService) map[string]any {
	return landingToMapForConfigWithSecrets(c, L, readAllSecretsMap(), svcActive("sing-box") == "active")
}

func landingToMapForConfigWithSecrets(c Config, L LandingService, secMap map[string]string, sbActive bool) map[string]any {
	normalizeLanding(&L)
	pass := secMap["LANDING_"+L.ID+"_PASS"]
	uuid := secMap["LANDING_"+L.ID+"_UUID"]
	found := pass != "" && uuid != ""
	// v1.5.35: remote_via 给前端一个明确的「出口方式」描述，避免「填了字段但开关没开」时
	// 卡片看起来配置齐全实则走 direct 的迷惑。
	remoteVia := "direct"
	if L.RemoteEnabled {
		if L.RemoteType == "socks" {
			remoteVia = "socks5-landing"
		} else {
			remoteVia = "ss-landing"
		}
	}
	failoverIDs := effectiveFailoverIDs(L)
	if failoverIDs == nil {
		failoverIDs = []string{}
	}
	firstFailover := ""
	if len(failoverIDs) > 0 {
		firstFailover = failoverIDs[0]
	}
	connHost := nodeConnectHost(c)
	uri := ""
	if pass != "" && validPort(L.Port) {
		frag := nodeFragment(c, "Landing-"+L.Name)
		uri = fmt.Sprintf("anytls://%s@%s:%d/?sni=%s#%s", url.User(pass).String(), bracketIPv6Host(connHost), L.Port, c.Domain, frag)
	}
	active := "inactive"
	if L.Enabled && sbActive {
		active = "active"
	}
	out := map[string]any{
		"id":              L.ID,
		"name":            L.Name,
		"enabled":         L.Enabled,
		"active":          active,
		"port":            L.Port,
		"host":            connHost,
		"sni":             c.Domain,
		"uri":             uri,
		"has_keys":        found,
		"password":        pass,
		"uuid":            uuid,
		"remote_enabled":  L.RemoteEnabled,
		"remote_type":     L.RemoteType,
		"remote_ss":       L.RemoteSS,
		"remote_socks":    L.RemoteSocks,
		"remote_host":     L.RemoteHost,
		"remote_port":     L.RemotePort,
		"remote_method":   L.RemoteMethod,
		"remote_password": L.RemotePassword,
		"remote_user":     L.RemoteUser,
		"remote_via":      remoteVia,
		"failover_ids":    failoverIDs,
		"failover_id":     firstFailover,
		"used_by":         landingUsedByServices(c, L.ID),
	}
	if chain := resolveLandingFailoverChain(c, L); len(chain) >= 2 {
		out["failover_chain"] = chain
		out["failover_state"] = failoverMgr.Snapshot(c, L)
	}
	return out
}

// removeSecretsByPrefix 删除 secrets.env 里所有以指定前缀开头的 key 行（如 LANDING_1_）。
// 用于删除落地服务时清理孤儿凭证。
func removeSecretsByPrefix(prefix string) error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	data, err := os.ReadFile(secretsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			lines = append(lines, line)
			continue
		}
		kv := strings.SplitN(trimmed, "=", 2)
		if len(kv) == 2 && strings.HasPrefix(strings.TrimSpace(kv[0]), prefix) {
			continue // 跳过该行（删除）
		}
		lines = append(lines, line)
	}
	out := strings.Join(lines, "\n")
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return atomicWrite(secretsPath, []byte(out))
}

// ===================== 旧落地 API 兼容（v1.5.26 deprecated）=====================
// 旧 api/landing（远端 SS）和 api/group2（启用）路由保留注册：
//   - GET  返回迁移提示 + 当前 landings[0] 状态（不报错，避免旧书签 404）
//   - POST 返回 410 Gone，引导用新 api/landings*
// 新前端不调旧路由，仅为兼容老浏览器缓存/书签。

// legacyPrimaryLanding 按稳定 ID 选出旧兼容接口（anytls2 / api/landing / api/group2）的目标落地，
// 优先已启用入站，其次最小稳定 ID，不随前端自定义展示排序漂移。
func legacyPrimaryLanding(landings []LandingService) (LandingService, bool) {
	var bestEnabled LandingService
	hasEnabled := false
	var bestAny LandingService
	hasAny := false
	for _, l := range landings {
		if !hasAny || stableIDLess(l.ID, bestAny.ID) {
			bestAny = l
			hasAny = true
		}
		if l.Enabled && (!hasEnabled || stableIDLess(l.ID, bestEnabled.ID)) {
			bestEnabled = l
			hasEnabled = true
		}
	}
	if hasEnabled {
		return bestEnabled, true
	}
	return bestAny, hasAny
}

func landingHandler(w http.ResponseWriter, r *http.Request) {
	c := configGet()
	if r.Method == "GET" {
		L0 := map[string]any{"enabled": false, "host": "", "port": 0, "method": "2022-blake3-aes-128-gcm", "password": ""}
		if L, ok := legacyPrimaryLanding(c.Landings); ok {
			L0 = map[string]any{
				"enabled":  L.RemoteEnabled && L.RemoteType == "ss",
				"host":     L.RemoteHost,
				"port":     L.RemotePort,
				"method":   L.RemoteMethod,
				"password": L.RemotePassword,
			}
		}
		jwrite(w, 200, L0)
		return
	}
	jwrite(w, 410, map[string]any{
		"ok":         false,
		"error":      "此接口已弃用（v1.5.26），请刷新页面使用新的「落地服务」页管理",
		"deprecated": true,
	})
}

func group2Handler(w http.ResponseWriter, r *http.Request) {
	c := configGet()
	if r.Method == "GET" {
		enabled := false
		port := 0
		hasKeys := false
		landingOn := false
		if L, ok := legacyPrimaryLanding(c.Landings); ok {
			enabled = L.Enabled
			port = L.Port
			_, _, hasKeys = readLandingSecrets(L.ID)
			landingOn = L.RemoteEnabled
		}
		jwrite(w, 200, map[string]any{"enabled": enabled, "anytls2_port": port, "has_keys": hasKeys, "landing_on": landingOn})
		return
	}
	jwrite(w, 410, map[string]any{
		"ok":         false,
		"error":      "此接口已弃用（v1.5.26），请刷新页面使用新的「落地服务」页管理",
		"deprecated": true,
	})
}

// ===================== 服务安装/卸载（面板内按需）=====================

// svcInstallHandler 处理单个代理服务的安装/卸载
// POST {service: ss|anytls|naive, action: install|uninstall}
// 安装：写开关=true + genconf + 若 sing-box/caddy 未运行则 enable+start
// 卸载：写开关=false + genconf + 若对应进程无其他启用服务则 stop+disable
func svcInstallHandler(w http.ResponseWriter, r *http.Request) {
	configChangeMu.Lock()
	defer configChangeMu.Unlock()
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var b struct{ Service, Action string }
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	if b.Action != "install" && b.Action != "uninstall" {
		jerr(w, 400, "action 必须为 install/uninstall")
		return
	}
	c := configGet()
	original := cloneConfig(c)
	var confTarget, procName string
	switch b.Service {
	case "ss":
		c.SvcSSEnabled = boolStr(b.Action == "install")
		confTarget, procName = "sing-box", "sing-box"
	case "anytls":
		c.SvcAnyTLSEnabled = boolStr(b.Action == "install")
		confTarget, procName = "sing-box", "sing-box"
	case "socks":
		c.SvcSocksEnabled = boolStr(b.Action == "install")
		confTarget, procName = "sing-box", "sing-box"
	case "naive":
		c.SvcNaiveEnabled = boolStr(b.Action == "install")
		confTarget, procName = "caddy", "caddy"
	default:
		jerr(w, 400, "service 必须为 ss/anytls/socks/naive")
		return
	}
	syncLegacyChangeToServices(&c, b.Service)
	if msg := portConflicts(c); msg != "" {
		jerr(w, 400, "端口冲突: "+msg)
		return
	}
	if b.Action == "install" {
		if svc, ok := findServiceByID(c, b.Service); ok {
			if err := ensureServiceCredsPresent(svc); err != nil {
				jerr(w, 500, "初始化服务凭证失败: "+err.Error())
				return
			}
		}
	}
	if err := configSet(c); err != nil {
		jerr(w, 500, "保存配置失败: "+err.Error())
		return
	}
	if out, err := command(binGenConf, confTarget).CombinedOutput(); err != nil {
		_ = configSet(original)
		jerr(w, 500, "生成配置失败（已回滚服务开关，服务未重启）: "+string(out))
		return
	}
	needProc := false
	if procName == "sing-box" {
		needProc = needSingBox(c)
	} else if procName == "caddy" {
		needProc = needCaddy(c)
	}
	if b.Action == "install" || needProc {
		_ = command("systemctl", "enable", procName).Run()
		restartErr := systemctl("restart", procName)
		// v1.5.24：验证服务真的 active（旧版无脑返回 ok，caddy deactivating 时
		// 用户以为装好了实际没跑起来）。等待最多 4 秒确认状态。
		st := ""
		for i := 0; i < 8; i++ {
			st = svcActive(procName)
			if st == "active" {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if restartErr != nil || st != "active" {
			_ = configSet(original)
			_ = command(binGenConf, confTarget).Run()
			oldNeedProc := false
			if procName == "sing-box" {
				oldNeedProc = needSingBox(original)
			} else if procName == "caddy" {
				oldNeedProc = needCaddy(original)
			}
			if oldNeedProc {
				_ = systemctl("restart", procName)
			} else {
				_ = command("systemctl", "stop", procName).Run()
			}
			errMsg := fmt.Sprintf("%s 安装后未进入 active（当前状态 %s），可能配置错误或端口冲突", procName, st)
			if restartErr != nil {
				errMsg = fmt.Sprintf("重启 %s 失败: %v（当前状态 %s）", procName, restartErr, st)
			}
			jwrite(w, 500, map[string]any{
				"ok":      false,
				"service": b.Service,
				"error":   errMsg,
				"hint":    "已回滚服务开关并尝试恢复旧配置。查看日志：" + adminCmdHint("logs "+procName) + "。常见原因：NaiveProxy 凭证含特殊字符、端口冲突、证书路径错误。",
			})
			return
		}
	} else {
		_ = command("systemctl", "stop", procName).Run()
		_ = command("systemctl", "disable", procName).Run()
	}
	fwSync := syncFirewallForConfigChange(original, c)
	resp := map[string]any{"ok": true, "service": b.Service, "installed": b.Action == "install", "proc": procName, "proc_on": needProc || b.Action == "install"}
	if fwSync != nil {
		resp["firewall"] = fwSync
	}
	jwrite(w, 200, resp)
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
