package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupTransferFixture(t *testing.T) (mockDir string) {
	t.Helper()
	landingFixture(t)
	dir, _ := installMockSystemBinaries(t)
	oldSB, oldCaddy, oldAcme := serviceSingBoxPath, serviceCaddyPath, acmeAccountConf
	serviceSingBoxPath = filepath.Join(dir, "sing-box.json")
	serviceCaddyPath = filepath.Join(dir, "Caddyfile")
	acmeAccountConf = filepath.Join(dir, "account.conf")
	t.Cleanup(func() {
		serviceSingBoxPath = oldSB
		serviceCaddyPath = oldCaddy
		acmeAccountConf = oldAcme
	})
	return dir
}

func seedRichServerState(t *testing.T) {
	t.Helper()
	hash, err := genBcrypt("old-admin-secret")
	if err != nil {
		t.Fatal(err)
	}
	ssKey := "AAAAAAAAAAAAAAAAAAAAAA=="
	c := Config{
		Domain:             "your-domain.com",
		ServerIP:           "203.0.113.10",
		PanelPort:          23456,
		PanelTitle:         "AlphaNode",
		URLPath:            "/alpha/",
		AdminUser:          "opsadmin",
		AdminPassHash:      hash,
		SessionHours:       12,
		LoginLockThreshold: 6,
		LoginLockMinutes:   15,
		SSPort:             23457,
		SSMethod:           "2022-blake3-aes-128-gcm",
		AnyTLSPort:         23458,
		SocksPort:          23459,
		NaivePort:          23460,
		DisguisePanel:      "page",
		DisguiseNaive:      "proxy:https://example.com",
		SvcSSEnabled:       "true",
		SvcAnyTLSEnabled:   "true",
		SvcSocksEnabled:    "false",
		SvcNaiveEnabled:    "true",
		ServicesSchema:     1,
		ServiceNextID:      2,
		Services: []ProxyService{
			{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 23458},
			{ID: "naive", Type: "naive", Name: "NaiveProxy", Enabled: true, Port: 23460},
			{ID: "ss", Type: "ss", Name: "Shadowsocks", Enabled: true, Port: 23457, Method: "2022-blake3-aes-128-gcm"},
			{ID: "socks", Type: "socks", Name: "SOCKS5", Enabled: false, Port: 23459},
			{ID: "1", Type: "anytls", Name: "AnyTLS 专线", Enabled: true, Port: 24800},
		},
		CaddyEnable:    "true",
		LandingsSchema: 3,
		LandingNextID:  3,
		Landings: []LandingService{
			{
				ID:            "1",
				Name:          "香港主线",
				Enabled:       true,
				Port:          23461,
				RemoteEnabled: true,
				RemoteType:    "ss",
				RemoteSS:      RemoteSS{Host: "203.0.113.20", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: ssKey},
				RemoteSocks:   RemoteSocks{Host: "203.0.113.21", Port: 1080, User: "suser", Password: "spass"},
				FailoverIDs:   []string{"2", "direct"},
			},
			{
				ID:            "2",
				Name:          "日本备用",
				Enabled:       false,
				Port:          23462,
				RemoteEnabled: true,
				RemoteType:    "socks",
				RemoteSocks:   RemoteSocks{Host: "203.0.113.22", Port: 1081, User: "jpuser", Password: "jppass"},
			},
		},
		Notify: NotifyConfig{
			Configured:   true,
			Enabled:      true,
			OnFailover:   true,
			OnService:    true,
			OnCertExpiry: true,
			OnLoginLock:  true,
			OnUpgrade:    false,
			CertDaysWarn: 21,
			TGEnabled:    true,
			TGBotToken:   "123456:TEST_TG_TOKEN",
			TGChatID:     "-100123456789",
			EmailEnabled: true,
			SMTPHost:     "smtp.example.com",
			SMTPPort:     465,
			SMTPTLS:      "ssl",
			SMTPUser:     "bot@example.com",
			SMTPPass:     "TEST_SMTP_SECRET",
			EmailFrom:    "bot@example.com",
			EmailTo:      "ops@example.com",
		},
		BackupKeep: 7,
		CertMode:   "acme",
		CertDir:    defCertDir,
		DynuAPIKey: "TEST_DYNU_API_KEY",
		AcmeEmail:  "admin@your-domain.com",
		DBPath:     configGet().DBPath,
	}
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	secrets := strings.Join([]string{
		"SS_METHOD=2022-blake3-aes-128-gcm",
		"SS_KEY=" + ssKey,
		"ANYTLS_PASS=at-main-pass",
		"ANYTLS_UUID=11111111-1111-4111-8111-111111111111",
		"SOCKS_USER=skuser",
		"SOCKS_PASS=skpass",
		"NAIVE_USER=nvuser",
		"NAIVE_PASS=nvpass",
		"SVC_1_PASS=at-extra-pass",
		"SVC_1_UUID=22222222-2222-4222-8222-222222222222",
		"LANDING_1_PASS=ld1-pass",
		"LANDING_1_UUID=33333333-3333-4333-8333-333333333333",
		"LANDING_2_PASS=ld2-pass",
		"LANDING_2_UUID=44444444-4444-4444-8444-444444444444",
		"",
	}, "\n")
	if err := atomicWrite(secretsPath, []byte(secrets)); err != nil {
		t.Fatal(err)
	}
}

