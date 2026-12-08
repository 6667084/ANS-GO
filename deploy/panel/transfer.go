package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	configBundleFormat        = "ansgo-config-bundle"
	configBundleSchemaVersion = 1
	maxImportBodyBytes        = 2 * 1024 * 1024
)

type configBundleMeta struct {
	Domain     string `json:"domain,omitempty"`
	ServerIP   string `json:"server_ip,omitempty"`
	PanelTitle string `json:"panel_title,omitempty"`
	DeployMode string `json:"deploy_mode,omitempty"`
}

type exportedService struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Name        string   `json:"name"`
	Enabled     bool     `json:"enabled"`
	Port        int      `json:"port"`
	Method      string   `json:"method,omitempty"`
	Key         string   `json:"key,omitempty"`
	User        string   `json:"user,omitempty"`
	Pass        string   `json:"pass,omitempty"`
	UUID        string   `json:"uuid,omitempty"`
	Disguise    string   `json:"disguise,omitempty"`
	LandingID   string   `json:"landing_id,omitempty"`
	FailoverIDs []string `json:"failover_ids,omitempty"`
	URI         string   `json:"uri,omitempty"`
}

type exportedLanding struct {
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Enabled         bool             `json:"enabled"`
	Port            int              `json:"port"`
	Password        string           `json:"password,omitempty"`
	UUID            string           `json:"uuid,omitempty"`
	RemoteEnabled   bool             `json:"remote_enabled"`
	RemoteType      string           `json:"remote_type"`
	RemoteSS        RemoteSS         `json:"remote_ss"`
	RemoteSocks     RemoteSocks      `json:"remote_socks"`
	FailoverIDs     []string         `json:"failover_ids,omitempty"`
	FailoverID      string           `json:"failover_id,omitempty"`
	FailoverRemotes []FailoverRemote `json:"failover_remotes,omitempty"`
	URI             string           `json:"uri,omitempty"`
}

type exportedSettingsBasic struct {
	PanelTitle         string `json:"panel_title,omitempty"`
	DisguisePanel      string `json:"disguise_panel,omitempty"`
	DisguiseNaive      string `json:"disguise_naive,omitempty"`
	SessionHours       int    `json:"session_hours,omitempty"`
	LoginLockThreshold int    `json:"login_lock_threshold,omitempty"`
	LoginLockMinutes   int    `json:"login_lock_minutes,omitempty"`
	BackupKeep         int    `json:"backup_keep,omitempty"`
}

type exportedSettingsAccess struct {
	PanelPort     int     `json:"panel_port,omitempty"`
	URLPath       string  `json:"url_path,omitempty"`
	ServerIP      *string `json:"server_ip,omitempty"`
	AdminUser     string  `json:"admin_user,omitempty"`
	AdminPassHash string  `json:"admin_pass_hash,omitempty"`
}

type exportedCertConfig struct {
	CertMode          string `json:"cert_mode,omitempty"`
	AcmeEmail         string `json:"acme_email,omitempty"`
	DynuAPIKey        string `json:"dynu_api_key,omitempty"`
	CertFullchain     string `json:"cert_fullchain,omitempty"`
	CertPrivkey       string `json:"cert_privkey,omitempty"`
	CertHostFullchain string `json:"cert_host_fullchain,omitempty"`
	CertHostPrivkey   string `json:"cert_host_privkey,omitempty"`
}

type configBundle struct {
	Format          string                  `json:"format"`
	SchemaVersion   int                     `json:"schema_version"`
	ExportedAt      string                  `json:"exported_at"`
	SourceVersion   string                  `json:"source_version"`
	IncludesSecrets bool                    `json:"includes_secrets"`
	SourceMeta      configBundleMeta        `json:"source_meta"`
	Sections        []string                `json:"sections"`
	Services        []exportedService       `json:"services,omitempty"`
	Landings        []exportedLanding       `json:"landings,omitempty"`
	SettingsBasic   *exportedSettingsBasic  `json:"settings_basic,omitempty"`
	SettingsAccess  *exportedSettingsAccess `json:"settings_access,omitempty"`
	Notify          *NotifyConfig           `json:"notify,omitempty"`
	Cert            *exportedCertConfig     `json:"cert,omitempty"`
}

type exportedURIItem struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Port    int    `json:"port"`
	Enabled bool   `json:"enabled"`
	URI     string `json:"uri"`
}

type configExportRequest struct {
	SelectAll      bool     `json:"select_all"`
	IncludeSecrets *bool    `json:"include_secrets"`
	Sections       []string `json:"sections"`
	ServiceIDs     []string `json:"service_ids"`
	LandingIDs     []string `json:"landing_ids"`
}

type configImportRequest struct {
	Bundle           *configBundle `json:"bundle"`
	Mode             string        `json:"mode"`
	DryRun           bool          `json:"dry_run"`
	AutoResolvePorts bool          `json:"auto_resolve_ports"`
	SelectAll        bool          `json:"select_all"`
	Sections         []string      `json:"sections"`
	ServiceIDs       []string      `json:"service_ids"`
	LandingIDs       []string      `json:"landing_ids"`
}

type importPortChange struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	OldPort int    `json:"old_port"`
	NewPort int    `json:"new_port"`
}

// configOverviewHandler 返回当前服务器可导出的配置与节点概览（不暴露任何敏感明文凭证）。
func configOverviewHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		jerr(w, 405, "方法不允许")
		return
	}
	c, secMap := configAndSecretsSnapshot()
	connHost := nodeConnectHost(c)
	bracketHost := bracketIPv6Host(connHost)
	ip, _ := resolveServerIP(c)
	mode := "metal"
	if isDockerMode() {
		mode = "docker"
	}

	svcs := effectiveServices(c)
	svcSummary := make([]map[string]any, 0, len(svcs))
	for _, s := range svcs {
		creds := readServiceCredsFromMap(s, secMap)
		uri := buildServiceURI(c, s, creds, bracketHost)
		fids := normalizeFailoverIDs(s.FailoverIDs)
		if fids == nil {
			fids = []string{}
		}
		svcSummary = append(svcSummary, map[string]any{
			"id":           s.ID,
			"type":         s.Type,
			"name":         s.Name,
			"enabled":      s.Enabled,
			"port":         s.Port,
			"is_default":   isDefaultServiceID(s.ID),
			"landing_id":   s.LandingID,
			"failover_ids": fids,
			"has_uri":      s.Enabled && uri != "",
		})
	}

	landingSummary := make([]map[string]any, 0, len(c.Landings))
	for _, l := range c.Landings {
		normalizeLanding(&l)
		remoteAddr := ""
		if l.RemoteEnabled && strings.TrimSpace(l.RemoteHost) != "" && validPort(l.RemotePort) {
			remoteAddr = fmt.Sprintf("%s:%d", strings.TrimSpace(l.RemoteHost), l.RemotePort)
		}
		fids := effectiveFailoverIDs(l)
		if fids == nil {
			fids = []string{}
		}
		hasKeys := secMap["LANDING_"+l.ID+"_PASS"] != "" && secMap["LANDING_"+l.ID+"_UUID"] != ""
		landingSummary = append(landingSummary, map[string]any{
			"id":             l.ID,
			"name":           l.Name,
			"enabled":        l.Enabled,
			"port":           l.Port,
			"remote_enabled": l.RemoteEnabled,
			"remote_type":    l.RemoteType,
			"remote_addr":    remoteAddr,
			"failover_ids":   fids,
			"has_uri":        l.Enabled && validPort(l.Port) && hasKeys,
		})
	}

	n := effectiveNotifyConfig(c.Notify)
	jwrite(w, 200, map[string]any{
		"version":     version,
		"deploy_mode": mode,
		"domain":      c.Domain,
		"server_ip":   ip,
		"panel_title": c.PanelTitle,
		"services":    svcSummary,
		"landings":    landingSummary,
		"settings_basic": map[string]any{
			"panel_title":          c.PanelTitle,
			"disguise_panel":       c.DisguisePanel,
			"disguise_naive":       c.DisguiseNaive,
			"session_hours":        c.SessionHours,
			"login_lock_threshold": c.LoginLockThreshold,
			"login_lock_minutes":   c.LoginLockMinutes,
			"backup_keep":          backupKeep(c),
		},
		"settings_access": map[string]any{
			"panel_port":     c.PanelPort,
			"url_path":       c.URLPath,
			"server_ip":      c.ServerIP,
			"admin_user":     c.AdminUser,
			"has_admin_pass": c.AdminPassHash != "" && !strings.HasPrefix(c.AdminPassHash, "PLACEHOLDER"),
		},
		"notify": map[string]any{
			"configured":    n.Configured,
			"enabled":       n.Enabled,
			"tg_enabled":    n.TGEnabled,
			"has_tg_token":  n.TGBotToken != "",
			"email_enabled": n.EmailEnabled,
			"has_smtp_pass": n.SMTPPass != "",
		},
		"cert": map[string]any{
			"cert_mode":        c.CertMode,
			"acme_email":       c.AcmeEmail,
			"has_dynu_api_key": c.DynuAPIKey != "",
		},
	})
}

