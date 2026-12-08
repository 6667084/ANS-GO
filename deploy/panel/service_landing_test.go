package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestPureOutboundLandingAndServiceBindingCRUD(t *testing.T) {
	landingFixture(t)
	dir, _ := installMockSystemBinaries(t)
	oldSB, oldCaddy := serviceSingBoxPath, serviceCaddyPath
	serviceSingBoxPath = filepath.Join(dir, "sing-box.json")
	serviceCaddyPath = filepath.Join(dir, "Caddyfile")
	t.Cleanup(func() {
		serviceSingBoxPath = oldSB
		serviceCaddyPath = oldCaddy
	})
	mockFWEnv(t, func(string) (string, error) { return "", os.ErrNotExist }, func(string, ...string) (string, string, error) {
		return "", "", os.ErrNotExist
	})

	c := configGet()
	c.CaddyEnable = "false"
	c.SvcAnyTLSEnabled = "true"
	c.SvcSSEnabled = "true"
	c.SvcNaiveEnabled = "true"
	c.SvcSocksEnabled = "false"
	c.Landings = nil
	c.LandingsSchema = 4
	c.LandingNextID = 1
	migrateServices(&c)
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretsPath, []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretsBatch(nil, nil, []secretKV{
		{"SS_METHOD", "2022-blake3-aes-128-gcm"},
		{"SS_KEY", "AAAAAAAAAAAAAAAAAAAAAA=="},
		{"ANYTLS_PASS", "at-pass"},
		{"ANYTLS_UUID", "11111111-2222-4333-8444-555555555555"},
		{"NAIVE_USER", "nvuser"},
		{"NAIVE_PASS", "nvpass"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 创建纯出站 SS 落地（不传 port/password，enabled=false, remote_enabled=true）
	wL1 := fwReq(landingsHandler, "POST", `{
		"name":"香港落地",
		"enabled":false,
		"remote_enabled":true,
		"remote_type":"ss",
		"remote_ss":{"host":"203.0.113.10","port":8388,"method":"2022-blake3-aes-128-gcm","password":"AAAAAAAAAAAAAAAAAAAAAA=="}
	}`)
	if wL1.Code != 200 {
		t.Fatalf("创建纯出站 SS 落地失败: %d %s", wL1.Code, wL1.Body.String())
	}
	var l1Resp struct {
		Landing map[string]any `json:"landing"`
	}
	_ = json.Unmarshal(wL1.Body.Bytes(), &l1Resp)
	if l1Resp.Landing["id"] != "1" || l1Resp.Landing["port"].(float64) != 0 {
		t.Fatalf("纯出站落地不应分配入站端口: %+v", l1Resp.Landing)
	}
	rawSec, _ := os.ReadFile(secretsPath)
	if strings.Contains(string(rawSec), "LANDING_1_PASS=") {
		t.Fatalf("纯出站落地不应写入多余 LANDING_1_PASS 密钥:\n%s", string(rawSec))
	}

	// 2. 创建纯出站 SOCKS5 落地 #2
	wL2 := fwReq(landingsHandler, "POST", `{
		"name":"日本备用",
		"enabled":false,
		"remote_enabled":true,
		"remote_type":"socks",
		"remote_socks":{"host":"203.0.113.20","port":1080,"user":"u2","password":"p2"}
	}`)
	if wL2.Code != 200 {
		t.Fatalf("创建纯出站 SOCKS5 落地失败: %d %s", wL2.Code, wL2.Body.String())
	}

	// 3. NaiveProxy 固定直连，绑定落地应被 400 拒绝
	wBadNaive := fwReq(serviceUpdateHandler, "POST", `{"id":"naive","landing_id":"1"}`)
	if wBadNaive.Code != 400 {
		t.Fatalf("NaiveProxy 绑定落地应被拒绝，got %d %s", wBadNaive.Code, wBadNaive.Body.String())
	}

	// 4. AnyTLS 代理服务直接绑定主落地 #1 + 兜底 [#2, direct]
	wBind := fwReq(serviceUpdateHandler, "POST", `{"id":"anytls","landing_id":"1","failover_ids":["2","direct"]}`)
	if wBind.Code != 200 {
		t.Fatalf("AnyTLS 绑定主/备落地失败: %d %s", wBind.Code, wBind.Body.String())
	}
	cur := configGet()
	if cur.SingBoxAPIPort == 0 {
		t.Fatalf("代理服务启用故障转移后应自动分配 SingBoxAPIPort")
	}
	if _, ok := readAllSecretsMap()["SINGBOX_API_SECRET"]; !ok {
		t.Fatalf("代理服务启用故障转移后应自动生成 SINGBOX_API_SECRET")
	}
	var bindResp struct {
		Service map[string]any `json:"service"`
	}
	_ = json.Unmarshal(wBind.Body.Bytes(), &bindResp)
	if bindResp.Service["landing_id"] != "1" || bindResp.Service["landing_name"] != "香港落地" || bindResp.Service["remote_via"] != "ss-landing" {
		t.Fatalf("serviceToMap 缺少绑定落地字段: %+v", bindResp.Service)
	}

	// 5. 已被代理服务引用的落地 #1 和 #2 禁止删除，且 /api/landings 返回 used_by
	for _, id := range []string{"1", "2"} {
		wDel := fwReq(landingDeleteHandler, "POST", `{"id":"`+id+`"}`)
		if wDel.Code != 400 {
			t.Fatalf("被代理服务引用的落地 #%s 禁止删除，got %d %s", id, wDel.Code, wDel.Body.String())
		}
	}
	wList := fwReq(landingsHandler, "GET", "")
	bodyList := wList.Body.String()
	if !strings.Contains(bodyList, `"name":"AnyTLS"`) || !strings.Contains(bodyList, `"role":"primary"`) || !strings.Contains(bodyList, `"role":"failover"`) {
		t.Fatalf("GET /api/landings 应展示引用服务 used_by（含 primary 与 failover）: %s", bodyList)
	}

	// 6. 编辑被引用落地 #1 的远端地址应触发 sing-box 重启（restarted=true）
	wEditL1 := fwReq(landingUpdateHandler, "POST", `{"id":"1","remote_ss":{"host":"203.0.113.11","port":8388,"method":"2022-blake3-aes-128-gcm","password":"AAAAAAAAAAAAAAAAAAAAAA=="}}`)
	if wEditL1.Code != 200 {
		t.Fatalf("更新落地 #1 失败: %d %s", wEditL1.Code, wEditL1.Body.String())
	}
	var editResp map[string]any
	_ = json.Unmarshal(wEditL1.Body.Bytes(), &editResp)
	if editResp["restarted"] != true {
		t.Fatalf("更新被启用的代理服务所引用的落地时应 restarted=true，got %+v", editResp)
	}

	// 7. 解除绑定后可正常删除落地 #1 与 #2
	wUnbind := fwReq(serviceUpdateHandler, "POST", `{"id":"anytls","landing_id":""}`)
	if wUnbind.Code != 200 {
		t.Fatalf("解除落地绑定失败: %d %s", wUnbind.Code, wUnbind.Body.String())
	}
	if wDel1 := fwReq(landingDeleteHandler, "POST", `{"id":"1"}`); wDel1.Code != 200 {
		t.Fatalf("解绑后应可删除落地 #1: %d %s", wDel1.Code, wDel1.Body.String())
	}
	if wDel2 := fwReq(landingDeleteHandler, "POST", `{"id":"2"}`); wDel2.Code != 200 {
		t.Fatalf("解绑后应可删除落地 #2: %d %s", wDel2.Code, wDel2.Body.String())
	}
}

func TestMigrateLegacyLandingInbounds(t *testing.T) {
	landingFixture(t)
	if err := os.WriteFile(secretsPath, []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretsBatch(nil, nil, []secretKV{
		{"LANDING_1_PASS", "legacy-pass-1"},
		{"LANDING_1_UUID", "11111111-2222-4333-8444-555555555555"},
		{"LANDING_2_PASS", "legacy-pass-2"},
		{"LANDING_2_UUID", "22222222-2222-4333-8444-555555555555"},
	}); err != nil {
		t.Fatal(err)
	}
	c := configGet()
	c.ServicesSchema = 1
	c.ServiceNextID = 1
	c.Services = []ProxyService{
		{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 23458},
	}
	c.LandingsSchema = 3
	c.LandingNextID = 3
	c.Landings = []LandingService{
		{
			ID: "1", Name: "香港专线", Port: 24501, Enabled: true,
			RemoteEnabled: true, RemoteType: "ss", FailoverIDs: []string{"2", "direct"},
			RemoteSS: RemoteSS{Host: "203.0.113.10", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: "AAAAAAAAAAAAAAAAAAAAAA=="},
		},
		{
			ID: "2", Name: "日本备选", Port: 24502, Enabled: false,
			RemoteEnabled: true, RemoteType: "socks",
			RemoteSocks: RemoteSocks{Host: "203.0.113.20", Port: 1080, User: "u2", Password: "p2"},
		},
	}

	promoted, err := migrateLegacyLandingInbounds(&c)
	if err != nil {
		t.Fatalf("migrateLegacyLandingInbounds 失败: %v", err)
	}
	if len(promoted) != 1 || c.LandingsSchema != 4 {
		t.Fatalf("应迁移 1 个活跃落地入站且升级至 schema 4，got promoted=%v schema=%d", promoted, c.LandingsSchema)
	}
	if len(c.Services) != 2 {
		t.Fatalf("Services 应新增 1 条迁移后的 AnyTLS 服务，got %+v", c.Services)
	}
	migrated := c.Services[1]
	if migrated.Type != "anytls" || migrated.Port != 24501 || !migrated.Enabled || migrated.LandingID != "1" || strings.Join(migrated.FailoverIDs, ",") != "2,direct" {
		t.Fatalf("迁移后的代理服务属性不符: %+v", migrated)
	}
	if c.Landings[0].Enabled || c.Landings[0].Port != 0 {
		t.Fatalf("原落地 #1 应转为纯出站落地（enabled=false, port=0），got %+v", c.Landings[0])
	}
	sec := readAllSecretsMap()
	if sec["SVC_"+migrated.ID+"_PASS"] != "legacy-pass-1" || sec["SVC_"+migrated.ID+"_UUID"] != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("迁移后的代理服务应无损继承原落地密码与 UUID: %+v", sec)
	}
	// 再次执行应幂等无变化
	if again, err := migrateLegacyLandingInbounds(&c); err != nil || len(again) != 0 {
		t.Fatalf("重复迁移应幂等，got again=%v err=%v", again, err)
	}
}

func TestServiceFailoverManagerAndManualSwitch(t *testing.T) {
	landingFixture(t)
	installMockSystemBinaries(t)
	var (
		mu       sync.Mutex
		selected = "landing-out-1"
		healthy1 = false
		healthy2 = true
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-api-secret" {
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/proxies/landing-out-1/delay"):
			if !healthy1 {
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"message":"timeout"}`))
				return
			}
			_, _ = w.Write([]byte(`{"delay":31}`))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/proxies/landing-out-2/delay"):
			if !healthy2 {
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"message":"timeout"}`))
				return
			}
			_, _ = w.Write([]byte(`{"delay":45}`))
		case r.Method == "GET" && r.URL.Path == "/proxies/svc-failover-anytls":
			_, _ = w.Write([]byte(`{"name":"svc-failover-anytls","now":"` + selected + `"}`))
		case r.Method == "PUT" && r.URL.Path == "/proxies/svc-failover-anytls":
			var body struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			selected = body.Name
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	}))
	defer ts.Close()

	// 解析 mock clash API 端口
	portStr := ts.URL[strings.LastIndex(ts.URL, ":")+1:]
	apiPort, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(secretsPath, []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretsBatch(nil, nil, []secretKV{{"SINGBOX_API_SECRET", "test-api-secret"}}); err != nil {
		t.Fatal(err)
	}
	c := configGet()
	c.ServicesSchema = 1
	c.SingBoxAPIPort = apiPort
	c.Services = []ProxyService{
		{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 23458, LandingID: "1", FailoverIDs: []string{"2"}},
	}
	c.Landings = []LandingService{
		{ID: "1", Name: "主落地", Enabled: false, RemoteEnabled: true, RemoteType: "ss", RemoteSS: RemoteSS{Host: "203.0.113.10", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: "AAAAAAAAAAAAAAAAAAAAAA=="}},
		{ID: "2", Name: "备落地", Enabled: false, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.20", Port: 1080, User: "u", Password: "p"}},
	}
	_ = configSet(c)

	oldMgr := failoverMgr
	failoverMgr = newFailoverManager()
	t.Cleanup(func() { failoverMgr = oldMgr })

	// 连续 2 次探测失败 -> 自动热切至 landing-out-2
	ctx := context.Background()
	failoverMgr.CheckAll(ctx)
	failoverMgr.CheckAll(ctx)
	st := failoverMgr.SnapshotForService(c, c.Services[0])
	if st == nil || !st.FailedOver || st.ActiveTag != "landing-out-2" {
		t.Fatalf("主落地连续 2 次失败后应自动切到 landing-out-2，got %+v", st)
	}

	// 手动经 HTTP 接口切回主落地
	mu.Lock()
	healthy1 = true
	mu.Unlock()
	wSw := fwReq(serviceFailoverSwitchHandler, "POST", `{"id":"anytls","target":"landing-out-1"}`)
	if wSw.Code != 200 {
		t.Fatalf("手动切回主落地失败: %d %s", wSw.Code, wSw.Body.String())
	}
	st2 := failoverMgr.SnapshotForService(c, c.Services[0])
	if st2 == nil || st2.FailedOver || st2.ActiveTag != "landing-out-1" {
		t.Fatalf("手动切回主落地后状态异常: %+v", st2)
	}
}

func TestTransferExportImportServiceLandingRemap(t *testing.T) {
	setupTransferFixture(t)
	c := configGet()
	c.ServicesSchema = 1
	c.ServiceNextID = 2
	c.LandingsSchema = 4
	c.LandingNextID = 3
	c.Services = []ProxyService{
		{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 23458, LandingID: "1", FailoverIDs: []string{"2", "direct"}},
	}
	c.Landings = []LandingService{
		{ID: "1", Name: "导出主落地", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "ss", RemoteSS: RemoteSS{Host: "203.0.113.10", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: "AAAAAAAAAAAAAAAAAAAAAA=="}},
		{ID: "2", Name: "导出备落地", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.20", Port: 1080, User: "u2", Password: "p2"}},
	}
	_ = configSet(c)
	_ = writeSecretsBatch(nil, nil, []secretKV{
		{"ANYTLS_PASS", "exp-pass"},
		{"ANYTLS_UUID", "11111111-2222-4333-8444-555555555555"},
	})

	// 1. 导出含纯出站落地 + 绑定落地的代理服务配置包
	wExp := fwReq(configExportHandler, "POST", `{"select_all":true,"include_secrets":true}`)
	if wExp.Code != 200 {
		t.Fatalf("导出配置包失败: %d %s", wExp.Code, wExp.Body.String())
	}
	var expResp struct {
		Bundle configBundle `json:"bundle"`
	}
	if err := json.Unmarshal(wExp.Body.Bytes(), &expResp); err != nil {
		t.Fatal(err)
	}
	if len(expResp.Bundle.Services) != 1 || expResp.Bundle.Services[0].LandingID != "1" || strings.Join(expResp.Bundle.Services[0].FailoverIDs, ",") != "2,direct" {
		t.Fatalf("导出的服务未包含 landing_id / failover_ids: %+v", expResp.Bundle.Services)
	}

	// 2. 在已有 1 条落地（ID=1）的目标环境中执行 merge 导入 -> 落地重映射为 ID 2/3，代理服务绑定同步重映射
	dst := configGet()
	dst.Services = []ProxyService{
		{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 23458},
	}
	dst.Landings = []LandingService{
		{ID: "1", Name: "原有落地", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "ss", RemoteSS: RemoteSS{Host: "203.0.113.99", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: "AAAAAAAAAAAAAAAAAAAAAA=="}},
	}
	dst.LandingNextID = 2
	_ = configSet(dst)

	impBody, _ := json.Marshal(map[string]any{
		"bundle":             expResp.Bundle,
		"mode":               "merge",
		"auto_resolve_ports": true,
		"sections":           []string{"landings", "services"},
	})
	wImp := fwReq(configImportHandler, "POST", string(impBody))
	if wImp.Code != 200 {
		t.Fatalf("merge 导入含落地绑定的服务失败: %d %s", wImp.Code, wImp.Body.String())
	}
	after := configGet()
	if len(after.Landings) != 3 {
		t.Fatalf("merge 后应有 3 个落地，got %d", len(after.Landings))
	}
	if len(after.Services) != 2 {
		t.Fatalf("merge 后应新增 1 个服务，got %+v", after.Services)
	}
	importedSvc := after.Services[1]
	if importedSvc.LandingID != "2" || strings.Join(importedSvc.FailoverIDs, ",") != "3,direct" {
		t.Fatalf("merge 导入后服务的落地引用应重映射为 2 -> [3, direct]，实际 landing_id=%q failover_ids=%v", importedSvc.LandingID, importedSvc.FailoverIDs)
	}
}