func TestConfigOverviewAndExportModes(t *testing.T) {
	setupTransferFixture(t)
	seedRichServerState(t)

	// 1. GET /api/config/overview 绝不泄露任何敏感明文凭证
	wOv := serviceRequest(configOverviewHandler, "GET", "")
	if wOv.Code != 200 {
		t.Fatalf("overview 失败: %d %s", wOv.Code, wOv.Body.String())
	}
	ovBody := wOv.Body.String()
	for _, secret := range []string{"TEST_TG_TOKEN", "TEST_SMTP_SECRET", "TEST_DYNU_API_KEY", "at-main-pass", "at-extra-pass", "ld1-pass", "old-admin-secret", "$2a$"} {
		if strings.Contains(ovBody, secret) {
			t.Fatalf("overview 响应泄露了敏感值 %q: %s", secret, ovBody)
		}
	}
	var ov map[string]any
	if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov["services"].([]any)) != 5 || len(ov["landings"].([]any)) != 2 {
		t.Fatalf("overview 数量不符: %+v", ov)
	}

	// 2. 空勾选导出应返回 400
	wEmpty := serviceRequest(configExportHandler, "POST", `{"select_all":false}`)
	if wEmpty.Code != 400 {
		t.Fatalf("空勾选导出应被拒绝: %d %s", wEmpty.Code, wEmpty.Body.String())
	}

	// 3. 全选导出（含凭证）
	wAll := serviceRequest(configExportHandler, "POST", `{"select_all":true,"include_secrets":true}`)
	if wAll.Code != 200 {
		t.Fatalf("全选导出失败: %d %s", wAll.Code, wAll.Body.String())
	}
	if cc := wAll.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("导出响应缺少 Cache-Control: no-store，got %q", cc)
	}
	var expAll struct {
		OK       bool              `json:"ok"`
		Filename string            `json:"filename"`
		Bundle   configBundle      `json:"bundle"`
		URIs     []exportedURIItem `json:"uris"`
	}
	if err := json.Unmarshal(wAll.Body.Bytes(), &expAll); err != nil {
		t.Fatal(err)
	}
	if expAll.Bundle.Format != configBundleFormat || expAll.Bundle.SchemaVersion != 1 || !expAll.Bundle.IncludesSecrets {
		t.Fatalf("导出元信息异常: %+v", expAll.Bundle)
	}
	if len(expAll.Bundle.Services) != 5 || len(expAll.Bundle.Landings) != 2 {
		t.Fatalf("全选导出节点数量不对: svcs=%d lds=%d", len(expAll.Bundle.Services), len(expAll.Bundle.Landings))
	}
	if expAll.Bundle.Notify == nil || expAll.Bundle.Notify.TGBotToken != "123456:TEST_TG_TOKEN" || expAll.Bundle.Notify.SMTPPass != "TEST_SMTP_SECRET" {
		t.Fatalf("全选导出提醒凭据缺失: %+v", expAll.Bundle.Notify)
	}
	if expAll.Bundle.Cert == nil || expAll.Bundle.Cert.DynuAPIKey != "TEST_DYNU_API_KEY" {
		t.Fatalf("全选导出证书凭据缺失: %+v", expAll.Bundle.Cert)
	}
	if expAll.Bundle.SettingsAccess == nil || !validBcryptHash(expAll.Bundle.SettingsAccess.AdminPassHash) {
		t.Fatalf("全选导出管理员密码哈希异常: %+v", expAll.Bundle.SettingsAccess)
	}
	// 启用节点共 4 个代理（anytls/naive/ss/svc-1）+ 1 个启用落地（#1）= 5 条 URI
	if len(expAll.URIs) != 5 {
		t.Fatalf("预期导出 5 条启用节点 URI，实际 %d: %+v", len(expAll.URIs), expAll.URIs)
	}

	// 4. 按项精选导出 + 脱敏模式（include_secrets: false）
	wSel := serviceRequest(configExportHandler, "POST", `{"select_all":false,"include_secrets":false,"sections":["settings_basic","notify","cert"],"service_ids":["1"],"landing_ids":["1"]}`)
	if wSel.Code != 200 {
		t.Fatalf("精选脱敏导出失败: %d %s", wSel.Code, wSel.Body.String())
	}
	var expSel struct {
		Bundle configBundle      `json:"bundle"`
		URIs   []exportedURIItem `json:"uris"`
	}
	if err := json.Unmarshal(wSel.Body.Bytes(), &expSel); err != nil {
		t.Fatal(err)
	}
	if expSel.Bundle.IncludesSecrets {
		t.Fatalf("脱敏导出 includes_secrets 应为 false")
	}
	if len(expSel.Bundle.Services) != 1 || expSel.Bundle.Services[0].ID != "1" || expSel.Bundle.Services[0].Pass != "" {
		t.Fatalf("精选服务脱敏异常: %+v", expSel.Bundle.Services)
	}
	if len(expSel.Bundle.Landings) != 1 || expSel.Bundle.Landings[0].ID != "1" || expSel.Bundle.Landings[0].Password != "" || expSel.Bundle.Landings[0].RemoteSS.Password != "" {
		t.Fatalf("精选落地脱敏异常: %+v", expSel.Bundle.Landings)
	}
	if expSel.Bundle.SettingsAccess != nil {
		t.Fatalf("未勾选 settings_access 不应导出")
	}
	if expSel.Bundle.Notify.TGBotToken != "" || expSel.Bundle.Notify.SMTPPass != "" || expSel.Bundle.Cert.DynuAPIKey != "" {
		t.Fatalf("脱敏模式不应包含密钥")
	}
	if len(expSel.URIs) != 0 {
		t.Fatalf("脱敏模式不应输出含凭证 URI: %+v", expSel.URIs)
	}
}