func makeSectionSet(sections []string) map[string]bool {
	set := map[string]bool{}
	for _, s := range sections {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "settings" {
			set["settings_basic"] = true
			set["settings_access"] = true
			continue
		}
		if k != "" {
			set[k] = true
		}
	}
	return set
}

func makeIDSet(ids []string) map[string]bool {
	set := map[string]bool{}
	for _, id := range ids {
		s := strings.TrimSpace(id)
		if s != "" {
			set[s] = true
		}
	}
	return set
}

// configExportHandler 按用户勾选（全选或任意分组/节点子集）导出可迁移/可恢复的 JSON 配置包。
func configExportHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var req configExportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jerr(w, 400, "请求格式错误或请求体过大")
		return
	}
	includeSecrets := true
	if req.IncludeSecrets != nil {
		includeSecrets = *req.IncludeSecrets
	}

	secSet := makeSectionSet(req.Sections)
	svcIDSet := makeIDSet(req.ServiceIDs)
	landingIDSet := makeIDSet(req.LandingIDs)

	wantServices := req.SelectAll || secSet["services"] || len(svcIDSet) > 0
	wantLandings := req.SelectAll || secSet["landings"] || len(landingIDSet) > 0
	wantBasic := req.SelectAll || secSet["settings_basic"]
	wantAccess := req.SelectAll || secSet["settings_access"]
	wantNotify := req.SelectAll || secSet["notify"]
	wantCert := req.SelectAll || secSet["cert"]

	if !wantServices && !wantLandings && !wantBasic && !wantAccess && !wantNotify && !wantCert {
		jerr(w, 400, "请至少选择一项要导出的配置或节点")
		return
	}

	c, secMap := configAndSecretsSnapshot()
	connHost := nodeConnectHost(c)
	bracketHost := bracketIPv6Host(connHost)
	resolvedIP, _ := resolveServerIP(c)
	mode := "metal"
	if isDockerMode() {
		mode = "docker"
	}

	now := time.Now().UTC()
	bundle := configBundle{
		Format:          configBundleFormat,
		SchemaVersion:   configBundleSchemaVersion,
		ExportedAt:      now.Format(time.RFC3339),
		SourceVersion:   version,
		IncludesSecrets: includeSecrets,
		SourceMeta: configBundleMeta{
			Domain:     c.Domain,
			ServerIP:   resolvedIP,
			PanelTitle: c.PanelTitle,
			DeployMode: mode,
		},
		Sections: []string{},
	}

	uris := []exportedURIItem{}

	if wantServices {
		allSvcs := effectiveServices(c)
		picked := make([]exportedService, 0, len(allSvcs))
		for _, s := range allSvcs {
			if !req.SelectAll && len(svcIDSet) > 0 && !svcIDSet[s.ID] {
				continue
			}
			creds := readServiceCredsFromMap(s, secMap)
			es := exportedService{
				ID:          s.ID,
				Type:        s.Type,
				Name:        s.Name,
				Enabled:     s.Enabled,
				Port:        s.Port,
				Method:      s.Method,
				Disguise:    s.Disguise,
				LandingID:   s.LandingID,
				FailoverIDs: normalizeFailoverIDs(s.FailoverIDs),
			}
			if s.Type == "ss" {
				es.Method = creds.Method
			}
			if includeSecrets {
				es.Key = creds.Key
				es.User = creds.User
				es.Pass = creds.Pass
				es.UUID = creds.UUID
				if uri := buildServiceURI(c, s, creds, bracketHost); uri != "" {
					es.URI = uri
					if s.Enabled {
						uris = append(uris, exportedURIItem{
							Kind: "service", ID: s.ID, Name: s.Name, Type: s.Type, Port: s.Port, Enabled: s.Enabled, URI: uri,
						})
					}
				}
			} else if s.Type == "socks" || s.Type == "naive" {
				es.User = creds.User
			}
			picked = append(picked, es)
		}
		if len(picked) > 0 || req.SelectAll || secSet["services"] {
			bundle.Services = picked
			bundle.Sections = append(bundle.Sections, "services")
		}
	}

	if wantLandings {
		picked := make([]exportedLanding, 0, len(c.Landings))
		for _, l := range c.Landings {
			if !req.SelectAll && len(landingIDSet) > 0 && !landingIDSet[l.ID] {
				continue
			}
			normalizeLanding(&l)
			fids := effectiveFailoverIDs(l)
			el := exportedLanding{
				ID:            l.ID,
				Name:          l.Name,
				Enabled:       l.Enabled,
				Port:          l.Port,
				RemoteEnabled: l.RemoteEnabled,
				RemoteType:    l.RemoteType,
				RemoteSS:      l.RemoteSS,
				RemoteSocks:   l.RemoteSocks,
				FailoverIDs:   fids,
			}
			pass := secMap["LANDING_"+l.ID+"_PASS"]
			uuid := secMap["LANDING_"+l.ID+"_UUID"]
			if includeSecrets {
				el.Password = pass
				el.UUID = uuid
				if l.Enabled && validPort(l.Port) && pass != "" && uuid != "" {
					name := sanitizeLandingName(l.Name)
					if name == "unnamed" && l.ID != "" {
						name = l.ID
					}
					uri := fmt.Sprintf("anytls://%s@%s:%d/?sni=%s#%s",
						url.User(pass).String(), bracketHost, l.Port, c.Domain, nodeFragment(c, "LD-"+name))
					el.URI = uri
					uris = append(uris, exportedURIItem{
						Kind: "landing", ID: l.ID, Name: l.Name, Type: "anytls", Port: l.Port, Enabled: l.Enabled, URI: uri,
					})
				}
			} else {
				el.RemoteSS.Password = ""
				el.RemoteSocks.Password = ""
			}
			picked = append(picked, el)
		}
		if len(picked) > 0 || req.SelectAll || secSet["landings"] {
			bundle.Landings = picked
			bundle.Sections = append(bundle.Sections, "landings")
		}
	}

	if wantBasic {
		bundle.SettingsBasic = &exportedSettingsBasic{
			PanelTitle:         c.PanelTitle,
			DisguisePanel:      c.DisguisePanel,
			DisguiseNaive:      c.DisguiseNaive,
			SessionHours:       c.SessionHours,
			LoginLockThreshold: c.LoginLockThreshold,
			LoginLockMinutes:   c.LoginLockMinutes,
			BackupKeep:         backupKeep(c),
		}
		bundle.Sections = append(bundle.Sections, "settings_basic")
	}

	if wantAccess {
		sip := c.ServerIP
		sa := &exportedSettingsAccess{
			PanelPort: c.PanelPort,
			URLPath:   c.URLPath,
			ServerIP:  &sip,
			AdminUser: c.AdminUser,
		}
		if includeSecrets && c.AdminPassHash != "" && !strings.HasPrefix(c.AdminPassHash, "PLACEHOLDER") {
			sa.AdminPassHash = c.AdminPassHash
		}
		bundle.SettingsAccess = sa
		bundle.Sections = append(bundle.Sections, "settings_access")
	}

	if wantNotify {
		n := effectiveNotifyConfig(c.Notify)
		if !includeSecrets {
			n.TGBotToken = ""
			n.SMTPPass = ""
		}
		bundle.Notify = &n
		bundle.Sections = append(bundle.Sections, "notify")
	}

	if wantCert {
		ce := &exportedCertConfig{
			CertMode:          c.CertMode,
			AcmeEmail:         c.AcmeEmail,
			CertFullchain:     c.CertFullchain,
			CertPrivkey:       c.CertPrivkey,
			CertHostFullchain: c.CertHostFullchain,
			CertHostPrivkey:   c.CertHostPrivkey,
		}
		if includeSecrets {
			ce.DynuAPIKey = c.DynuAPIKey
		}
		bundle.Cert = ce
		bundle.Sections = append(bundle.Sections, "cert")
	}

	if len(bundle.Sections) == 0 {
		jerr(w, 400, "所选范围内没有可导出的配置或节点")
		return
	}

	safeName := safeFragmentPart(nodeBaseName(c))
	filename := fmt.Sprintf("ansgo-config-%s-%s.json", safeName, now.Format("20060102-150405"))
	w.Header().Set("Cache-Control", "no-store")
	jwrite(w, 200, map[string]any{
		"ok":       true,
		"filename": filename,
		"bundle":   bundle,
		"uris":     uris,
	})
}

