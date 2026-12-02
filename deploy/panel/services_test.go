package main

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func serviceRequest(handler http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/", strings.NewReader(body))
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestMultiPortServicesCRUDConflictRollbackAndSync(t *testing.T) {
	landingFixture(t)
	dir, _ := installMockSystemBinaries(t)
	oldSB, oldCaddy := serviceSingBoxPath, serviceCaddyPath
	serviceSingBoxPath = filepath.Join(dir, "sing-box.json")
	serviceCaddyPath = filepath.Join(dir, "Caddyfile")
	t.Cleanup(func() {
		serviceSingBoxPath = oldSB
		serviceCaddyPath = oldCaddy
	})

	// 1. 迁移幂等性：旧配置自动生成 4 个默认槽位
	c0 := configGet()
	c0.CaddyEnable = "true"
	if err := configSet(c0); err != nil {
		t.Fatal(err)
	}
	if !migrateServices(&c0) || c0.ServicesSchema != 1 || len(c0.Services) != 4 {
		t.Fatalf("默认 4 槽位迁移异常: %+v", c0.Services)
	}
	if migrateServices(&c0) {
		t.Fatalf("migrateServices 必须幂等")
	}

	// 2. 创建同协议多端口服务：额外 AnyTLS（留空端口和名称自动分配）、额外 SS（AES-256）、额外 NaiveProxy（带独立伪装）、额外 SOCKS5
	wAT := serviceRequest(servicesHandler, "POST", `{"type":"anytls","name":"AnyTLS 备用线","port":24443,"enabled":true}`)
	if wAT.Code != 200 {
		t.Fatalf("创建第2个 AnyTLS 失败: %d %s", wAT.Code, wAT.Body.String())
	}
	var resAT struct {
		OK      bool           `json:"ok"`
		Service map[string]any `json:"service"`
	}
	_ = json.Unmarshal(wAT.Body.Bytes(), &resAT)
	atID, _ := resAT.Service["id"].(string)
	if atID == "" || int(resAT.Service["port"].(float64)) != 24443 {
		t.Fatalf("新建 AnyTLS 响应异常: %+v", resAT.Service)
	}
	if pass, _ := resAT.Service["password"].(string); len(pass) < 16 {
		t.Fatalf("留空 AnyTLS 密码应自动生成强密码: %q", pass)
	}

	// 自动分配端口 + 自动命名
	wSS := serviceRequest(servicesHandler, "POST", `{"type":"ss","method":"2022-blake3-aes-256-gcm"}`)
	if wSS.Code != 200 {
		t.Fatalf("创建第2个 SS 失败: %d %s", wSS.Code, wSS.Body.String())
	}
	var resSS struct {
		Service map[string]any `json:"service"`
	}
	_ = json.Unmarshal(wSS.Body.Bytes(), &resSS)
	ssID, _ := resSS.Service["id"].(string)
	ssPort := int(resSS.Service["port"].(float64))
	if ssPort < 10000 || ssPort > 65535 {
		t.Fatalf("SS 自动分配端口非法: %d", ssPort)
	}
	if resSS.Service["method"] != "2022-blake3-aes-256-gcm" {
		t.Fatalf("SS 加密方式未生效: %v", resSS.Service["method"])
	}

	wNV := serviceRequest(servicesHandler, "POST", `{"type":"naive","name":"Naive 专线","port":24444,"disguise":"proxy:https://example.com"}`)
	if wNV.Code != 200 {
		t.Fatalf("创建第2个 NaiveProxy 失败: %d %s", wNV.Code, wNV.Body.String())
	}
	var resNV struct {
		Service map[string]any `json:"service"`
	}
	_ = json.Unmarshal(wNV.Body.Bytes(), &resNV)
	nvID, _ := resNV.Service["id"].(string)
	if !strings.HasPrefix(resNV.Service["uri"].(string), "naive+https://") {
		t.Fatalf("Naive URI 异常: %v", resNV.Service["uri"])
	}

	// 3. 端口冲突拦截（与刚创建的 24443、面板端口、443 伪装站均冲突）
	for _, port := range []int{24443, configGet().PanelPort, 443} {
		wBad := serviceRequest(servicesHandler, "POST", `{"type":"socks","port":`+jsonNumber(port)+`}`)
		if wBad.Code != 400 || !strings.Contains(wBad.Body.String(), "端口冲突") {
			t.Fatalf("端口 %d 冲突未被拦截: %d %s", port, wBad.Code, wBad.Body.String())
		}
	}

	// 4. 注入与非法凭证拦截
	for _, bad := range []string{
		`{"type":"naive","port":24450,"user":"bad user","pass":"okpass"}`,
		`{"type":"naive","port":24450,"user":"u","pass":"p{inject}"}`,
		`{"type":"naive","port":24450,"disguise":"proxy:https://example.com { respond 200 }"}`,
		`{"type":"socks","port":24450,"user":"u:colon","pass":"p"}`,
		`{"type":"ss","port":24450,"method":"2022-blake3-aes-128-gcm","key":"not-base64!!!"}`,
	} {
		wBad := serviceRequest(servicesHandler, "POST", bad)
		if wBad.Code != 400 {
			t.Fatalf("非法参数应拒绝 (%s): got %d %s", bad, wBad.Code, wBad.Body.String())
		}
	}

	// 5. GET /api/dashboard 与 GET /api/node 完整返回多端口实例及独立 URI
	wDash := serviceRequest(dashboardHandler, "GET", "")
	if wDash.Code != 200 {
		t.Fatalf("dashboardHandler: %d %s", wDash.Code, wDash.Body.String())
	}
	var dashResp struct {
		ServiceItems []map[string]any `json:"service_items"`
	}
	_ = json.Unmarshal(wDash.Body.Bytes(), &dashResp)
	if len(dashResp.ServiceItems) != 7 {
		t.Fatalf("预期 7 个代理服务实例（4默认+3新增），got %d", len(dashResp.ServiceItems))
	}

	wNode := serviceRequest(nodeHandler, "GET", "")
	if wNode.Code != 200 {
		t.Fatalf("nodeHandler: %d %s", wNode.Code, wNode.Body.String())
	}
	var nodeResp struct {
		Services []map[string]any `json:"services"`
	}
	_ = json.Unmarshal(wNode.Body.Bytes(), &nodeResp)
	if len(nodeResp.Services) != 7 {
		t.Fatalf("nodeHandler 预期 7 个代理服务，got %d", len(nodeResp.Services))
	}

	// 6. 更新名称/端口/凭证 + 重置凭证 + healthHandler(svc-<id>) + serviceHandler(svc-<id> stop/start)
	wUpd := serviceRequest(serviceUpdateHandler, "POST", `{"id":"`+atID+`","name":"AnyTLS 港线","port":24445,"pass":"new-at-pass-123"}`)
	if wUpd.Code != 200 {
		t.Fatalf("更新服务失败: %d %s", wUpd.Code, wUpd.Body.String())
	}
	if m := readAllSecretsMap(); m["SVC_"+atID+"_PASS"] != "new-at-pass-123" {
		t.Fatalf("更新后的密码未写入 secrets.env: %q", m["SVC_"+atID+"_PASS"])
	}

	wRegen := serviceRequest(serviceRegenHandler, "POST", `{"id":"`+atID+`"}`)
	if wRegen.Code != 200 {
		t.Fatalf("重置凭证失败: %d %s", wRegen.Code, wRegen.Body.String())
	}
	if m := readAllSecretsMap(); m["SVC_"+atID+"_PASS"] == "new-at-pass-123" || m["SVC_"+atID+"_PASS"] == "" {
		t.Fatalf("重置凭证未生效: %q", m["SVC_"+atID+"_PASS"])
	}

	wHealth := serviceRequest(healthHandler, "POST", `{"target":"svc-`+ssID+`"}`)
	if wHealth.Code != 200 || !strings.Contains(wHealth.Body.String(), `"unit":"sing-box"`) {
		t.Fatalf("healthHandler(svc-ss) 异常: %d %s", wHealth.Code, wHealth.Body.String())
	}

	wStop := serviceRequest(serviceHandler, "POST", `{"target":"svc-`+nvID+`","action":"stop"}`)
	if wStop.Code != 200 {
		t.Fatalf("停止多端口 Naive 失败: %d %s", wStop.Code, wStop.Body.String())
	}
	if svc, ok := findServiceByID(configGet(), nvID); !ok || svc.Enabled {
		t.Fatalf("停止后 enabled 应为 false: %+v", svc)
	}

	// 7. 删除自定义实例后清理 SVC_<id>_* 密钥，并保持默认槽位与旧 API 同步
	wDel := serviceRequest(serviceDeleteHandler, "POST", `{"id":"`+atID+`"}`)
	if wDel.Code != 200 {
		t.Fatalf("删除服务失败: %d %s", wDel.Code, wDel.Body.String())
	}
	rawSec, _ := os.ReadFile(secretsPath)
	if strings.Contains(string(rawSec), "SVC_"+atID+"_") {
		t.Fatalf("删除自定义服务后残留密钥: %s", string(rawSec))
	}

	// 8. 旧 portHandler 改默认 anytls 端口同步更新 Services[] 中的默认槽位
	wPort := serviceRequest(portHandler, "POST", `{"target":"anytls","port":24499}`)
	if wPort.Code != 200 {
		t.Fatalf("旧 portHandler 失败: %d %s", wPort.Code, wPort.Body.String())
	}
	if defAT, ok := findServiceByID(configGet(), "anytls"); !ok || defAT.Port != 24499 {
		t.Fatalf("旧 portHandler 未同步更新 services[] 默认槽位: %+v", defAT)
	}

	// 9. genconf 失败时完整回滚 panel.json 与 secrets.env
	beforeCount := len(configGet().Services)
	beforeSec, _ := os.ReadFile(secretsPath)
	t.Setenv("MOCK_GENCONF_FAIL", "1")
	wFail := serviceRequest(servicesHandler, "POST", `{"type":"socks","name":"应回滚","port":24510}`)
	if wFail.Code != 500 {
		t.Fatalf("genconf 失败应返回 500: %d %s", wFail.Code, wFail.Body.String())
	}
	if len(configGet().Services) != beforeCount {
		t.Fatalf("失败后配置未回滚: %d != %d", len(configGet().Services), beforeCount)
	}
	afterSec, _ := os.ReadFile(secretsPath)
	if string(afterSec) != string(beforeSec) {
		t.Fatalf("失败后 secrets.env 未完整回滚")
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestGzipMiddlewareProcTCPListenAndProbeCache(t *testing.T) {
	// 1. gzip 中间件对 JSON/HTML 压缩，对 204/不带 Accept-Encoding 直通
	h := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/empty" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		jwrite(w, 200, map[string]string{"msg": strings.Repeat("ansgo-gzip-", 40)})
	}))
	req := httptest.NewRequest("GET", "/data", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("预期返回 gzip 压缩响应，got headers=%v", w.Header())
	}
	gr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatalf("解压 gzip 失败: %v", err)
	}
	raw, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !strings.Contains(string(raw), "ansgo-gzip-") {
		t.Fatalf("解压内容不匹配: err=%v raw=%q", err, string(raw))
	}
	// 204 不压缩
	req204 := httptest.NewRequest("GET", "/empty", nil)
	req204.Header.Set("Accept-Encoding", "gzip")
	w204 := httptest.NewRecorder()
	h.ServeHTTP(w204, req204)
	if w204.Code != 204 || w204.Header().Get("Content-Encoding") != "" {
		t.Fatalf("204 响应不应设置 Content-Encoding: code=%d hdr=%v", w204.Code, w204.Header())
	}

	// 2. 纯 Go /proc/net/tcp 监听检测（0A = LISTEN，24443 = 0x5F7B）
	tmp := t.TempDir()
	tcpFile := filepath.Join(tmp, "tcp")
	tcpContent := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000:5F7B 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1 0 100 0 0 10 0\n" +
		"   1: 0100007F:1F90 0100007F:C350 01 00000000:00000000 00:00000000 00000000     0        0 12346 1 0 100 0 0 10 0\n"
	if err := os.WriteFile(tcpFile, []byte(tcpContent), 0600); err != nil {
		t.Fatal(err)
	}
	oldPaths := procNetTCPPaths
	procNetTCPPaths = []string{tcpFile}
	t.Cleanup(func() { procNetTCPPaths = oldPaths })
	if !isTCPPortListening(24443) {
		t.Fatalf("应从 /proc/net/tcp 识别出 LISTEN 端口 24443")
	}
	if isTCPPortListening(8080) {
		t.Fatalf("ESTABLISHED(01) 端口 8080 不应误判为 LISTEN")
	}

	// 3. cycleProbeCache 同周期共享探测去重
	cache := &cycleProbeCache{entries: map[string]*cycleProbeResult{}}
	var calls int32
	fn := func() (int64, error) {
		atomic.AddInt32(&calls, 1)
		return 42, nil
	}
	ms1, err1 := cache.Do("landing-out-2", fn)
	ms2, err2 := cache.Do("landing-out-2", fn)
	if err1 != nil || err2 != nil || ms1 != 42 || ms2 != 42 || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("cycleProbeCache 未去重: calls=%d ms1=%d ms2=%d", calls, ms1, ms2)
	}
}