func TestConfigImportFullReplaceRestore(t *testing.T) {
	setupTransferFixture(t)
	seedRichServerState(t)

	// 先全选导出源服务器配置包
	wExp := serviceRequest(configExportHandler, "POST", `{"select_all":true,"include_secrets":true}`)
	if wExp.Code != 200 {
		t.Fatalf("导出失败: %d %s", wExp.Code, wExp.Body.String())
	}
	var exp struct {
		Bundle configBundle `json:"bundle"`
	}
	_ = json.Unmarshal(wExp.Body.Bytes(), &exp)

	// 模拟一台刚重装好的全新目标服务器（端口/路径/密码/节点完全空白或初始值）
	freshHash, _ := genBcrypt("fresh-install-pass")
	freshCfg := Config{
		Domain:             "new-domain.com",
		ServerIP:           "203.0.113.99",
		PanelPort:          15608,
		PanelTitle:         "ANS-GO 管理面板",
		URLPath:            "/fresh/",
		AdminUser:          "admin",
		AdminPassHash:      freshHash,
		SessionHours:       8,
		LoginLockThreshold: 5,
		LoginLockMinutes:   10,
		SSPort:             11111,
		SSMethod:           "2022-blake3-aes-128-gcm",
		AnyTLSPort:         11112,
		SocksPort:          11113,
		NaivePort:          11114,
		DisguisePanel:      "proxy:https://example.com",
		DisguiseNaive:      "proxy:https://example.com",
		SvcSSEnabled:       "false",
		SvcAnyTLSEnabled:   "false",
		SvcSocksEnabled:    "false",
		SvcNaiveEnabled:    "false",
		CaddyEnable:        "true",
		CertMode:           "acme",
		CertDir:            defCertDir,
		BackupKeep:         5,
		DBPath:             configGet().DBPath,
	}
	if err := configSet(freshCfg); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(secretsPath, []byte("SVC_99_PASS=stale-secret\nLANDING_99_PASS=stale-ld\n")); err != nil {
		t.Fatal(err)
	}

	// 一键全选覆盖恢复
	reqBytes, _ := json.Marshal(configImportRequest{
		Bundle:    &exp.Bundle,
		Mode:      "replace",
		SelectAll: true,
	})
	wImp := serviceRequest(configImportHandler, "POST", string(reqBytes))
	if wImp.Code != 200 {
		t.Fatalf("一键全选恢复失败: %d %s", wImp.Code, wImp.Body.String())
	}
	var impResp map[string]any
	_ = json.Unmarshal(wImp.Body.Bytes(), &impResp)
	if impResp["restart_in"] == nil || !strings.Contains(impResp["new_url"].(string), ":23456/alpha/") {
		t.Fatalf("面板端口/路径变更应安排自重启并返回新地址: %+v", impResp)
	}

	got := configGet()
	if got.PanelTitle != "AlphaNode" || got.PanelPort != 23456 || got.URLPath != "/alpha/" || got.AdminUser != "opsadmin" || got.ServerIP != "203.0.113.10" {
		t.Fatalf("面板设置未完整恢复: %+v", got)
	}
	if !cmpBcrypt(got.AdminPassHash, "old-admin-secret") {
		t.Fatalf("管理员密码哈希未正确恢复")
	}
	if len(got.Services) != 5 || got.SvcAnyTLSEnabled != "true" || got.SvcSocksEnabled != "false" {
		t.Fatalf("代理服务未完整恢复: %+v", got.Services)
	}
	if len(got.Landings) != 2 || len(got.Landings[0].FailoverIDs) != 2 || got.Landings[0].FailoverIDs[0] != "2" {
		t.Fatalf("落地及故障转移未完整恢复: %+v", got.Landings)
	}
	if !got.Notify.TGEnabled || got.Notify.TGBotToken != "123456:TEST_TG_TOKEN" || got.Notify.SMTPPass != "TEST_SMTP_SECRET" {
		t.Fatalf("提醒配置未完整恢复: %+v", got.Notify)
	}
	if got.DynuAPIKey != "TEST_DYNU_API_KEY" || got.AcmeEmail != "admin@your-domain.com" {
		t.Fatalf("ACME 凭证未完整恢复: %+v", got)
	}

	secMap := readAllSecretsMap()
	if secMap["ANYTLS_PASS"] != "at-main-pass" || secMap["SVC_1_PASS"] != "at-extra-pass" || secMap["LANDING_1_PASS"] != "ld1-pass" || secMap["LANDING_2_PASS"] != "ld2-pass" {
		t.Fatalf("secrets.env 凭证恢复不完整: %+v", secMap)
	}
	if secMap["SINGBOX_API_SECRET"] == "" {
		t.Fatalf("带故障转移的恢复应自动生成 SINGBOX_API_SECRET")
	}
	if _, exists := secMap["LANDING_99_PASS"]; exists {
		t.Fatalf("replace 模式应清理已被移除的旧落地密钥")
	}
	if _, exists := secMap["SVC_99_PASS"]; exists {
		t.Fatalf("replace 模式应清理已被移除的旧扩展服务密钥")
	}
	acmeRaw, err := os.ReadFile(acmeAccountConf)
	if err != nil || !strings.Contains(string(acmeRaw), "DYNU_API_KEY='TEST_DYNU_API_KEY'") {
		t.Fatalf("account.conf 未同步写入 Dynu API Key: err=%v raw=%q", err, string(acmeRaw))
	}
}

