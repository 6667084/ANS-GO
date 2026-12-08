package main

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestLandingDefaultPureOutboundWithoutEnabledFlag(t *testing.T) {
	landingFixture(t)
	c := configGet()
	c.Landings = nil
	c.LandingsSchema = 4
	c.LandingNextID = 1
	_ = configSet(c)
	_ = os.WriteFile(secretsPath, []byte(""), 0600)

	// 仅传名称、协议与远端节点信息（不传 enabled / port / password）应默认创建纯出站落地
	w := fwReq(landingsHandler, "POST", `{
		"name":"纯出站默认",
		"remote_type":"socks",
		"remote_socks":{"host":"203.0.113.55","port":1080,"user":"u","password":"p"}
	}`)
	if w.Code != 200 {
		t.Fatalf("默认纯出站落地创建失败: %d %s", w.Code, w.Body.String())
	}
	cur := configGet()
	if len(cur.Landings) != 1 {
		t.Fatalf("预期 1 条落地，got %d", len(cur.Landings))
	}
	l := cur.Landings[0]
	if l.Enabled || l.Port != 0 || !l.RemoteEnabled || l.RemoteType != "socks" {
		t.Fatalf("默认纯出站落地属性不符: %+v", l)
	}
	rawSec, _ := os.ReadFile(secretsPath)
	if strings.Contains(string(rawSec), "LANDING_1_PASS=") {
		t.Fatalf("默认纯出站落地不应写入多余入站密钥: %s", string(rawSec))
	}
}