type secretMutationPlan struct {
	removeKeys     []string
	removePrefixes []string
	setPairs       []secretKV
	ensureAPI      bool
}

func (p *secretMutationPlan) addPair(k, v string) {
	p.setPairs = append(p.setPairs, secretKV{k: k, v: v})
}

func (p *secretMutationPlan) addServiceCreds(s ProxyService, creds serviceCreds) error {
	switch s.Type {
	case "ss":
		if s.ID == "ss" {
			p.addPair("SS_METHOD", ssMethodOrDefault(creds.Method))
			p.addPair("SS_KEY", creds.Key)
		} else {
			p.addPair("SVC_"+s.ID+"_METHOD", ssMethodOrDefault(creds.Method))
			p.addPair("SVC_"+s.ID+"_KEY", creds.Key)
		}
	case "anytls":
		u := creds.UUID
		if u == "" {
			var err error
			u, err = randomUUIDv4()
			if err != nil {
				return err
			}
		}
		if s.ID == "anytls" {
			p.addPair("ANYTLS_PASS", creds.Pass)
			p.addPair("ANYTLS_UUID", u)
		} else {
			p.addPair("SVC_"+s.ID+"_PASS", creds.Pass)
			p.addPair("SVC_"+s.ID+"_UUID", u)
		}
	case "socks":
		if s.ID == "socks" {
			p.addPair("SOCKS_USER", creds.User)
			p.addPair("SOCKS_PASS", creds.Pass)
		} else {
			p.addPair("SVC_"+s.ID+"_USER", creds.User)
			p.addPair("SVC_"+s.ID+"_PASS", creds.Pass)
		}
	case "naive":
		if s.ID == "naive" {
			p.addPair("NAIVE_USER", creds.User)
			p.addPair("NAIVE_PASS", creds.Pass)
		} else {
			p.addPair("SVC_"+s.ID+"_USER", creds.User)
			p.addPair("SVC_"+s.ID+"_PASS", creds.Pass)
		}
	}
	return nil
}

// apply 一次性在内存中合并所有删除与写入，只执行单次原子写盘与 fsync。
func (p *secretMutationPlan) apply() error {
	if len(p.removeKeys) > 0 || len(p.removePrefixes) > 0 || len(p.setPairs) > 0 {
		if err := writeSecretsBatch(p.removeKeys, p.removePrefixes, p.setPairs); err != nil {
			return err
		}
	}
	if p.ensureAPI {
		if err := ensureSingBoxAPISecret(); err != nil {
			return err
		}
	}
	return nil
}

func applyProxyProcessesForCurrentConfig(reloadSB, reloadCaddy bool) error {
	c, err := loadConfig()
	if err != nil {
		return err
	}
	if reloadSB {
		if _, err := applySingBoxState(needSingBox(c)); err != nil {
			return err
		}
	}
	if reloadCaddy {
		if _, err := applyCaddyState(needCaddy(c)); err != nil {
			return err
		}
	}
	return nil
}