func TestConfigImportMergeRemapDryRunAndAutoPorts(t *testing.T) {
	setupTransferFixture(t)
	seedRichServerState(t)

	// 导出包含额外服务 #1 (:24800) 和落地 #1 (:23461 -> failover ["2","direct"]) + #2 (:23462)
	wExp := serviceRequest(configExportHandler, "POST", `{"select_all":false,"include_secrets":true,"service_ids":["1"],"landing_ids":["1","2"]}`)
	if wExp.Code != 200 {
		t.Fatalf("导出失败: %d %s", wExp.Code, wExp.Body.String())
	}
	var exp struct {
		Bundle configBundle `json:"bundle"`
	}
	_ = json.Unmarshal(wExp.Body.Bytes(), &exp)

	// 当前服务器已存在 :24800 与 :23461 -> merge 且不自动避让，先做 dry_run 应返回 can_apply=false 且不改盘
	dryConflict, _ := json.Marshal(configImportRequest{
		Bundle:           &exp.Bundle,
		Mode:             "merge",
		DryRun:           true,
		AutoResolvePorts: false,
		SelectAll:        true,
	})
	wDry1 := serviceRequest(configImportHandler, "POST", string(dryConflict))
	if wDry1.Code != 200 {
		t.Fatalf("dry_run 失败: %d %s", wDry1.Code, wDry1.Body.String())
	}
	var d1 struct {
		CanApply  bool     `json:"can_apply"`
		Conflicts []string `json:"conflicts"`
	}
	_ = json.Unmarshal(wDry1.Body.Bytes(), &d1)
	if d1.CanApply || len(d1.Conflicts) == 0 {
		t.Fatalf("dry_run 应检测到端口冲突: %+v", d1)
	}
	if len(configGet().Services) != 5 || len(configGet().Landings) != 2 {
		t.Fatalf("dry_run 不得修改现有配置")
	}

	// 开启 auto_resolve_ports 后正式 merge 导入
	mergeReq, _ := json.Marshal(configImportRequest{
		Bundle:           &exp.Bundle,
		Mode:             "merge",
		DryRun:           false,
		AutoResolvePorts: true,
		SelectAll:        true,
	})
	wMerge := serviceRequest(configImportHandler, "POST", string(mergeReq))
	if wMerge.Code != 200 {
		t.Fatalf("merge 自动避让端口导入失败: %d %s", wMerge.Code, wMerge.Body.String())
	}
	var mr struct {
		PortChanges []importPortChange `json:"port_changes"`
		Warnings    []string           `json:"warnings"`
	}
	_ = json.Unmarshal(wMerge.Body.Bytes(), &mr)
	if len(mr.PortChanges) < 2 {
		t.Fatalf("预期至少 2 个端口自动重分配（服务 24800 + 落地 23461），got %+v", mr.PortChanges)
	}
	got := configGet()
	if len(got.Services) != 6 || len(got.Landings) != 4 {
		t.Fatalf("merge 应保留原有并追加，预期 6 服务 4 落地，got svcs=%d lds=%d", len(got.Services), len(got.Landings))
	}
	// 新导入的落地应分配为 #3 和 #4，且 #3 的 failover_ids 应重映射为 ["4", "direct"]！
	ld3 := got.Landings[2]
	ld4 := got.Landings[3]
	if ld3.ID != "3" || ld4.ID != "4" {
		t.Fatalf("merge 落地新 ID 不符: %s %s", ld3.ID, ld4.ID)
	}
	if len(ld3.FailoverIDs) != 2 || ld3.FailoverIDs[0] != "4" || ld3.FailoverIDs[1] != "direct" {
		t.Fatalf("merge 落地故障转移 ID 重映射错误: %+v", ld3.FailoverIDs)
	}
	if msg := portConflicts(got); msg != "" {
		t.Fatalf("merge 完成后不应存在任何端口冲突: %s", msg)
	}

	// 仅选导入落地 #1（不选其依赖的 #2）：应自动跳过悬空引用 #2 并产出告警
	partialReq, _ := json.Marshal(configImportRequest{
		Bundle:           &exp.Bundle,
		Mode:             "merge",
		AutoResolvePorts: true,
		LandingIDs:       []string{"1"},
	})
	wPart := serviceRequest(configImportHandler, "POST", string(partialReq))
	if wPart.Code != 200 {
		t.Fatalf("部分落地导入失败: %d %s", wPart.Code, wPart.Body.String())
	}
	if !strings.Contains(wPart.Body.String(), "已跳过未一同导入的兜底节点 #2") {
		t.Fatalf("缺少跳过悬空兜底节点告警: %s", wPart.Body.String())
	}
}