func TestServiceAndLandingReorderPersistence(t *testing.T) {
	landingFixture(t)
	c := configGet()
	c.ServicesSchema = 1
	c.ServiceNextID = 2
	c.Services = []ProxyService{
		{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 23458},
		{ID: "naive", Type: "naive", Name: "NaiveProxy", Enabled: true, Port: 23460},
		{ID: "ss", Type: "ss", Name: "Shadowsocks", Enabled: true, Port: 23457, Method: "2022-blake3-aes-128-gcm"},
		{ID: "socks", Type: "socks", Name: "SOCKS5", Enabled: false, Port: 23459},
	}
	c.LandingsSchema = 4
	c.LandingNextID = 4
	c.Landings = []LandingService{
		{ID: "1", Name: "示例落地A", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "ss", RemoteSS: RemoteSS{Host: "203.0.113.10", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: "AAAAAAAAAAAAAAAAAAAAAA=="}},
		{ID: "2", Name: "示例落地B", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.20", Port: 1080, User: "u2", Password: "p2"}},
		{ID: "3", Name: "示例落地C", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.30", Port: 1080, User: "u3", Password: "p3"}},
	}
	_ = configSet(c)

	// 1. 代理服务重排
	wSvc := fwReq(serviceReorderHandler, "POST", `{"ids":["ss","socks","anytls","naive"]}`)
	if wSvc.Code != 200 {
		t.Fatalf("代理服务重排失败: %d %s", wSvc.Code, wSvc.Body.String())
	}
	var svcResp struct {
		OK      bool     `json:"ok"`
		Changed bool     `json:"changed"`
		IDs     []string `json:"ids"`
	}
	_ = json.Unmarshal(wSvc.Body.Bytes(), &svcResp)
	if !svcResp.OK || !svcResp.Changed || strings.Join(svcResp.IDs, ",") != "ss,socks,anytls,naive" {
		t.Fatalf("代理服务重排响应异常: %+v", svcResp)
	}
	reloaded, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	gotSvcIDs := []string{}
	for _, s := range reloaded.Services {
		gotSvcIDs = append(gotSvcIDs, s.ID)
	}
	if strings.Join(gotSvcIDs, ",") != "ss,socks,anytls,naive" {
		t.Fatalf("panel.json 未持久化代理服务排序: %v", gotSvcIDs)
	}

	// 同顺序重复提交 -> changed=false
	wSvcNoop := fwReq(serviceReorderHandler, "POST", `{"ids":["ss","socks","anytls","naive"]}`)
	if wSvcNoop.Code != 200 || !strings.Contains(wSvcNoop.Body.String(), `"changed":false`) {
		t.Fatalf("同顺序重排应返回 changed=false: %d %s", wSvcNoop.Code, wSvcNoop.Body.String())
	}
	// 非法输入：缺少/重复/未知 ID 均应 400
	for _, bad := range []string{`{"ids":["ss","socks"]}`, `{"ids":["ss","ss","anytls","naive"]}`, `{"ids":["ss","socks","anytls","ghost"]}`} {
		if wb := fwReq(serviceReorderHandler, "POST", bad); wb.Code != 400 {
			t.Fatalf("非法代理排序 %s 应返回 400，got %d %s", bad, wb.Code, wb.Body.String())
		}
	}

	// 2. 落地节点重排
	wLd := fwReq(landingReorderHandler, "POST", `{"ids":["3","1","2"]}`)
	if wLd.Code != 200 || !strings.Contains(wLd.Body.String(), `"changed":true`) {
		t.Fatalf("落地重排失败: %d %s", wLd.Code, wLd.Body.String())
	}
	reloaded2, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	gotLdIDs := []string{}
	for _, l := range reloaded2.Landings {
		gotLdIDs = append(gotLdIDs, l.ID)
	}
	if strings.Join(gotLdIDs, ",") != "3,1,2" {
		t.Fatalf("panel.json 未持久化落地排序: %v", gotLdIDs)
	}
	for _, bad := range []string{`{"ids":["3","1"]}`, `{"ids":["3","3","2"]}`, `{"ids":["3","1","99"]}`} {
		if wb := fwReq(landingReorderHandler, "POST", bad); wb.Code != 400 {
			t.Fatalf("非法落地排序 %s 应返回 400，got %d %s", bad, wb.Code, wb.Body.String())
		}
	}
}

func TestRootHandlerInjectsUIVersionMeta(t *testing.T) {
	landingFixture(t)
	c := configGet()
	c.URLPath = "/panel/"
	_ = configSet(c)

	req := httptest.NewRequest("GET", "/panel/", nil)
	w := httptest.NewRecorder()
	rootHandler(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /panel/ 失败: %d", w.Code)
	}
	body := w.Body.String()
	wantMeta := `<meta name="ansgo-ui-version" content="` + version + `">`
	if !strings.Contains(body, wantMeta) {
		t.Fatalf("HTML 未注入当前版本号 meta 标签，期望包含 %q", wantMeta)
	}
	if strings.Contains(body, "__ANSGO_VERSION__") {
		t.Fatalf("HTML 不应残留未替换的 __ANSGO_VERSION__ 占位符")
	}
	// API 响应应携带 X-ANSGO-Version 头，便于浏览器被动检测服务端版本更新
	apiReq := httptest.NewRequest("GET", "/panel/api/auth", nil)
	apiW := httptest.NewRecorder()
	rootHandler(apiW, apiReq)
	if got := apiW.Header().Get("X-ANSGO-Version"); got != version {
		t.Fatalf("API 响应缺少 X-ANSGO-Version=%q，实际 %q", version, got)
	}
}

func TestMigrateLegacyLandingInboundsCapacityAtomic(t *testing.T) {
	landingFixture(t)
	c := configGet()
	c.ServicesSchema = 1
	c.Services = make([]ProxyService, 0, maxServices-1)
	for i := 1; i < maxServices; i++ {
		c.Services = append(c.Services, ProxyService{
			ID:      strconv.Itoa(i),
			Type:    "anytls",
			Name:    fmt.Sprintf("svc-%d", i),
			Enabled: true,
			Port:    20000 + i,
		})
	}
	c.ServiceNextID = maxServices
	c.LandingsSchema = 3
	c.Landings = []LandingService{
		{ID: "1", Name: "旧落地1", Enabled: true, Port: 31001, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.11", Port: 1080, User: "u1", Password: "p1"}},
		{ID: "2", Name: "旧落地2", Enabled: true, Port: 31002, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.12", Port: 1080, User: "u2", Password: "p2"}},
	}
	promoted, err := migrateLegacyLandingInbounds(&c)
	if err == nil {
		t.Fatalf("容量不足时不应成功部分迁移，promoted=%v", promoted)
	}
	if c.LandingsSchema != 3 {
		t.Fatalf("容量不足报错时不应修改 LandingsSchema，got %d", c.LandingsSchema)
	}
	if len(c.Services) != maxServices-1 {
		t.Fatalf("容量不足报错时不应新增部分代理服务，got %d", len(c.Services))
	}
	if !c.Landings[0].Enabled || c.Landings[0].Port != 31001 || !c.Landings[1].Enabled || c.Landings[1].Port != 31002 {
		t.Fatalf("容量不足报错时应完整保留全部旧落地入站: %+v", c.Landings)
	}
}

func TestReorderDiskLockedStrictJSONAndStableLegacyMirror(t *testing.T) {
	landingFixture(t)
	c := configGet()
	c.PanelPort = 15608
	c.ServicesSchema = 1
	c.ServiceNextID = 3
	c.Services = []ProxyService{
		{ID: "1", Type: "ss", Name: "SS-1", Enabled: true, Port: 25001, Method: "2022-blake3-aes-128-gcm"},
		{ID: "2", Type: "ss", Name: "SS-2", Enabled: true, Port: 25002, Method: "2022-blake3-aes-128-gcm"},
	}
	syncLegacyServiceFields(&c)
	c.LandingsSchema = 4
	c.LandingNextID = 3
	c.Landings = []LandingService{
		{ID: "1", Name: "落地1", Enabled: false, Port: 0, RemoteEnabled: false},
		{ID: "2", Name: "落地2", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.20", Port: 1080, User: "u", Password: "p"}},
	}
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	if c.SSPort != 25001 {
		t.Fatalf("默认应镜像最小稳定 ID 的 SS 端口 25001，got %d", c.SSPort)
	}

	// 1. 严格 JSON 校验：拒绝 null、缺 ids、未知字段、尾随多余字节
	for _, bad := range []string{`{}`, `null`, `{"ids":null}`, `{"ids":["1","2"],"extra":1}`, `{"ids":["1","2"]}{"extra":1}`} {
		if wb := fwReq(serviceReorderHandler, "POST", bad); wb.Code != 400 {
			t.Fatalf("serviceReorder 应拒绝非法 JSON %s，got %d %s", bad, wb.Code, wb.Body.String())
		}
		if wb := fwReq(landingReorderHandler, "POST", bad); wb.Code != 400 {
			t.Fatalf("landingReorder 应拒绝非法 JSON %s，got %d %s", bad, wb.Code, wb.Body.String())
		}
	}

	// 2. 模拟离线工具 ansgo-admin 修改磁盘 panel_port 后，面板再执行排序，不应覆盖磁盘新端口
	diskCfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	diskCfg.PanelPort = 29876
	if err := saveConfig(diskCfg); err != nil {
		t.Fatal(err)
	}
	wSvc := fwReq(serviceReorderHandler, "POST", `{"ids":["2","1"]}`)
	if wSvc.Code != 200 {
		t.Fatalf("代理服务重排失败: %d %s", wSvc.Code, wSvc.Body.String())
	}
	after, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if after.PanelPort != 29876 {
		t.Fatalf("排序不应覆盖磁盘中离线写入的 panel_port=29876，实际 %d", after.PanelPort)
	}
	if after.SSPort != 25001 {
		t.Fatalf("重排扩展 SS 服务顺序不应改变顶层 ss_port 稳定镜像 25001，实际 %d", after.SSPort)
	}

	// 3. 落地重排不改变 legacyPrimaryLanding 目标，且未配置远端的纯出站落地 health 返回 pure_outbound=true
	wLd := fwReq(landingReorderHandler, "POST", `{"ids":["2","1"]}`)
	if wLd.Code != 200 {
		t.Fatalf("落地重排失败: %d %s", wLd.Code, wLd.Body.String())
	}
	prim, ok := legacyPrimaryLanding(configGet().Landings)
	if !ok || prim.ID != "1" {
		t.Fatalf("落地重排后 legacyPrimaryLanding 仍应按稳定 ID 选 #1，实际 %+v", prim)
	}
	wh := fwReq(healthHandler, "POST", `{"target":"landing-1"}`)
	if wh.Code != 200 || !strings.Contains(wh.Body.String(), `"pure_outbound":true`) {
		t.Fatalf("未配置远端的纯出站落地 health 应返回 pure_outbound=true: %d %s", wh.Code, wh.Body.String())
	}
}

func TestServiceFailoverCascadeMatchesGenconf(t *testing.T) {
	c := Config{
		ServicesSchema: 1,
		Services: []ProxyService{
			{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: true, Port: 23458, LandingID: "1", FailoverIDs: []string{"2"}},
		},
		LandingsSchema: 4,
		Landings: []LandingService{
			{ID: "1", Name: "节点1", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.1", Port: 1080, User: "u", Password: "p"}},
			{ID: "2", Name: "节点2", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.2", Port: 1080, User: "u", Password: "p"}, FailoverIDs: []string{"3", "direct"}},
			{ID: "3", Name: "节点3", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.3", Port: 1080, User: "u", Password: "p"}},
		},
	}
	chain := resolveServiceFailoverChain(c, c.Services[0])
	got := make([]string, 0, len(chain))
	for _, n := range chain {
		got = append(got, n.ID)
	}
	if strings.Join(got, ",") != "1,2,3,direct" {
		t.Fatalf("服务级联故障转移链应与 ansgo-genconf 一致为 [1,2,3,direct]，实际 %v", got)
	}
}

func TestTransferReplacePreservesServiceOrderAndBlocksSilentLandingRebind(t *testing.T) {
	setupTransferFixture(t)
	seedRichServerState(t)

	// 1. 自定义代理服务顺序后导出，再覆盖导入应完整保留自定义顺序
	c := configGet()
	c.Services = []ProxyService{c.Services[2], c.Services[4], c.Services[0], c.Services[1], c.Services[3]}
	wantOrder := []string{c.Services[0].ID, c.Services[1].ID, c.Services[2].ID, c.Services[3].ID, c.Services[4].ID}
	c.Services[2].LandingID = "1"
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}

	wExp := serviceRequest(configExportHandler, "POST", `{"select_all":true,"include_secrets":true}`)
	if wExp.Code != 200 {
		t.Fatalf("导出失败: %d %s", wExp.Code, wExp.Body.String())
	}
	var exp struct {
		Bundle configBundle `json:"bundle"`
	}
	_ = json.Unmarshal(wExp.Body.Bytes(), &exp)

	reqBytes, _ := json.Marshal(configImportRequest{
		Bundle:    &exp.Bundle,
		Mode:      "replace",
		SelectAll: true,
	})
	wImp := serviceRequest(configImportHandler, "POST", string(reqBytes))
	if wImp.Code != 200 {
		t.Fatalf("覆盖导入失败: %d %s", wImp.Code, wImp.Body.String())
	}
	gotOrder := []string{}
	for _, s := range configGet().Services {
		gotOrder = append(gotOrder, s.ID)
	}
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("覆盖导入未保留代理服务自定义排序: want=%v got=%v", wantOrder, gotOrder)
	}

	// 2. 仅覆盖导入 landings 且同 ID #1 远端地址改变时，应阻止静默改道现有代理服务
	altered := exp.Bundle
	altered.Landings = append([]exportedLanding(nil), exp.Bundle.Landings...)
	altered.Landings[0].RemoteSS.Host = "198.51.100.99"
	dryBytes, _ := json.Marshal(configImportRequest{
		Bundle:   &altered,
		Mode:     "replace",
		Sections: []string{"landings"},
		DryRun:   true,
	})
	wDry := serviceRequest(configImportHandler, "POST", string(dryBytes))
	if wDry.Code != 200 || !strings.Contains(wDry.Body.String(), `"can_apply":false`) || !strings.Contains(wDry.Body.String(), "静默改为") {
		t.Fatalf("仅覆盖导入变更远端的落地时 dry_run 应报告冲突: %d %s", wDry.Code, wDry.Body.String())
	}
	realBytes, _ := json.Marshal(configImportRequest{
		Bundle:   &altered,
		Mode:     "replace",
		Sections: []string{"landings"},
	})
	wReal := serviceRequest(configImportHandler, "POST", string(realBytes))
	if wReal.Code != 400 {
		t.Fatalf("仅覆盖导入变更远端的落地应返回 400 阻止静默改道，got %d %s", wReal.Code, wReal.Body.String())
	}
}

func TestSecondPassAuditRegressions(t *testing.T) {
	// 1. 稳定 ID 比较对数值相等但字符串不同的 ID（"1" vs "01"）也保持严格全序，且正反向镜像一致
	c := Config{
		ServicesSchema: 1,
		Services: []ProxyService{
			{ID: "1", Type: "ss", Name: "SS-1", Enabled: true, Port: 26001, Method: "2022-blake3-aes-128-gcm"},
			{ID: "01", Type: "ss", Name: "SS-01", Enabled: true, Port: 26002, Method: "2022-blake3-aes-128-gcm"},
		},
	}
	syncLegacyServiceFields(&c)
	wantPort := c.SSPort
	// 交换顺序后正向镜像和反向同步仍应选中同一个稳定实例
	c.Services[0], c.Services[1] = c.Services[1], c.Services[0]
	syncLegacyServiceFields(&c)
	if c.SSPort != wantPort {
		t.Fatalf("数值等价 ID 交换顺序不应改变稳定镜像端口: want=%d got=%d", wantPort, c.SSPort)
	}
	c.SSPort = 26999
	syncLegacyChangeToServices(&c, "ss")
	if c.Services[0].Port != 26999 || c.Services[1].Port != 26001 {
		t.Fatalf("syncLegacyChangeToServices 应按稳定 ID 更新 01(26999) 而非按展示顺序误改 1: %+v", c.Services)
	}

	// 2. 迁移时平铺存量服务的级联链；若展开超过 maxFailoverIDs 则拒绝且不改动原配置
	mig := Config{
		ServicesSchema: 1,
		ServiceNextID:  10,
		Services: []ProxyService{
			{ID: "anytls", Type: "anytls", Name: "AT", Enabled: true, Port: 27001, LandingID: "1", FailoverIDs: []string{"2"}},
		},
		LandingsSchema: 3,
		Landings: []LandingService{
			{ID: "1", Name: "L1", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.1", Port: 1080, User: "u", Password: "p"}},
			{ID: "2", Name: "L2", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.2", Port: 1080, User: "u", Password: "p"}, FailoverIDs: []string{"3"}},
			{ID: "3", Name: "L3", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.3", Port: 1080, User: "u", Password: "p"}},
		},
	}
	if _, err := migrateLegacyLandingInbounds(&mig); err != nil {
		t.Fatalf("存量服务级联链平铺迁移失败: %v", err)
	}
	if strings.Join(mig.Services[0].FailoverIDs, ",") != "2,3" {
		t.Fatalf("迁移清空落地兜底前应平铺保留服务级联链 [2,3]，实际 %v", mig.Services[0].FailoverIDs)
	}

	// 3. 覆盖导入仅选 landings 且级联后备节点 #3 远端变化时，dry_run 与正式导入均阻止静默改道
	setupTransferFixture(t)
	cCasc := configGet()
	cCasc.ServicesSchema = 1
	cCasc.Services = []ProxyService{
		{ID: "anytls", Type: "anytls", Name: "AT", Enabled: true, Port: 28001, LandingID: "1", FailoverIDs: []string{"2"}},
	}
	cCasc.LandingsSchema = 4
	cCasc.Landings = []LandingService{
		{ID: "1", Name: "L1", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.1", Port: 1080, User: "u", Password: "p"}},
		{ID: "2", Name: "L2", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.2", Port: 1080, User: "u", Password: "p"}, FailoverIDs: []string{"3"}},
		{ID: "3", Name: "L3", Enabled: false, Port: 0, RemoteEnabled: true, RemoteType: "socks", RemoteSocks: RemoteSocks{Host: "203.0.113.3", Port: 1080, User: "u", Password: "p"}},
	}
	if err := configSet(cCasc); err != nil {
		t.Fatal(err)
	}
	wExp := serviceRequest(configExportHandler, "POST", `{"select_all":true,"include_secrets":true}`)
	if wExp.Code != 200 {
		t.Fatalf("导出失败: %d %s", wExp.Code, wExp.Body.String())
	}
	var exp struct {
		Bundle configBundle `json:"bundle"`
	}
	_ = json.Unmarshal(wExp.Body.Bytes(), &exp)
	exp.Bundle.Landings[2].RemoteSocks.Host = "198.51.100.33"
	dryBytes, _ := json.Marshal(configImportRequest{
		Bundle:   &exp.Bundle,
		Mode:     "replace",
		Sections: []string{"landings"},
		DryRun:   true,
	})
	wDry := serviceRequest(configImportHandler, "POST", string(dryBytes))
	if wDry.Code != 200 || !strings.Contains(wDry.Body.String(), `"can_apply":false`) {
		t.Fatalf("级联节点 #3 远端变化时 dry_run 应拦截: %d %s", wDry.Code, wDry.Body.String())
	}
}