// configImportHandler 校验、预检（dry_run）或事务化导入所选配置与节点信息。
func configImportHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		jerr(w, 405, "方法不允许")
		return
	}
	var req configImportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jerr(w, 400, "JSON 格式错误或导入文件过大（最大 2MB）")
		return
	}
	if req.Bundle == nil {
		jerr(w, 400, "缺少 bundle 配置数据")
		return
	}
	b := req.Bundle
	if len(b.Services) > maxServices*2 || len(b.Landings) > maxLandings*2 ||
		len(req.Sections) > 32 || len(req.ServiceIDs) > maxServices*2 || len(req.LandingIDs) > maxLandings*2 {
		jerr(w, 400, "配置包条目数量超出安全上限")
		return
	}
	if b.Format != configBundleFormat {
		jerr(w, 400, "不支持的配置包格式（需为 ANS-GO 导出的 JSON 配置包）")
		return
	}
	if b.SchemaVersion < 1 || b.SchemaVersion > configBundleSchemaVersion {
		jerr(w, 400, fmt.Sprintf("不支持的配置包版本 schema_version=%d", b.SchemaVersion))
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "replace"
	}
	if mode != "replace" && mode != "merge" {
		jerr(w, 400, "mode 必须为 replace（覆盖恢复）或 merge（增量合并）")
		return
	}

	secSet := makeSectionSet(req.Sections)
	svcIDSet := makeIDSet(req.ServiceIDs)
	landingIDSet := makeIDSet(req.LandingIDs)

	bundleSecSet := makeSectionSet(b.Sections)
	hasServicesData := len(b.Services) > 0 || bundleSecSet["services"]
	hasLandingsData := len(b.Landings) > 0 || bundleSecSet["landings"]

	wantServices := hasServicesData && (req.SelectAll || secSet["services"] || len(svcIDSet) > 0)
	wantLandings := hasLandingsData && (req.SelectAll || secSet["landings"] || len(landingIDSet) > 0)
	wantBasic := b.SettingsBasic != nil && (req.SelectAll || secSet["settings_basic"])
	wantAccess := b.SettingsAccess != nil && (req.SelectAll || secSet["settings_access"])
	wantNotify := b.Notify != nil && (req.SelectAll || secSet["notify"])
	wantCert := b.Cert != nil && (req.SelectAll || secSet["cert"])

	if !wantServices && !wantLandings && !wantBasic && !wantAccess && !wantNotify && !wantCert {
		jerr(w, 400, "请至少选择一项配置包中存在的配置或节点")
		return
	}

	if !req.DryRun {
		configChangeMu.Lock()
		defer configChangeMu.Unlock()
	}

	old, existingSecrets := configAndSecretsSnapshot()
	next := cloneConfig(old)
	migrateServices(&next)
	migrateLandings(&next)
	oldServicesSnapshot := append([]ProxyService(nil), next.Services...)
	oldLandingsSnapshot := append([]LandingService(nil), next.Landings...)

	var (
		warnings         []string
		portChanges      []importPortChange
		appliedSections  []string
		importedSvcCount int
		importedLdCount  int
		reloadSB         bool
		reloadCaddy      bool
		needPanelRestart bool
		needSessionClear bool
		credChanged      bool
		writeAcmeConf    bool
		secPlan          secretMutationPlan
		importedSvcIDs   = map[string]bool{}
		importedLdIDs    = map[string]bool{}
		rawSvcLandingRef = map[string]struct {
			landingID   string
			failoverIDs []string
		}{}
		importedLdIDMap  = map[string]string{}
		impactAddedSvc   = []string{}
		impactUpdatedSvc = []string{}
		impactDisableSvc = []string{}
		impactRemovedSvc = []string{}
		impactAddedLd    = []string{}
		impactRemovedLd  = []string{}
	)

	// ---- 1. 面板基础与伪装设置 ----
	if wantBasic {
		sb := b.SettingsBasic
		if strings.TrimSpace(sb.PanelTitle) != "" {
			title := strings.TrimSpace(sb.PanelTitle)
			if utf8.RuneCountInString(title) > 128 || strings.ContainsAny(title, "\r\n\x00") {
				jerr(w, 400, "面板标题非法（最多 128 字符且不能含换行）")
				return
			}
			next.PanelTitle = title
		}
		if strings.TrimSpace(sb.DisguisePanel) != "" {
			dp := strings.TrimSpace(sb.DisguisePanel)
			if !validateDisguise(dp) {
				jerr(w, 400, "直访伪装配置非法（须为 page 或合法 http(s) URL）")
				return
			}
			if dp != next.DisguisePanel {
				next.DisguisePanel = dp
				if next.CaddyEnable == "true" {
					reloadCaddy = true
				}
			}
		}
		if strings.TrimSpace(sb.DisguiseNaive) != "" {
			dn := strings.TrimSpace(sb.DisguiseNaive)
			if !validateDisguise(dn) {
				jerr(w, 400, "NaiveProxy 伪装配置非法（须为 page 或合法 http(s) URL）")
				return
			}
			if dn != next.DisguiseNaive {
				next.DisguiseNaive = dn
				reloadCaddy = true
			}
		}
		if sb.SessionHours > 0 {
			next.SessionHours = clamp(sb.SessionHours, 1, 720)
		}
		if sb.LoginLockThreshold > 0 {
			next.LoginLockThreshold = clamp(sb.LoginLockThreshold, 1, 100)
		}
		if sb.LoginLockMinutes > 0 {
			next.LoginLockMinutes = clamp(sb.LoginLockMinutes, 1, 1440)
		}
		if sb.BackupKeep > 0 {
			if sb.BackupKeep < 1 || sb.BackupKeep > 30 {
				jerr(w, 400, "备份保留份数必须为 1-30")
				return
			}
			next.BackupKeep = sb.BackupKeep
		}
		appliedSections = append(appliedSections, "settings_basic")
	}

	// ---- 2. 面板访问与账号凭证 ----
	if wantAccess {
		sa := b.SettingsAccess
		if sa.PanelPort > 0 {
			if !validPort(sa.PanelPort) {
				jerr(w, 400, "导入的面板端口非法（须为 1-65535）")
				return
			}
			if sa.PanelPort != next.PanelPort {
				if err := portProbeFn(sa.PanelPort); err != nil {
					jerr(w, 400, "导入的面板端口不可用: "+err.Error())
					return
				}
				next.PanelPort = sa.PanelPort
				needPanelRestart = true
				needSessionClear = true
			}
		}
		if strings.TrimSpace(sa.URLPath) != "" {
			np, pathErr := validateURLPath(sa.URLPath)
			if pathErr != "" {
				jerr(w, 400, "导入的面板 "+pathErr)
				return
			}
			if np != next.URLPath {
				next.URLPath = np
				needPanelRestart = true
				needSessionClear = true
			}
		}
		if sa.ServerIP != nil {
			ip := strings.TrimSpace(*sa.ServerIP)
			if ip != "" {
				parsed := net.ParseIP(ip)
				if parsed == nil {
					jerr(w, 400, "导入的服务器公网 IP 格式非法")
					return
				}
				if parsed.IsLoopback() || parsed.IsLinkLocalUnicast() || parsed.IsLinkLocalMulticast() {
					jerr(w, 400, "导入的服务器公网 IP 不能是回环或链路本地地址")
					return
				}
			}
			next.ServerIP = ip
		}
		if strings.TrimSpace(sa.AdminUser) != "" {
			u := strings.TrimSpace(sa.AdminUser)
			if utf8.RuneCountInString(u) > 64 || hasControlOrSpace(u) {
				jerr(w, 400, "导入的管理员账号格式非法")
				return
			}
			if u != next.AdminUser {
				next.AdminUser = u
				needPanelRestart = true
				needSessionClear = true
				credChanged = true
			}
		}
		if strings.TrimSpace(sa.AdminPassHash) != "" {
			h := strings.TrimSpace(sa.AdminPassHash)
			if !validBcryptHash(h) {
				jerr(w, 400, "导入的管理员密码哈希无效（须为合法 bcrypt 哈希）")
				return
			}
			if h != next.AdminPassHash {
				next.AdminPassHash = h
				needPanelRestart = true
				needSessionClear = true
				credChanged = true
			}
		} else if !b.IncludesSecrets {
			warnings = append(warnings, "配置包不含管理员密码哈希，已保留当前服务器管理员密码")
		}
		appliedSections = append(appliedSections, "settings_access")
	}

	// ---- 3. 代理服务与节点凭证 ----
	if wantServices {
		selectedSvcs := make([]exportedService, 0, len(b.Services))
		for _, item := range b.Services {
			if !req.SelectAll && len(svcIDSet) > 0 && !svcIDSet[strings.TrimSpace(item.ID)] {
				continue
			}
			selectedSvcs = append(selectedSvcs, item)
		}
		if len(selectedSvcs) == 0 && len(svcIDSet) > 0 {
			jerr(w, 400, "所选代理服务 ID 在配置包中不存在")
			return
		}

		// 在 replace 模式下：按配置包中的原始排序重建已选代理服务，未选中的默认槽位以停用态补在末尾，
		// 既兼容旧版 4 槽位字段，又能完整恢复用户的自定义排序。
		replaceDefaultByID := map[string]ProxyService{}
		if mode == "replace" {
			for _, s := range next.Services {
				if isDefaultServiceID(s.ID) {
					s.Enabled = false
					replaceDefaultByID[s.ID] = s
				}
			}
			for _, defID := range defaultServiceOrder {
				if _, ok := replaceDefaultByID[defID]; !ok {
					for _, ds := range legacyDefaultServices(old) {
						if ds.ID == defID {
							ds.Enabled = false
							replaceDefaultByID[defID] = ds
							break
						}
					}
				}
			}
			next.Services = make([]ProxyService, 0, len(selectedSvcs)+len(defaultServiceOrder))
			next.ServiceNextID = 1
		}

		usedSvcIDs := map[string]bool{}
		for _, s := range next.Services {
			usedSvcIDs[s.ID] = true
			if n, err := strconv.Atoi(s.ID); err == nil && n >= next.ServiceNextID {
				next.ServiceNextID = n + 1
			}
		}

		for _, imp := range selectedSvcs {
			svcType := strings.ToLower(strings.TrimSpace(imp.Type))
			if !validServiceType(svcType) {
				jerr(w, 400, fmt.Sprintf("代理服务「%s」协议类型非法: %s", imp.Name, imp.Type))
				return
			}
			name := strings.TrimSpace(imp.Name)
			if name == "" {
				name = defaultServiceName(svcType)
			}
			if utf8.RuneCountInString(name) > 64 || strings.ContainsAny(name, "\r\n\x00") {
				jerr(w, 400, fmt.Sprintf("代理服务名称非法: %s", name))
				return
			}
			if !validPort(imp.Port) {
				jerr(w, 400, fmt.Sprintf("代理服务「%s」端口非法: %d", name, imp.Port))
				return
			}
			disguise := ""
			if svcType == "naive" && strings.TrimSpace(imp.Disguise) != "" {
				disguise = strings.TrimSpace(imp.Disguise)
				if !validateDisguise(disguise) {
					jerr(w, 400, fmt.Sprintf("代理服务「%s」NaiveProxy 伪装配置非法", name))
					return
				}
			}
			method := ""
			if svcType == "ss" {
				method = ssMethodOrDefault(imp.Method)
			}

			origID := strings.TrimSpace(imp.ID)
			targetID := origID
			// 仅在 replace 模式下原地恢复默认槽位；merge 模式严格保留本机已有默认服务，
			// 将来源默认槽位作为新扩展实例追加，不覆盖本机现有端口与凭证。
			isDefaultSlot := mode == "replace" && isDefaultServiceID(origID) && origID == svcType && !usedSvcIDs[origID]
			if !isDefaultSlot {
				if mode == "merge" || !validServiceID(targetID) || isDefaultServiceID(targetID) || usedSvcIDs[targetID] {
					targetID = strconv.Itoa(next.ServiceNextID)
					next.ServiceNextID++
				} else if n, err := strconv.Atoi(targetID); err == nil && n >= next.ServiceNextID {
					next.ServiceNextID = n + 1
				}
			}

			svc := ProxyService{
				ID:       targetID,
				Type:     svcType,
				Name:     name,
				Enabled:  imp.Enabled,
				Port:     imp.Port,
				Method:   method,
				Disguise: disguise,
			}
			normalizeProxyService(&svc)

			// 准备凭证：优先采用导入包内凭证；脱敏包缺凭证时，默认槽位保留本机旧凭证，否则自动生成强随机凭证
			creds := serviceCreds{
				Method: method,
				Key:    imp.Key,
				User:   imp.User,
				Pass:   imp.Pass,
				UUID:   imp.UUID,
			}
			if isDefaultSlot {
				curCreds := readServiceCredsFromMap(svc, existingSecrets)
				if creds.Key == "" {
					creds.Key = curCreds.Key
				}
				if creds.User == "" {
					creds.User = curCreds.User
				}
				if creds.Pass == "" {
					creds.Pass = curCreds.Pass
				}
				if creds.UUID == "" {
					creds.UUID = curCreds.UUID
				}
			}
			needGen := (svcType == "ss" && strings.TrimSpace(creds.Key) == "") ||
				(svcType == "anytls" && strings.TrimSpace(creds.Pass) == "") ||
				((svcType == "socks" || svcType == "naive") && (strings.TrimSpace(creds.User) == "" || strings.TrimSpace(creds.Pass) == ""))
			if needGen {
				gen, err := generateServiceCreds(svcType, method)
				if err != nil {
					jerr(w, 500, "生成代理服务凭证失败: "+err.Error())
					return
				}
				if svcType == "ss" && strings.TrimSpace(creds.Key) == "" {
					creds.Key = gen.Key
				}
				if svcType == "anytls" {
					if strings.TrimSpace(creds.Pass) == "" {
						creds.Pass = gen.Pass
					}
					if strings.TrimSpace(creds.UUID) == "" {
						creds.UUID = gen.UUID
					}
				}
				if svcType == "socks" || svcType == "naive" {
					if strings.TrimSpace(creds.User) == "" {
						creds.User = gen.User
					}
					if strings.TrimSpace(creds.Pass) == "" {
						creds.Pass = gen.Pass
					}
				}
				if svc.Enabled || !b.IncludesSecrets {
					warnings = append(warnings, fmt.Sprintf("代理服务「%s」未包含完整密钥，已自动生成随机凭证", svc.Name))
				}
			}
			nm, nk, nu, np, msg := validateServiceCreds(svcType, creds.Method, creds.Key, creds.User, creds.Pass)
			if msg != "" {
				jerr(w, 400, fmt.Sprintf("代理服务「%s」凭证校验失败: %s", svc.Name, msg))
				return
			}
			creds.Method, creds.Key, creds.User, creds.Pass = nm, nk, nu, np
			if svcType == "ss" {
				svc.Method = nm
			}

			if len(next.Services) >= maxServices {
				jerr(w, 400, fmt.Sprintf("导入后代理服务总数超过上限（最多 %d 个）", maxServices))
				return
			}
			next.Services = append(next.Services, svc)
			if isDefaultSlot {
				impactUpdatedSvc = append(impactUpdatedSvc, fmt.Sprintf("%s (:%d)", svc.Name, svc.Port))
			} else {
				impactAddedSvc = append(impactAddedSvc, fmt.Sprintf("%s (:%d)", svc.Name, svc.Port))
			}
			usedSvcIDs[targetID] = true
			importedSvcIDs[targetID] = true
			if svcType != "naive" && strings.TrimSpace(imp.LandingID) != "" {
				rawSvcLandingRef[targetID] = struct {
					landingID   string
					failoverIDs []string
				}{
					landingID:   strings.TrimSpace(imp.LandingID),
					failoverIDs: normalizeFailoverIDs(imp.FailoverIDs),
				}
			}
			if err := secPlan.addServiceCreds(svc, creds); err != nil {
				jerr(w, 500, "准备服务凭证失败: "+err.Error())
				return
			}
			importedSvcCount++
			if svcType == "naive" {
				reloadCaddy = true
			} else {
				reloadSB = true
			}
		}

		if mode == "replace" {
			// 未在配置包中选中的默认槽位以停用态保留在末尾，不打乱已选服务的导出顺序
			for _, defID := range defaultServiceOrder {
				if importedSvcIDs[defID] {
					continue
				}
				if s, ok := replaceDefaultByID[defID]; ok && len(next.Services) < maxServices {
					s.Enabled = false
					next.Services = append(next.Services, s)
				}
			}
			for _, osSvc := range oldServicesSnapshot {
				if isDefaultServiceID(osSvc.ID) {
					if osSvc.Enabled && !importedSvcIDs[osSvc.ID] {
						impactDisableSvc = append(impactDisableSvc, fmt.Sprintf("%s (:%d)", osSvc.Name, osSvc.Port))
					}
				} else {
					impactRemovedSvc = append(impactRemovedSvc, fmt.Sprintf("%s (:%d)", osSvc.Name, osSvc.Port))
				}
			}
			// 先清除全部历史扩展服务密钥（含孤立残留），再由 setPairs 写入本次导入的服务密钥。
			secPlan.removePrefixes = append(secPlan.removePrefixes, "SVC_")
			reloadSB = true
			reloadCaddy = true
		}

		next.ServicesSchema = 1
		syncLegacyServiceFields(&next)
		appliedSections = append(appliedSections, "services")
	}

	// ---- 4. 落地服务与故障转移 ----
	if wantLandings {
		selectedLds := make([]exportedLanding, 0, len(b.Landings))
		for _, item := range b.Landings {
			if !req.SelectAll && len(landingIDSet) > 0 && !landingIDSet[strings.TrimSpace(item.ID)] {
				continue
			}
			selectedLds = append(selectedLds, item)
		}
		if len(selectedLds) == 0 && len(landingIDSet) > 0 {
			jerr(w, 400, "所选落地服务 ID 在配置包中不存在")
			return
		}

		if mode == "replace" {
			for _, ol := range oldLandingsSnapshot {
				impactRemovedLd = append(impactRemovedLd, fmt.Sprintf("%s (#%s :%d)", ol.Name, ol.ID, ol.Port))
			}
			next.Landings = []LandingService{}
			next.LandingNextID = 1
		}

		usedLdIDs := map[string]bool{}
		for _, l := range next.Landings {
			usedLdIDs[l.ID] = true
			if n, err := strconv.Atoi(l.ID); err == nil && n >= next.LandingNextID {
				next.LandingNextID = n + 1
			}
		}

		idMap := map[string]string{}
		startIdx := len(next.Landings)
		rawFailoverByIdx := map[int][]string{}

		for _, imp := range selectedLds {
			if len(next.Landings) >= maxLandings {
				jerr(w, 400, fmt.Sprintf("导入后落地服务总数超过上限（最多 %d 个）", maxLandings))
				return
			}
			name := strings.TrimSpace(imp.Name)
			if name == "" || utf8.RuneCountInString(name) > 64 || strings.ContainsAny(name, "\r\n\x00") {
				jerr(w, 400, fmt.Sprintf("落地服务名称非法（需为 1-64 字符且不含换行）: %s", imp.Name))
				return
			}
			if (imp.Enabled || imp.Port != 0) && !validPort(imp.Port) {
				jerr(w, 400, fmt.Sprintf("落地服务「%s」端口非法: %d", name, imp.Port))
				return
			}

			origID := strings.TrimSpace(imp.ID)
			targetID := origID
			if mode == "merge" || !validServiceID(targetID) || targetID == "direct" || usedLdIDs[targetID] {
				targetID = strconv.Itoa(next.LandingNextID)
				next.LandingNextID++
			} else if n, err := strconv.Atoi(targetID); err == nil && n >= next.LandingNextID {
				next.LandingNextID = n + 1
			}
			usedLdIDs[targetID] = true
			if origID != "" {
				idMap[origID] = targetID
				importedLdIDMap[origID] = targetID
			}

			l := LandingService{
				ID:              targetID,
				Name:            name,
				Enabled:         imp.Enabled,
				Port:            imp.Port,
				RemoteEnabled:   imp.RemoteEnabled,
				RemoteType:      imp.RemoteType,
				RemoteSS:        imp.RemoteSS,
				RemoteSocks:     imp.RemoteSocks,
				FailoverIDs:     imp.FailoverIDs,
				FailoverID:      imp.FailoverID,
				FailoverRemotes: imp.FailoverRemotes,
			}
			normalizeLanding(&l)

			// 脱敏包不含远端密码时：降级为 direct 并提示，避免因缺少远端密码阻塞整次恢复
			if l.RemoteEnabled && !b.IncludesSecrets {
				if (l.RemoteType == "ss" && strings.TrimSpace(l.RemoteSS.Password) == "") ||
					(l.RemoteType == "socks" && strings.TrimSpace(l.RemoteSocks.Password) == "") {
					l.RemoteEnabled = false
					warnings = append(warnings, fmt.Sprintf("落地「%s」配置包不含远端出口密码，已暂设为 direct 直连，请导入后补填远端密码", l.Name))
				}
			}
			if msg := validateLandingRemote(&l); msg != "" {
				jerr(w, 400, fmt.Sprintf("落地服务「%s」远端配置校验失败: %s", l.Name, msg))
				return
			}

			rawFids := effectiveFailoverIDs(l)
			l.FailoverIDs = nil
			l.FailoverID = ""
			l.FailoverRemotes = nil

			// 准备落地入站 AnyTLS 密码和 UUID（纯出口落地节点无入站端口时无需生成多余密钥）
			pass := strings.TrimSpace(imp.Password)
			uuid := strings.TrimSpace(imp.UUID)
			if strings.ContainsAny(pass, "\r\n\x00") || strings.ContainsAny(uuid, "\r\n\x00") {
				jerr(w, 400, fmt.Sprintf("落地服务「%s」入站凭证包含非法换行字符", l.Name))
				return
			}
			if l.Enabled || l.Port > 0 || pass != "" || uuid != "" {
				if pass == "" {
					var err error
					pass, err = randomHexBytes(32)
					if err != nil {
						jerr(w, 500, "生成落地密码失败: "+err.Error())
						return
					}
					if l.Enabled || !b.IncludesSecrets {
						warnings = append(warnings, fmt.Sprintf("落地「%s」未包含入站密码，已自动生成新密码", l.Name))
					}
				}
				if uuid == "" {
					var err error
					uuid, err = randomUUIDv4()
					if err != nil {
						jerr(w, 500, "生成落地 UUID 失败: "+err.Error())
						return
					}
				}
				secPlan.addPair("LANDING_"+targetID+"_PASS", pass)
				secPlan.addPair("LANDING_"+targetID+"_UUID", uuid)
			}

			idx := len(next.Landings)
			next.Landings = append(next.Landings, l)
			rawFailoverByIdx[idx] = rawFids
			importedLdIDs[targetID] = true
			importedLdCount++
			impactAddedLd = append(impactAddedLd, fmt.Sprintf("%s (#%s :%d)", l.Name, l.ID, l.Port))
		}

		// 二次扫描：按 idMap 重映射故障转移引用，自动过滤未一同导入或无效的目标并给出清晰提醒
		byID := make(map[string]LandingService, len(next.Landings))
		for _, l := range next.Landings {
			byID[l.ID] = l
		}
		for idx := startIdx; idx < len(next.Landings); idx++ {
			rawFids := rawFailoverByIdx[idx]
			if len(rawFids) == 0 {
				continue
			}
			cur := &next.Landings[idx]
			remapped := make([]string, 0, len(rawFids))
			seen := map[string]bool{}
			for _, fid := range rawFids {
				if fid == "direct" {
					if !seen["direct"] && len(remapped) < maxFailoverIDs {
						seen["direct"] = true
						remapped = append(remapped, "direct")
					}
					continue
				}
				mapped, ok := idMap[fid]
				if !ok {
					warnings = append(warnings, fmt.Sprintf("落地「%s」已跳过未一同导入的兜底节点 #%s", cur.Name, fid))
					continue
				}
				if mapped == cur.ID || seen[mapped] {
					continue
				}
				target, exists := byID[mapped]
				if !exists || !target.RemoteEnabled {
					warnings = append(warnings, fmt.Sprintf("落地「%s」的兜底节点 #%s 未启用远端出口，已自动跳过", cur.Name, fid))
					continue
				}
				if len(remapped) < maxFailoverIDs {
					seen[mapped] = true
					remapped = append(remapped, mapped)
				}
			}
			if len(remapped) > 0 {
				cur.FailoverIDs = remapped
			}
		}

		if mode == "replace" {
			// 先清除全部历史落地密钥（含孤立残留），再由 setPairs 写入本次导入的落地密钥。
			secPlan.removePrefixes = append(secPlan.removePrefixes, "LANDING_")
		}

		if next.LandingsSchema < 3 {
			next.LandingsSchema = 3
		}
		if msg := validateAllLandingsFailover(next); msg != "" {
			jerr(w, 400, msg)
			return
		}
		reloadSB = true
		appliedSections = append(appliedSections, "landings")
	}

	var rebindConflicts []string
	// ---- 4.5 代理服务落地引用重映射 ----
	if len(rawSvcLandingRef) > 0 || (wantLandings && mode == "replace") {
		ldByID := make(map[string]LandingService, len(next.Landings))
		for _, l := range next.Landings {
			normalizeLanding(&l)
			ldByID[l.ID] = l
		}
		oldLdByID := make(map[string]LandingService, len(oldLandingsSnapshot))
		for _, l := range oldLandingsSnapshot {
			normalizeLanding(&l)
			oldLdByID[l.ID] = l
		}
		sameLandingRemote := func(a, b LandingService) bool {
			normalizeLanding(&a)
			normalizeLanding(&b)
			if a.RemoteEnabled != b.RemoteEnabled || a.RemoteType != b.RemoteType {
				return false
			}
			if a.RemoteType == "socks" {
				return a.RemoteSocks.Host == b.RemoteSocks.Host &&
					a.RemoteSocks.Port == b.RemoteSocks.Port &&
					a.RemoteSocks.User == b.RemoteSocks.User &&
					a.RemoteSocks.Password == b.RemoteSocks.Password
			}
			return a.RemoteSS.Host == b.RemoteSS.Host &&
				a.RemoteSS.Port == b.RemoteSS.Port &&
				ssMethodOrDefault(a.RemoteSS.Method) == ssMethodOrDefault(b.RemoteSS.Method) &&
				a.RemoteSS.Password == b.RemoteSS.Password
		}
		remoteDesc := func(l LandingService) string {
			normalizeLanding(&l)
			if l.RemoteType == "socks" {
				return fmt.Sprintf("SOCKS5 %s:%d", l.RemoteSocks.Host, l.RemoteSocks.Port)
			}
			return fmt.Sprintf("SS %s:%d", l.RemoteSS.Host, l.RemoteSS.Port)
		}
		resolveRef := func(orig string) (string, bool) {
			if orig == "direct" {
				return "direct", true
			}
			if wantLandings {
				mapped, ok := importedLdIDMap[orig]
				if !ok {
					return "", false
				}
				t, ex := ldByID[mapped]
				if !ex || !t.RemoteEnabled {
					return "", false
				}
				return mapped, true
			}
			t, ex := ldByID[orig]
			if !ex || !t.RemoteEnabled {
				return "", false
			}
			return orig, true
		}
		for i := range next.Services {
			s := &next.Services[i]
			if ref, hasRef := rawSvcLandingRef[s.ID]; hasRef {
				mappedPrimary, ok := resolveRef(ref.landingID)
				if !ok || mappedPrimary == "direct" {
					warnings = append(warnings, fmt.Sprintf("代理服务「%s」所绑定的落地节点 #%s 未一同导入或无有效远端，已回退为 direct 直连", s.Name, ref.landingID))
					s.LandingID = ""
					s.FailoverIDs = nil
					continue
				}
				s.LandingID = mappedPrimary
				remapped := make([]string, 0, len(ref.failoverIDs))
				seen := map[string]bool{mappedPrimary: true}
				for _, fid := range ref.failoverIDs {
					mID, ok2 := resolveRef(fid)
					if !ok2 {
						warnings = append(warnings, fmt.Sprintf("代理服务「%s」已跳过未一同导入或无效的兜底落地 #%s", s.Name, fid))
						continue
					}
					if seen[mID] || len(remapped) >= maxFailoverIDs {
						continue
					}
					seen[mID] = true
					remapped = append(remapped, mID)
				}
				s.FailoverIDs = remapped
				normalizeProxyService(s)
				reloadSB = true
			} else if wantLandings && !wantServices && mode == "replace" && s.LandingID != "" {
				// 仅覆盖导入了落地列表：核验完整生效链路（主落地 + 直接兜底 + BFS 级联下游落地），
				// 任何被引用落地远端发生变化均阻止静默改道；若主落地已不存在则安全回退 direct。
				if t, ok := ldByID[s.LandingID]; !ok || !t.RemoteEnabled {
					warnings = append(warnings, fmt.Sprintf("原有代理服务「%s」原绑定的落地 #%s 在新落地列表中不存在，已自动回退为 direct 直连", s.Name, s.LandingID))
					s.LandingID = ""
					s.FailoverIDs = nil
					reloadSB = true
				} else {
					checkedIDs := map[string]bool{}
					checkLandingRebind := func(cid, role string) {
						if cid == "" || cid == "direct" || checkedIDs[cid] {
							return
						}
						checkedIDs[cid] = true
						newL, hasNew := ldByID[cid]
						if !hasNew || !newL.RemoteEnabled {
							return
						}
						if oldL, hadOld := oldLdByID[cid]; hadOld && !sameLandingRemote(oldL, newL) {
							rebindConflicts = append(rebindConflicts, fmt.Sprintf("原有代理服务「%s」的%s落地 #%s（原 %s）在覆盖导入后远端将静默改为 %s；请同时导入「代理服务」、改用「合并导入」，或先调整该服务绑定", s.Name, role, cid, remoteDesc(oldL), remoteDesc(newL)))
						}
					}
					checkLandingRebind(s.LandingID, "主出口")
					if len(s.FailoverIDs) > 0 {
						kept := make([]string, 0, len(s.FailoverIDs))
						for _, fid := range s.FailoverIDs {
							if fid == "direct" {
								kept = append(kept, "direct")
								continue
							}
							if bt, ok2 := ldByID[fid]; ok2 && bt.RemoteEnabled {
								checkLandingRebind(fid, "兜底")
								kept = append(kept, fid)
							}
						}
						s.FailoverIDs = kept
					}
					// 进一步展开替换前后的完整 BFS 级联链路，防止间接级联节点被静默替换远端
					oldSvcProbe := *s
					oldSvcProbe.Enabled = true
					for _, cand := range resolveServiceFailoverChain(old, oldSvcProbe) {
						checkLandingRebind(cand.ID, "级联兜底")
					}
					newSvcProbe := *s
					newSvcProbe.Enabled = true
					for _, cand := range resolveServiceFailoverChain(next, newSvcProbe) {
						checkLandingRebind(cand.ID, "级联兜底")
					}
				}
			}
		}
		if wantLandings && !wantServices && mode == "replace" {
			// 若存在未迁移的历史落地入站（enabled && port>0），同样核验其直接及级联兜底链路，防止静默改道
			for _, oldL := range oldLandingsSnapshot {
				if !oldL.Enabled || !validPort(oldL.Port) || !oldL.RemoteEnabled {
					continue
				}
				newL, ok := ldByID[oldL.ID]
				if !ok || !newL.Enabled || !validPort(newL.Port) {
					continue
				}
				checked := map[string]bool{}
				checkChainNode := func(cid string) {
					if cid == "" || cid == "direct" || cid == oldL.ID || checked[cid] {
						return
					}
					checked[cid] = true
					oB, hadO := oldLdByID[cid]
					nB, hadN := ldByID[cid]
					if hadO && hadN && nB.RemoteEnabled && !sameLandingRemote(oB, nB) {
						rebindConflicts = append(rebindConflicts, fmt.Sprintf("历史落地入站「%s」(#%s)的级联兜底落地 #%s（原 %s）在覆盖导入后远端将静默改为 %s；请确认并完整同步后再导入", oldL.Name, oldL.ID, cid, remoteDesc(oB), remoteDesc(nB)))
					}
				}
				for _, cand := range resolveLandingFailoverChain(old, oldL) {
					checkChainNode(cand.ID)
				}
				for _, cand := range resolveLandingFailoverChain(next, newL) {
					checkChainNode(cand.ID)
				}
			}
		}
		if msg := validateAllServicesFailover(next); msg != "" {
			jerr(w, 400, msg)
			return
		}
	}

	// ---- 5. 消息提醒配置 ----
	if wantNotify {
		n := effectiveNotifyConfig(*b.Notify)
		n.Configured = true
		oldNotify := effectiveNotifyConfig(old.Notify)
		normBase := func(u string) string {
			u = strings.TrimRight(strings.TrimSpace(u), "/")
			if u == "" {
				return "https://api.telegram.org"
			}
			return strings.ToLower(u)
		}
		if strings.TrimSpace(n.TGBotToken) == "" {
			// 安全：仅在目标 API 端点未变化时才允许沿用本机旧 Bot Token，防止脱敏包把旧凭据发往新端点。
			if normBase(n.TGAPIBase) == normBase(oldNotify.TGAPIBase) {
				n.TGBotToken = oldNotify.TGBotToken
			} else if oldNotify.TGBotToken != "" {
				warnings = append(warnings, "配置包更改了 Telegram API 地址且不含 Bot Token，为防止凭据泄露未沿用本机旧 Token，已暂关闭 Telegram 通道")
				n.TGEnabled = false
			}
			if n.TGEnabled && n.TGBotToken == "" {
				n.TGEnabled = false
				warnings = append(warnings, "配置包不含 Telegram Bot Token，已暂关闭 Telegram 提醒通道")
			}
		}
		if strings.TrimSpace(n.SMTPPass) == "" {
			sameSMTP := strings.EqualFold(strings.TrimSpace(n.SMTPHost), strings.TrimSpace(oldNotify.SMTPHost)) &&
				n.SMTPPort == oldNotify.SMTPPort &&
				strings.TrimSpace(n.SMTPUser) == strings.TrimSpace(oldNotify.SMTPUser)
			if sameSMTP {
				n.SMTPPass = oldNotify.SMTPPass
			} else if oldNotify.SMTPPass != "" {
				warnings = append(warnings, "配置包更改了 SMTP 服务器或发信账号且不含密码，为防止凭据泄露未沿用本机旧密码，已暂关闭邮件通道")
				n.EmailEnabled = false
			}
		}
		if err := validateNotifyConfig(n); err != nil {
			jerr(w, 400, "消息提醒配置校验失败: "+err.Error())
			return
		}
		next.Notify = n
		appliedSections = append(appliedSections, "notify")
	}

	// ---- 6. 证书与 ACME 凭证 ----
	if wantCert {
		ce := b.Cert
		email := strings.TrimSpace(ce.AcmeEmail)
		if msg := validateAcmeEmail(email); msg != "" {
			jerr(w, 400, "导入的 ACME 邮箱非法: "+msg)
			return
		}
		apiKey := strings.TrimSpace(ce.DynuAPIKey)
		if msg := validateAcmeCred("dynu_api_key", apiKey); msg != "" {
			jerr(w, 400, "导入的 Dynu API Key 非法: "+msg)
			return
		}
		if email != "" && email != next.AcmeEmail {
			next.AcmeEmail = email
			writeAcmeConf = true
		}
		if apiKey != "" && apiKey != next.DynuAPIKey {
			next.DynuAPIKey = apiKey
			writeAcmeConf = true
		} else if apiKey == "" && !b.IncludesSecrets && ce.CertMode == "acme" {
			warnings = append(warnings, "配置包不含 Dynu API Key，已保留当前服务器已有凭证")
		}

		impMode := strings.ToLower(strings.TrimSpace(ce.CertMode))
		if impMode != "" && impMode != "acme" && impMode != "manual" {
			jerr(w, 400, "导入的证书模式必须为 acme 或 manual")
			return
		}
		if impMode == "manual" {
			if isDockerMode() {
				if strings.TrimSpace(ce.CertHostFullchain) != "" {
					next.CertHostFullchain = strings.TrimSpace(ce.CertHostFullchain)
				}
				if strings.TrimSpace(ce.CertHostPrivkey) != "" {
					next.CertHostPrivkey = strings.TrimSpace(ce.CertHostPrivkey)
				}
				if next.CertMode != "manual" {
					warnings = append(warnings, "已导入宿主机手动证书路径参考，但为保障当前面板 HTTPS 可用未自动切换证书模式，请在「证书管理」确认后切换")
				}
			} else {
				fc := strings.TrimSpace(ce.CertFullchain)
				pk := strings.TrimSpace(ce.CertPrivkey)
				if fc != "" && pk != "" {
					if err := validateCertPairFiles(fc, pk); err == nil {
						if next.CertMode != "manual" || next.CertFullchain != fc || next.CertPrivkey != pk {
							next.CertMode = "manual"
							next.CertFullchain = fc
							next.CertPrivkey = pk
							reloadSB = true
							reloadCaddy = true
							needPanelRestart = true
						}
					} else {
						warnings = append(warnings, "目标服务器未找到有效且未过期的手动证书文件，已保留当前可用证书模式")
					}
				}
			}
		} else if impMode == "acme" && next.CertMode != "acme" {
			trial := next
			trial.CertMode = "acme"
			certFile, keyFile := certPaths(trial)
			if err := validateCertPairFiles(certFile, keyFile); err == nil {
				next.CertMode = "acme"
				reloadSB = true
				reloadCaddy = true
				needPanelRestart = true
			} else {
				warnings = append(warnings, "已保存导入的 ACME 邮箱与 Dynu API Key，但目标机尚未签发有效 ACME 证书；请在「面板与证书」点击「签发并切换到 ACME」")
			}
		}
		appliedSections = append(appliedSections, "cert")
	}

	// ---- 7. 端口冲突检测与可选自动避让 ----
	if req.AutoResolvePorts {
		used := map[int]bool{22: true}
		if next.PanelPort > 0 {
			used[next.PanelPort] = true
		}
		if next.CaddyEnable == "true" {
			used[80] = true
			used[443] = true
		}
		// 先占住本机未在本次导入中的已启用服务和落地端口
		for _, s := range next.Services {
			if s.Enabled && !importedSvcIDs[s.ID] && validPort(s.Port) {
				used[s.Port] = true
			}
		}
		for _, l := range next.Landings {
			if l.Enabled && !importedLdIDs[l.ID] && validPort(l.Port) {
				used[l.Port] = true
			}
		}
		// 再为本次导入的代理服务和落地避让端口
		for i := range next.Services {
			s := &next.Services[i]
			if !s.Enabled || !importedSvcIDs[s.ID] {
				continue
			}
			if used[s.Port] {
				oldPort := s.Port
				s.Port = pickSplitLandingPort(used)
				portChanges = append(portChanges, importPortChange{
					Kind: "service", ID: s.ID, Name: s.Name, OldPort: oldPort, NewPort: s.Port,
				})
				warnings = append(warnings, fmt.Sprintf("代理服务「%s」端口 %d 冲突，已自动重分配为 %d", s.Name, oldPort, s.Port))
			} else {
				used[s.Port] = true
			}
		}
		for i := range next.Landings {
			l := &next.Landings[i]
			if !l.Enabled || !importedLdIDs[l.ID] {
				continue
			}
			if used[l.Port] {
				oldPort := l.Port
				l.Port = pickSplitLandingPort(used)
				portChanges = append(portChanges, importPortChange{
					Kind: "landing", ID: l.ID, Name: l.Name, OldPort: oldPort, NewPort: l.Port,
				})
				warnings = append(warnings, fmt.Sprintf("落地服务「%s」端口 %d 冲突，已自动重分配为 %d", l.Name, oldPort, l.Port))
			} else {
				used[l.Port] = true
			}
		}
		syncLegacyServiceFields(&next)
	}

	oldAPIPort := old.SingBoxAPIPort
	if hasActiveFailover(next) {
		ensureSingBoxAPIPort(&next)
		if next.SingBoxAPIPort != oldAPIPort {
			// 若面板端口与原 Clash API 端口冲突导致 API 端口重新分配，必须同步重载 sing-box
			// 释放旧端口，否则面板重启后无法绑定新端口且故障转移失联。
			reloadSB = true
		}
		secPlan.ensureAPI = true
	}

	impact := map[string]any{
		"added_services":    impactAddedSvc,
		"updated_services":  impactUpdatedSvc,
		"disabled_services": impactDisableSvc,
		"removed_services":  impactRemovedSvc,
		"added_landings":    impactAddedLd,
		"removed_landings":  impactRemovedLd,
	}

	conflictMsg := portConflicts(next)
	allConflicts := []string{}
	if conflictMsg != "" {
		allConflicts = append(allConflicts, strings.Split(conflictMsg, "; ")...)
	}
	if len(rebindConflicts) > 0 {
		allConflicts = append(allConflicts, rebindConflicts...)
	}
	if req.DryRun {
		if warnings == nil {
			warnings = []string{}
		}
		if portChanges == nil {
			portChanges = []importPortChange{}
		}
		jwrite(w, 200, map[string]any{
			"ok":           true,
			"dry_run":      true,
			"can_apply":    len(allConflicts) == 0,
			"mode":         mode,
			"conflicts":    allConflicts,
			"port_changes": portChanges,
			"warnings":     warnings,
			"impact":       impact,
			"summary": map[string]any{
				"sections":            appliedSections,
				"services_count":      importedSvcCount,
				"landings_count":      importedLdCount,
				"will_reload_singbox": reloadSB,
				"will_reload_caddy":   reloadCaddy,
				"will_restart_panel":  needPanelRestart,
			},
		})
		return
	}

	if len(rebindConflicts) > 0 {
		jerr(w, 400, strings.Join(rebindConflicts, "；"))
		return
	}
	if conflictMsg != "" {
		jerr(w, 400, "端口冲突: "+conflictMsg+"（可勾选「端口冲突时自动避让」或修改后再导入）")
		return
	}

	// ---- 8. 事务化写入 + 预检 + 服务重载 + 失败完整回滚 ----
	var acmeSnap fileSnapshot
	if writeAcmeConf {
		var snapErr error
		acmeSnap, snapErr = snapshot(acmeAccountConf)
		if snapErr != nil {
			jerr(w, 500, "快照 ACME 账户配置失败: "+snapErr.Error())
			return
		}
	}

	var genPaths []string
	if reloadSB {
		genPaths = append(genPaths, serviceSingBoxPath)
	}
	if reloadCaddy {
		genPaths = append(genPaths, serviceCaddyPath)
	}

	txErr := applyConfigTransaction(next, func() error {
		if err := secPlan.apply(); err != nil {
			return err
		}
		if writeAcmeConf {
			if err := writeAcmeAccountConf(next); err != nil {
				return err
			}
		}
		return nil
	}, func() error {
		if !reloadSB && !reloadCaddy {
			return nil
		}
		return applyProxyProcessesForCurrentConfig(reloadSB, reloadCaddy)
	}, genPaths)

	if txErr != nil {
		if writeAcmeConf {
			if rerr := acmeSnap.restore(); rerr != nil {
				txErr = errors.Join(txErr, fmt.Errorf("恢复 ACME 账户配置失败: %w", rerr))
			}
		}
		jerr(w, 500, "导入应用失败: "+txErr.Error())
		return
	}

	if wantLandings || wantServices {
		failoverMgr.NotifyConfigChanged()
	}
	fwSync := syncFirewallForConfigChange(old, next)
	if credChanged {
		credEpoch.Add(1)
	}
	if needSessionClear {
		sessionDeleteAll()
		clearSessionCookie(w, old.URLPath)
	}
	if warnings == nil {
		warnings = []string{}
	}
	if portChanges == nil {
		portChanges = []importPortChange{}
	}

	resp := map[string]any{
		"ok":           true,
		"mode":         mode,
		"port_changes": portChanges,
		"warnings":     warnings,
		"impact":       impact,
		"summary": map[string]any{
			"sections":       appliedSections,
			"services_count": importedSvcCount,
			"landings_count": importedLdCount,
			"reloaded_sb":    reloadSB,
			"reloaded_caddy": reloadCaddy,
		},
	}
	if fwSync != nil {
		resp["firewall"] = fwSync
	}
	if needPanelRestart {
		newURL := fmt.Sprintf("https://%s:%d%s", next.Domain, next.PanelPort, next.URLPath)
		scheduleSelfRestart(3)
		resp["restart_in"] = 3
		resp["new_url"] = newURL
		resp["msg"] = "配置已导入并生效；面板访问设置或账号已变更，将在 3 秒后重启并跳转。"
	} else {
		resp["msg"] = "配置与节点已导入并生效。"
	}
	jwrite(w, 200, resp)
}