func TestConfigImportDesensitizedAndRollbackSafety(t *testing.T) {
	dir := setupTransferFixture(t)
	seedRichServerState(t)

	// 1. 脱敏导出再导入：保留当前敏感凭据、自动生成缺失节点密钥并安全降级缺少密码的远端
	wExp := serviceRequest(configExportHandler, "POST", `{"select_all":true,"include_secrets":false}`)
	if wExp.Code != 200 {
		t.Fatalf("脱敏导出失败: %d %s", wExp.Code, wExp.Body.String())
	}
	var exp struct {
		Bundle configBundle `json:"bundle"`
	}
	_ = json.Unmarshal(wExp.Body.Bytes(), &exp)

	impDesens, _ := json.Marshal(configImportRequest{
		Bundle:    &exp.Bundle,
		Mode:      "replace",
		SelectAll: true,
	})
	wImp := serviceRequest(configImportHandler, "POST", string(impDesens))
	if wImp.Code != 200 {
		t.Fatalf("脱敏配置包导入失败: %d %s", wImp.Code, wImp.Body.String())
	}
	got := configGet()
	if !cmpBcrypt(got.AdminPassHash, "old-admin-secret") {
		t.Fatalf("脱敏包导入不应清空原管理员密码")
	}
	if got.Notify.TGBotToken != "123456:TEST_TG_TOKEN" || got.DynuAPIKey != "TEST_DYNU_API_KEY" {
		t.Fatalf("脱敏包导入应保留本机已有敏感凭据")
	}
	if got.Landings[0].RemoteEnabled {
		t.Fatalf("脱敏包无远端密码时落地应安全降级为 direct")
	}

	// 2. 注入与非法字段拦截
	badCases := []string{
		`{"bundle":{"format":"wrong","schema_version":1},"select_all":true}`,
		`{"bundle":{"format":"ansgo-config-bundle","schema_version":99},"select_all":true}`,
		`{"bundle":{"format":"ansgo-config-bundle","schema_version":1,"settings_basic":{"disguise_panel":"proxy:https://example.com { respond 200 }"}},"select_all":true}`,
		`{"bundle":{"format":"ansgo-config-bundle","schema_version":1,"settings_access":{"admin_pass_hash":"PLACEHOLDER"}},"select_all":true}`,
		`{"bundle":{"format":"ansgo-config-bundle","schema_version":1,"cert":{"dynu_api_key":"bad;rm -rf /"}},"select_all":true}`,
	}
	for _, bc := range badCases {
		w := serviceRequest(configImportHandler, "POST", bc)
		if w.Code != 400 {
			t.Fatalf("非法导入体应返回 400 (%s)，实际 %d %s", bc, w.Code, w.Body.String())
		}
	}

	// 3. 事务失败完整回滚（ansgo-genconf 返回失败时，panel.json、secrets.env、account.conf 全部还原）
	beforeCfg := configGet()
	beforeSec, _ := os.ReadFile(secretsPath)
	_ = atomicWrite(acmeAccountConf, []byte("DYNU_API_KEY='BEFORE_KEY'\n"))

	// 令 mock ansgo-genconf 失败
	t.Setenv("MOCK_GENCONF_FAIL", "1")
	failBundle := configBundle{
		Format:          configBundleFormat,
		SchemaVersion:   1,
		IncludesSecrets: true,
		Sections:        []string{"services", "cert"},
		Services: []exportedService{
			{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 25555, Pass: "should-rollback-pass"},
		},
		Cert: &exportedCertConfig{
			CertMode:   "acme",
			AcmeEmail:  "rollback@your-domain.com",
			DynuAPIKey: "SHOULD_ROLLBACK_KEY",
		},
	}
	failReq, _ := json.Marshal(configImportRequest{
		Bundle:    &failBundle,
		Mode:      "replace",
		SelectAll: true,
	})
	wFail := serviceRequest(configImportHandler, "POST", string(failReq))
	if wFail.Code != 500 {
		t.Fatalf("genconf 失败时应返回 500: %d %s", wFail.Code, wFail.Body.String())
	}
	afterCfg := configGet()
	afterSec, _ := os.ReadFile(secretsPath)
	afterAcme, _ := os.ReadFile(acmeAccountConf)
	if afterCfg.AnyTLSPort != beforeCfg.AnyTLSPort || afterCfg.DynuAPIKey != beforeCfg.DynuAPIKey {
		t.Fatalf("失败后 panel.json 未回滚: before=%+v after=%+v", beforeCfg, afterCfg)
	}
	if string(afterSec) != string(beforeSec) {
		t.Fatalf("失败后 secrets.env 未回滚")
	}
	if string(afterAcme) != "DYNU_API_KEY='BEFORE_KEY'\n" {
		t.Fatalf("失败后 account.conf 未回滚: %q", string(afterAcme))
	}
	_ = dir
}

func TestConfigImportRouteAuthAndLargePayloadLimit(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()

	// 未鉴权请求全部 401
	for _, ep := range []struct{ method, path string }{
		{"GET", "/admin/api/config/overview"},
		{"POST", "/admin/api/config/export"},
		{"POST", "/admin/api/config/import"},
	} {
		w := httptest.NewRecorder()
		rootHandler(w, httptest.NewRequest(ep.method, ep.path, strings.NewReader(`{}`)))
		if w.Code != 401 {
			t.Fatalf("未鉴权 %s %s 应返回 401，实际 %d", ep.method, ep.path, w.Code)
		}
	}

	// 大于 64KB 但小于 2MB 的 dry_run 导入体可通过 rootHandler 放行
	padding := strings.Repeat(" ", 80*1024)
	largeBody := `{"dry_run":true,"select_all":true,"bundle":{"format":"ansgo-config-bundle","schema_version":1,"sections":["settings_basic"],"settings_basic":{"panel_title":"LargePayload"}}}` + padding
	req := httptest.NewRequest("POST", "/admin/api/config/import", strings.NewReader(largeBody))
	req.Header.Set("Cookie", "bv_sess="+cookie)
	w := httptest.NewRecorder()
	rootHandler(w, req)
	if w.Code != 200 {
		t.Fatalf("80KB 导入体应被允许，实际 %d %s", w.Code, w.Body.String())
	}

	// 超过 2MB 应返回 400
	tooLarge := `{"dry_run":true,"bundle":{"format":"ansgo-config-bundle","schema_version":1}}` + strings.Repeat(" ", maxImportBodyBytes+1024)
	req2 := httptest.NewRequest("POST", "/admin/api/config/import", strings.NewReader(tooLarge))
	req2.Header.Set("Cookie", "bv_sess="+cookie)
	w2 := httptest.NewRecorder()
	rootHandler(w2, req2)
	if w2.Code != 400 {
		t.Fatalf("超过 2MB 的导入体应返回 400，实际 %d %s", w2.Code, w2.Body.String())
	}
}
