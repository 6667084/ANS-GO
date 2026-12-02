package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLandingFailoverValidationAndChain(t *testing.T) {
	landingFixture(t)
	ssKey := "AAAAAAAAAAAAAAAAAAAAAA=="

	// 1. 新增落地 2（开启远端）和落地 3（未开启远端）
	w := landingRequest(landingsHandler, `{"name":"节点B","port":23002,"remote_enabled":true,"remote_type":"ss","remote_ss":{"host":"203.0.113.20","port":8388,"method":"2022-blake3-aes-128-gcm","password":"`+ssKey+`"}}`)
	if w.Code != 200 {
		t.Fatalf("创建节点B失败: %d %s", w.Code, w.Body.String())
	}
	w = landingRequest(landingsHandler, `{"name":"节点C","port":23003,"remote_enabled":false}`)
	if w.Code != 200 {
		t.Fatalf("创建节点C失败: %d %s", w.Code, w.Body.String())
	}

	// 2. 自指拒绝
	w = landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true,"failover_id":"1"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "指向自身") {
		t.Fatalf("应拒绝自指: %d %s", w.Code, w.Body.String())
	}

	// 3. 指向未启用远端的备节点拒绝
	w = landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true,"failover_id":"3"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "未启用远端出口") {
		t.Fatalf("应拒绝未启远端备节点: %d %s", w.Code, w.Body.String())
	}

	// 4. 节点 1 指向节点 2 成功，且自动分配 SingBoxAPIPort 与 SINGBOX_API_SECRET
	w = landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true,"failover_id":"2"}`)
	if w.Code != 200 {
		t.Fatalf("设置故障转移失败: %d %s", w.Code, w.Body.String())
	}
	c := configGet()
	if c.SingBoxAPIPort <= 0 {
		t.Fatalf("未自动分配 singbox_api_port")
	}
	if readSingBoxAPISecret() == "" {
		t.Fatalf("未自动生成 SINGBOX_API_SECRET")
	}

	// 5. 允许 A <-> B 互备，且展开链不死循环
	w = landingRequest(landingUpdateHandler, `{"id":"2","failover_id":"1"}`)
	if w.Code != 200 {
		t.Fatalf("设置互备失败: %d %s", w.Code, w.Body.String())
	}
	c = configGet()
	chainA := resolveLandingFailoverChain(c, c.Landings[0])
	chainB := resolveLandingFailoverChain(c, c.Landings[1])
	if len(chainA) != 2 || chainA[0].Tag != "landing-out-1" || chainA[1].Tag != "landing-out-2" {
		t.Fatalf("A 链异常: %+v", chainA)
	}
	if len(chainB) != 2 || chainB[0].Tag != "landing-out-2" || chainB[1].Tag != "landing-out-1" {
		t.Fatalf("B 链异常: %+v", chainB)
	}

	// 6. 删除正被引用的备节点应拒绝
	w = landingRequest(landingDeleteHandler, `{"id":"2"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "故障转移备节点") {
		t.Fatalf("应拒绝删除被引用的备节点: %d %s", w.Code, w.Body.String())
	}

	// 7. 关闭正被引用的备节点远端出口应拒绝
	w = landingRequest(landingUpdateHandler, `{"id":"2","remote_enabled":false}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "故障转移备节点") {
		t.Fatalf("应拒绝关闭被引用备节点的远端出口: %d %s", w.Code, w.Body.String())
	}

	// 8. 支持 direct 作为终极兜底
	w = landingRequest(landingUpdateHandler, `{"id":"2","failover_id":"direct"}`)
	if w.Code != 200 {
		t.Fatalf("设置 direct 兜底失败: %d %s", w.Code, w.Body.String())
	}
	c = configGet()
	chainA = resolveLandingFailoverChain(c, c.Landings[0])
	if len(chainA) != 3 || chainA[2].Tag != "direct" {
		t.Fatalf("级联链 A->B->direct 展开异常: %+v", chainA)
	}
}

func TestFailoverEngineSwitchRecoverAndAllDown(t *testing.T) {
	landingFixture(t)
	ssKey := "AAAAAAAAAAAAAAAAAAAAAA=="
	if w := landingRequest(landingsHandler, `{"name":"备节点B","port":23002,"remote_enabled":true,"remote_type":"ss","remote_ss":{"host":"203.0.113.20","port":8388,"method":"2022-blake3-aes-128-gcm","password":"`+ssKey+`"}}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if w := landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true,"failover_id":"2"}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}

	secret := readSingBoxAPISecret()
	var mu sync.Mutex
	selected := "landing-out-1"
	healthy := map[string]bool{
		"landing-out-1": true,
		"landing-out-2": true,
	}
	delays := map[string]int64{
		"landing-out-1": 35,
		"landing-out-2": 58,
	}

	clashSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies/landing-failover-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "landing-failover-1", "now": selected})
		case r.Method == http.MethodPut && r.URL.Path == "/proxies/landing-failover-1":
			var body struct {
				Name string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			selected = body.Name
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delay"):
			tag := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			if healthy[tag] {
				_ = json.NewEncoder(w).Encode(map[string]any{"delay": delays[tag]})
			} else {
				w.WriteHeader(http.StatusGatewayTimeout)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "timeout"})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer clashSrv.Close()

	mgr := newFailoverManager()
	mgr.apiBaseOverride = clashSrv.URL
	mgr.probeTimeout = 500 * time.Millisecond
	mgr.probeURLs = []string{"http://cp.cloudflare.com/generate_204"}
	mgr.singBoxActiveFn = func() bool { return true }

	var events []string
	mgr.notifySwitchFn = func(l LandingService, from, to, reason string) {
		events = append(events, "switch:"+from+"->"+to)
	}
	mgr.notifyRecoverFn = func(l LandingService, from, to string, ms int64) {
		events = append(events, "recover:"+from+"->"+to)
	}
	mgr.notifyAllDownFn = func(l LandingService, reason string) {
		events = append(events, "alldown")
	}

	ctx := context.Background()
	// 正常巡检：保持主节点
	mgr.CheckAll(ctx)
	if st := mgr.Snapshot(configGet(), configGet().Landings[0]); st == nil || st.ActiveTag != "landing-out-1" || st.FailedOver {
		t.Fatalf("健康时不应切换: %+v", st)
	}

	// 主节点单次失败：未达阈值 2，不切换
	mu.Lock()
	healthy["landing-out-1"] = false
	mu.Unlock()
	mgr.CheckAll(ctx)
	mu.Lock()
	cur := selected
	mu.Unlock()
	if cur != "landing-out-1" {
		t.Fatalf("单次失败不应立即切换，当前 %s", cur)
	}

	// 主节点连续 2 次失败：自动热切到备节点 B
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-2" {
		t.Fatalf("连续两次失败应切换到 landing-out-2，当前 %s", cur)
	}
	if st := mgr.Snapshot(configGet(), configGet().Landings[0]); !st.FailedOver || st.ActiveID != "2" {
		t.Fatalf("状态未反映已转移: %+v", st)
	}
	if len(events) != 1 || events[0] != "switch:first->备节点B" {
		t.Fatalf("切换告警异常: %v", events)
	}

	// 主节点恢复：前 2 次成功不抖动回切，第 3 次连续成功平滑回切
	mu.Lock()
	healthy["landing-out-1"] = true
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-2" {
		t.Fatalf("恢复未满 3 次不应过早回切，当前 %s", cur)
	}
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-1" {
		t.Fatalf("恢复满 3 次应回切 landing-out-1，当前 %s", cur)
	}
	if len(events) != 2 || events[1] != "recover:备节点B->first" {
		t.Fatalf("恢复告警异常: %v", events)
	}

	// 全部不可用：连续失败 2 次后触发一次 alldown（重复探测不重复告警）
	mu.Lock()
	healthy["landing-out-1"] = false
	healthy["landing-out-2"] = false
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	if len(events) != 3 || events[2] != "alldown" {
		t.Fatalf("全不可用告警应去重仅触发一次: %v", events)
	}

	// 手动切换 API
	oldMgr := failoverMgr
	failoverMgr = mgr
	t.Cleanup(func() { failoverMgr = oldMgr })
	w := landingRequest(landingFailoverSwitchHandler, `{"id":"1","target":"landing-out-2"}`)
	if w.Code != 200 {
		t.Fatalf("手动切换失败: %d %s", w.Code, w.Body.String())
	}
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-2" {
		t.Fatalf("手动切换未生效: %s", cur)
	}
}

func TestLandingMultiNodeFailoverIDsAndMigrationSplit(t *testing.T) {
	landingFixture(t)
	ssKeyRaw := "AAAAAAAAAAAAAAAAAAAAAA" // 无 padding，验证自动规范化
	ssKeyPad := "AAAAAAAAAAAAAAAAAAAAAA=="

	// 1. 先创建两个纯备用落地节点（#2 SS、#3 SOCKS5）
	w2 := landingRequest(landingsHandler, `{
		"name":"日本SS备","enabled":false,"remote_enabled":true,"remote_type":"ss",
		"remote_ss":{"host":"203.0.113.30","port":8389,"method":"2022-blake3-aes-128-gcm","password":"`+ssKeyRaw+`"}
	}`)
	if w2.Code != 200 {
		t.Fatalf("创建备1落地失败: %d %s", w2.Code, w2.Body.String())
	}
	w3 := landingRequest(landingsHandler, `{
		"name":"香港SOCKS备","enabled":false,"remote_enabled":true,"remote_type":"socks",
		"remote_socks":{"host":"203.0.113.31","port":1081,"user":"fbuser","password":"fbpass"}
	}`)
	if w3.Code != 200 {
		t.Fatalf("创建备2落地失败: %d %s", w3.Code, w3.Body.String())
	}

	// 2. 校验拦截：指向自身、指向不存在节点、超过 16 个
	for _, bad := range []struct {
		body string
		want string
	}{
		{`{"id":"1","remote_enabled":true,"failover_ids":["1"]}`, "指向自身"},
		{`{"id":"1","remote_enabled":true,"failover_ids":["999"]}`, "不存在"},
	} {
		w := landingRequest(landingUpdateHandler, bad.body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), bad.want) {
			t.Fatalf("应拦截非法 failover_ids (%s): got %d %s", bad.want, w.Code, w.Body.String())
		}
	}
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = strconv.Itoa(100 + i)
	}
	rawTooMany, _ := json.Marshal(map[string]any{"id": "1", "remote_enabled": true, "failover_ids": tooMany})
	if w := landingRequest(landingUpdateHandler, string(rawTooMany)); w.Code != 400 || !strings.Contains(w.Body.String(), "16") {
		t.Fatalf("超 16 个兜底节点应拒绝: %d %s", w.Code, w.Body.String())
	}

	// 3. 落地 #1 选中多个落地作为有序兜底：[2, 3, direct]
	w := landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true,"failover_ids":["2","3","direct"]}`)
	if w.Code != 200 {
		t.Fatalf("保存多兜底落地失败: %d %s", w.Code, w.Body.String())
	}
	c := configGet()
	if c.SingBoxAPIPort <= 0 || readSingBoxAPISecret() == "" {
		t.Fatalf("启用多兜底落地后未自动分配 API 端口与密钥")
	}
	if len(c.Landings[0].FailoverIDs) != 3 || c.Landings[0].FailoverIDs[0] != "2" || c.Landings[0].FailoverIDs[1] != "3" || c.Landings[0].FailoverIDs[2] != "direct" {
		t.Fatalf("failover_ids 顺序异常: %+v", c.Landings[0].FailoverIDs)
	}

	// 被设为兜底节点的落地 #2 不能直接删除
	if wd := landingRequest(landingDeleteHandler, `{"id":"2"}`); wd.Code != 400 || !strings.Contains(wd.Body.String(), "故障转移备节点") {
		t.Fatalf("被 failover_ids 引用的备节点应禁止删除: %d %s", wd.Code, wd.Body.String())
	}

	// 验证 cloneConfig 深拷贝隔离 FailoverIDs
	cloned := cloneConfig(c)
	cloned.Landings[0].FailoverIDs[0] = "99"
	if configGet().Landings[0].FailoverIDs[0] != "2" {
		t.Fatalf("cloneConfig 未深拷贝 FailoverIDs")
	}

	// 验证展开候选链顺序：主(#1) -> 备1(#2 SS) -> 备2(#3 SOCKS5) -> direct
	chain := resolveLandingFailoverChain(c, c.Landings[0])
	if len(chain) != 4 ||
		chain[0].Tag != "landing-out-1" ||
		chain[1].Tag != "landing-out-2" || chain[1].Name != "日本SS备" ||
		chain[2].Tag != "landing-out-3" || chain[2].Name != "香港SOCKS备" ||
		chain[3].Tag != "direct" {
		t.Fatalf("候选链异常: %+v", chain)
	}

	// 4. 多跳故障转移状态机：主故障 -> 备1(#2) -> 备1故障 -> 备2(#3) -> 备1恢复3次 -> 回切备1 -> 主恢复3次 -> 回切主
	secret := readSingBoxAPISecret()
	var mu sync.Mutex
	selected := "landing-out-1"
	healthy := map[string]bool{
		"landing-out-1": true,
		"landing-out-2": true,
		"landing-out-3": true,
	}
	clashSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies/landing-failover-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "landing-failover-1", "now": selected})
		case r.Method == http.MethodPut && r.URL.Path == "/proxies/landing-failover-1":
			var body struct{ Name string `json:"name"` }
			_ = json.NewDecoder(r.Body).Decode(&body)
			selected = body.Name
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delay"):
			tag := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			if healthy[tag] {
				_ = json.NewEncoder(w).Encode(map[string]any{"delay": 33})
			} else {
				w.WriteHeader(http.StatusGatewayTimeout)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "timeout"})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer clashSrv.Close()

	mgr := newFailoverManager()
	mgr.apiBaseOverride = clashSrv.URL
	mgr.probeTimeout = 500 * time.Millisecond
	mgr.probeURLs = []string{"http://cp.cloudflare.com/generate_204"}
	mgr.singBoxActiveFn = func() bool { return true }
	mgr.notifySwitchFn = nil
	mgr.notifyRecoverFn = nil
	mgr.notifyAllDownFn = nil

	ctx := context.Background()
	mu.Lock()
	healthy["landing-out-1"] = false
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur := selected
	mu.Unlock()
	if cur != "landing-out-2" {
		t.Fatalf("主故障应切到备1(#2)，当前 %s", cur)
	}

	mu.Lock()
	healthy["landing-out-2"] = false
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-3" {
		t.Fatalf("备1故障应切到备2(#3)，当前 %s", cur)
	}

	mu.Lock()
	healthy["landing-out-2"] = true
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-2" {
		t.Fatalf("备1恢复3次应平滑回切备1，当前 %s", cur)
	}

	mu.Lock()
	healthy["landing-out-1"] = true
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-1" {
		t.Fatalf("主恢复3次应回切主节点，当前 %s", cur)
	}

	// 5. 移除备1后验证 pruneRemoved 清理过期节点状态
	w = landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true,"failover_ids":["3"]}`)
	if w.Code != 200 {
		t.Fatalf("更新兜底列表失败: %d %s", w.Code, w.Body.String())
	}
	mgr.pruneRemoved(configGet())
	st := mgr.Snapshot(configGet(), configGet().Landings[0])
	if st == nil || len(st.Nodes) != 2 || st.Nodes[1].Tag != "landing-out-3" {
		t.Fatalf("更新后快照异常: %+v", st)
	}

	// 6. 关闭 remote_enabled 保留 failover_ids 草稿不报错
	w = landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":false}`)
	if w.Code != 200 {
		t.Fatalf("关闭 remote_enabled 应保留 failover_ids: %d %s", w.Code, w.Body.String())
	}
	if len(configGet().Landings[0].FailoverIDs) != 1 || configGet().Landings[0].FailoverIDs[0] != "3" {
		t.Fatalf("关闭远端不应清空 failover_ids")
	}

	// 7. 验证旧版 failover_remotes[] 升级自动拆分迁移（含相同远端去重、纯备用入站关闭、保留原优先级顺序与 direct）
	legacyCfg := Config{
		PanelPort: 15608, SSPort: 23456, AnyTLSPort: 23457, SocksPort: 23458, NaivePort: 23459,
		LandingsSchema: 2, LandingNextID: 3,
		Landings: []LandingService{
			{
				ID: "1", Name: "主节点A", Enabled: true, Port: 23461,
				RemoteEnabled: true, RemoteType: "ss",
				RemoteSS: RemoteSS{Host: "203.0.113.10", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: ssKeyPad},
				FailoverRemotes: []FailoverRemote{
					{ID: "1", Name: "共享SS备", Type: "ss", Host: "203.0.113.40", Port: 8389, Method: "2022-blake3-aes-128-gcm", Password: ssKeyRaw},
					{ID: "2", Name: "", Type: "socks", Host: "203.0.113.41", Port: 1081, User: "u1", Password: "p1"},
				},
				FailoverID: "direct",
			},
			{
				ID: "2", Name: "主节点B", Enabled: true, Port: 23462,
				RemoteEnabled: true, RemoteType: "ss",
				RemoteSS: RemoteSS{Host: "203.0.113.11", Port: 8388, Method: "2022-blake3-aes-128-gcm", Password: ssKeyPad},
				FailoverRemotes: []FailoverRemote{
					{ID: "1", Name: "重复SS备", Type: "ss", Host: "203.0.113.40", Port: 8389, Method: "2022-blake3-aes-128-gcm", Password: ssKeyPad},
				},
				FailoverID: "1",
			},
		},
	}
	changed, splitIDs := migrateLandingsWithSplit(&legacyCfg)
	if !changed || len(splitIDs) != 2 {
		t.Fatalf("应拆分出 2 个去重后的独立备用落地，got changed=%v splitIDs=%v", changed, splitIDs)
	}
	if legacyCfg.LandingsSchema != 3 || len(legacyCfg.Landings) != 4 {
		t.Fatalf("迁移后 schema/landings 数量异常: schema=%d len=%d", legacyCfg.LandingsSchema, len(legacyCfg.Landings))
	}
	// 主节点A 应关联 [3, 4, direct]，主节点B 应复用 #3 并关联 [3, 1]
	if strings.Join(legacyCfg.Landings[0].FailoverIDs, ",") != "3,4,direct" {
		t.Fatalf("主节点A 迁移后 failover_ids 异常: %v", legacyCfg.Landings[0].FailoverIDs)
	}
	if strings.Join(legacyCfg.Landings[1].FailoverIDs, ",") != "3,1" {
		t.Fatalf("主节点B 迁移后未去重复用 #3: %v", legacyCfg.Landings[1].FailoverIDs)
	}
	if legacyCfg.Landings[2].Enabled || !legacyCfg.Landings[2].RemoteEnabled || legacyCfg.Landings[2].RemoteSS.Password != ssKeyPad {
		t.Fatalf("拆分出的备1落地状态异常: %+v", legacyCfg.Landings[2])
	}
	if legacyCfg.Landings[3].Enabled || !legacyCfg.Landings[3].RemoteEnabled || legacyCfg.Landings[3].Name != "主节点A-备2" {
		t.Fatalf("拆分出的备2落地名称/状态异常: %+v", legacyCfg.Landings[3])
	}
	// 再次执行幂等不重复拆分
	changed2, splitIDs2 := migrateLandingsWithSplit(&legacyCfg)
	if changed2 || len(splitIDs2) != 0 {
		t.Fatalf("迁移必须幂等: changed=%v splitIDs=%v", changed2, splitIDs2)
	}
}

func makeSelfSignedTLSConfig(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
	pool := x509.NewCertPool()
	parsed, _ := x509.ParseCertificate(der)
	pool.AddCert(parsed)
	return &tls.Config{Certificates: []tls.Certificate{cert}}, &tls.Config{RootCAs: pool, ServerName: "127.0.0.1"}
}

func startMockSMTPServer(t *testing.T, implicitTLS bool, authMech string, srvTLS *tls.Config) (int, *[]string, func()) {
	t.Helper()
	var ln net.Listener
	var err error
	if implicitTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", srvTLS)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	received := []string{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				r := bufio.NewReader(conn)
				w := bufio.NewWriter(conn)
				writeLine := func(s string) {
					_, _ = w.WriteString(s + "\r\n")
					_ = w.Flush()
				}
				writeLine("220 mock.smtp ESMTP")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					upper := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
						writeLine("250-mock.smtp")
						if !implicitTLS {
							writeLine("250-STARTTLS")
						}
						writeLine("250 AUTH " + authMech)
					case upper == "STARTTLS":
						writeLine("220 Ready to start TLS")
						tlsConn := tls.Server(conn, srvTLS)
						if err := tlsConn.Handshake(); err != nil {
							return
						}
						conn = tlsConn
						r = bufio.NewReader(conn)
						w = bufio.NewWriter(conn)
					case strings.HasPrefix(upper, "AUTH PLAIN"):
						writeLine("235 Authentication successful")
					case upper == "AUTH LOGIN":
						writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
						_, _ = r.ReadString('\n')
						writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
						_, _ = r.ReadString('\n')
						writeLine("235 Authentication successful")
					case strings.HasPrefix(upper, "MAIL FROM:"):
						writeLine("250 OK")
					case strings.HasPrefix(upper, "RCPT TO:"):
						writeLine("250 OK")
					case upper == "DATA":
						writeLine("354 End data with <CR><LF>.<CR><LF>")
						var body strings.Builder
						for {
							dl, err := r.ReadString('\n')
							if err != nil {
								return
							}
							if strings.TrimRight(dl, "\r\n") == "." {
								break
							}
							body.WriteString(dl)
						}
						mu.Lock()
						received = append(received, body.String())
						mu.Unlock()
						writeLine("250 Queued")
					case upper == "QUIT":
						writeLine("221 Bye")
						return
					default:
						writeLine("250 OK")
					}
				}
			}(c)
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	return port, &received, func() {
		_ = ln.Close()
		<-done
	}
}

func TestNotifyTelegramEmailAndAPISecurity(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()

	// 1. Mock Telegram API
	var tgMu sync.Mutex
	var tgPayloads []map[string]any
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botfake-bot-token-999/sendMessage" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "description": "Unauthorized fake-bot-token-999"})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		tgMu.Lock()
		tgPayloads = append(tgPayloads, body)
		tgMu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer tgSrv.Close()

	// 2. Mock SMTP servers (SSL + STARTTLS/LOGIN)
	srvTLS, cliTLS := makeSelfSignedTLSConfig(t)
	sslPort, sslMsgs, closeSSL := startMockSMTPServer(t, true, "PLAIN", srvTLS)
	defer closeSSL()
	starttlsPort, starttlsMsgs, closeStartTLS := startMockSMTPServer(t, false, "LOGIN", srvTLS)
	defer closeStartTLS()

	oldTLS := notifyMgr.tlsConfigFn
	notifyMgr.tlsConfigFn = func(string) *tls.Config { return cliTLS.Clone() }
	t.Cleanup(func() { notifyMgr.tlsConfigFn = oldTLS })

	// 3. 保存提醒配置（同时启用 Telegram + SMTP SSL）
	saveReq := func(path string, body map[string]any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", srv.URL+"/admin/api/"+path, strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	code, res := saveReq("notify", map[string]any{
		"enabled":       true,
		"tg_enabled":    true,
		"tg_bot_token":  "fake-bot-token-999",
		"tg_chat_id":    "-100123456789, 987654321",
		"tg_api_base":   tgSrv.URL,
		"email_enabled": true,
		"smtp_host":     "127.0.0.1",
		"smtp_port":     sslPort,
		"smtp_tls":      "ssl",
		"smtp_user":     "sender@example.com",
		"smtp_pass":     "super-secret-smtp-pass",
		"email_to":      "ops@example.com, alert@example.com",
	})
	if code != 200 || res["has_tg_token"] != true || res["has_smtp_pass"] != true {
		t.Fatalf("保存通知配置失败: %d %+v", code, res)
	}
	// GET 绝不泄露明文 token / 密码
	req, _ := http.NewRequest("GET", srv.URL+"/admin/api/notify", nil)
	req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
	getResp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var rawGet strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := getResp.Body.Read(buf)
		if n > 0 {
			rawGet.Write(buf[:n])
		}
		if rerr != nil {
			break
		}
	}
	getResp.Body.Close()
	if strings.Contains(rawGet.String(), "fake-bot-token-999") || strings.Contains(rawGet.String(), "super-secret-smtp-pass") {
		t.Fatalf("GET /api/notify 泄露敏感凭证: %s", rawGet.String())
	}

	// 留空密钥保存应保留旧凭证
	code, res = saveReq("notify", map[string]any{
		"tg_bot_token": "",
		"smtp_pass":    "",
		"cert_days_warn": 10,
	})
	if code != 200 || res["has_tg_token"] != true || res["has_smtp_pass"] != true {
		t.Fatalf("留空保存覆盖了旧凭证: %d %+v", code, res)
	}

	// 4. 测试发送 Telegram + SMTP SSL
	code, res = saveReq("notify/test", map[string]any{"channel": "all"})
	if code != 200 {
		t.Fatalf("全渠道测试发送失败: %d %+v", code, res)
	}
	tgMu.Lock()
	tgCount := len(tgPayloads)
	tgMu.Unlock()
	if tgCount != 2 {
		t.Fatalf("Telegram 应向 2 个 chat_id 发送，实际 %d", tgCount)
	}
	if len(*sslMsgs) != 1 || !strings.Contains((*sslMsgs)[0], "Content-Type: text/plain; charset=UTF-8") {
		t.Fatalf("SMTP SSL 未收到正确编码邮件: %+v", *sslMsgs)
	}

	// 5. 测试 SMTP STARTTLS + AUTH LOGIN（直接表单即时测试未保存参数）
	code, res = saveReq("notify/test", map[string]any{
		"channel":   "email",
		"smtp_port": starttlsPort,
		"smtp_tls":  "starttls",
	})
	if code != 200 || len(*starttlsMsgs) != 1 {
		t.Fatalf("SMTP STARTTLS+LOGIN 测试失败: %d %+v msgs=%d", code, res, len(*starttlsMsgs))
	}

	// 6. 失败响应脱敏：Token 不能出现在错误信息中
	code, res = saveReq("notify/test", map[string]any{
		"channel":      "telegram",
		"tg_bot_token": "wrong-secret-token-xyz",
	})
	if code != 500 {
		t.Fatalf("错误 Token 应返回 500，实际 %d", code)
	}
	if errStr, _ := res["error"].(string); strings.Contains(errStr, "wrong-secret-token-xyz") {
		t.Fatalf("错误响应泄露了 Bot Token: %s", errStr)
	}

	// 7. 注入 / 非法格式拦截
	for _, bad := range []map[string]any{
		{"tg_enabled": true, "tg_chat_id": "invalid chat"},
		{"tg_enabled": true, "tg_api_base": "ftp://example.com"},
		{"email_enabled": true, "email_to": "bad-email"},
		{"email_enabled": true, "email_from": "a@example.com\r\nBcc:evil@example.com"},
		{"cert_days_warn": 100},
	} {
		code, _ := saveReq("notify", bad)
		if code != 400 {
			t.Fatalf("非法配置未拦截 (%+v): got %d", bad, code)
		}
	}

	// 8. 升级结果通知去重 + 日志记录上限 50 条裁剪
	tmpDir := t.TempDir()
	oldResPath := upgradeResultPath
	upgradeResultPath = filepath.Join(tmpDir, "upgrade.result")
	t.Cleanup(func() { upgradeResultPath = oldResPath })
	now := time.Now().Unix()
	upData, _ := json.Marshal(upgradeResult{Result: "success", TaskID: "task-v170-test", StartedAt: now - 30, FinishedAt: now})
	_ = os.WriteFile(upgradeResultPath, upData, 0600)

	localMgr := newNotifyManager()
	localMgr.checkUpgradeResult()
	localMgr.checkUpgradeResult() // 第二次应被 kv_state 去重
	if len(localMgr.queue) != 1 {
		t.Fatalf("升级通知去重失败，队列长度=%d", len(localMgr.queue))
	}

	for i := 0; i < 65; i++ {
		recordNotifyLog("test", "telegram", "batch", true, "ok")
	}
	logs := listNotifyLogs(50)
	if len(logs) != 50 {
		t.Fatalf("通知日志未裁剪至 50 条，实际 %d", len(logs))
	}
}

func startFakeSocks5Server(t *testing.T, wantUser, wantPass string) (int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				var hdr [2]byte
				if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 0x05 {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(conn, methods); err != nil {
					return
				}
				if wantUser != "" {
					_, _ = conn.Write([]byte{0x05, 0x02})
					var ah [2]byte
					if _, err := io.ReadFull(conn, ah[:]); err != nil {
						return
					}
					u := make([]byte, ah[1])
					if _, err := io.ReadFull(conn, u); err != nil {
						return
					}
					var pl [1]byte
					if _, err := io.ReadFull(conn, pl[:]); err != nil {
						return
					}
					p := make([]byte, pl[0])
					if _, err := io.ReadFull(conn, p); err != nil {
						return
					}
					if string(u) != wantUser || string(p) != wantPass {
						_, _ = conn.Write([]byte{0x01, 0x01})
						return
					}
					_, _ = conn.Write([]byte{0x01, 0x00})
				} else {
					_, _ = conn.Write([]byte{0x05, 0x00})
				}
				var req [4]byte
				if _, err := io.ReadFull(conn, req[:]); err != nil || req[0] != 0x05 || req[1] != 0x01 {
					return
				}
				var host string
				switch req[3] {
				case 0x01:
					var ip [4]byte
					if _, err := io.ReadFull(conn, ip[:]); err != nil {
						return
					}
					host = net.IP(ip[:]).String()
				case 0x03:
					var l [1]byte
					if _, err := io.ReadFull(conn, l[:]); err != nil {
						return
					}
					d := make([]byte, l[0])
					if _, err := io.ReadFull(conn, d); err != nil {
						return
					}
					host = string(d)
				case 0x04:
					var ip [16]byte
					if _, err := io.ReadFull(conn, ip[:]); err != nil {
						return
					}
					host = net.IP(ip[:]).String()
				default:
					return
				}
				var pb [2]byte
				if _, err := io.ReadFull(conn, pb[:]); err != nil {
					return
				}
				port := int(pb[0])<<8 | int(pb[1])
				up, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), time.Second)
				if err != nil {
					_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
				_ = conn.SetDeadline(time.Time{})
				go func() { _, _ = io.Copy(up, conn); _ = up.Close() }()
				_, _ = io.Copy(conn, up)
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, func() { _ = ln.Close() }
}

func TestLandingCreateOneStepWithRemoteFailoverAndAutoPort(t *testing.T) {
	landingFixture(t)
	ssKey := "AAAAAAAAAAAAAAAAAAAAAA=="

	// 先为预置落地 #1 开启远端出口，使之可作为备节点被引用
	if w1 := landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true}`); w1.Code != 200 {
		t.Fatalf("启用 #1 远端失败: %d %s", w1.Code, w1.Body.String())
	}

	// 1. 先创建纯备用落地 #2（空端口 + 空密码 + enabled=false）
	w2 := landingRequest(landingsHandler, `{
		"name": "纯备用节点",
		"port": 0,
		"password": "",
		"enabled": false,
		"remote_enabled": true,
		"remote_type": "socks",
		"remote_socks": {"host": "203.0.113.25", "port": 1080, "user": "u1", "password": "p1"}
	}`)
	if w2.Code != 200 {
		t.Fatalf("一步创建纯备用落地失败: %d %s", w2.Code, w2.Body.String())
	}
	var resp2 struct {
		Landing map[string]any `json:"landing"`
	}
	_ = json.Unmarshal(w2.Body.Bytes(), &resp2)
	if pass, _ := resp2.Landing["password"].(string); len(pass) < 16 {
		t.Fatalf("留空密码应自动生成强密码，got %q", pass)
	}
	if resp2.Landing["enabled"] != false {
		t.Fatalf("纯备用落地 enabled 应为 false")
	}

	// 2. 一步创建：不传端口（自动分配）+ 自定义密码 + 启用远端 + 关联多个既有落地节点（#1、#2）+ direct 兜底
	w := landingRequest(landingsHandler, `{
		"name": "一步落地",
		"password": "custom-inbound-pass",
		"enabled": true,
		"remote_enabled": true,
		"remote_type": "ss",
		"remote_ss": {"host": "203.0.113.20", "port": 8388, "method": "2022-blake3-aes-128-gcm", "password": "`+ssKey+`"},
		"failover_ids": ["1", "2", "direct"]
	}`)
	if w.Code != 200 {
		t.Fatalf("一步创建带主备落地失败: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		OK      bool           `json:"ok"`
		Landing map[string]any `json:"landing"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	gotPort := int(resp.Landing["port"].(float64))
	if gotPort < 10000 || gotPort > 65535 {
		t.Fatalf("自动分配端口超出 10000-65535 范围: %d", gotPort)
	}
	if resp.Landing["password"] != "custom-inbound-pass" {
		t.Fatalf("自定义入站密码未生效: %v", resp.Landing["password"])
	}
	if resp.Landing["remote_enabled"] != true {
		t.Fatalf("remote_enabled 应为 true: %v", resp.Landing["remote_enabled"])
	}
	chain, _ := resp.Landing["failover_chain"].([]any)
	if len(chain) != 4 {
		t.Fatalf("一步创建后故障转移链应包含 4 节点（主+#1+#2+direct），got %d: %+v", len(chain), chain)
	}
	if readSingBoxAPISecret() == "" {
		t.Fatalf("一步创建带故障转移应自动生成 SINGBOX_API_SECRET")
	}
}

func TestFailoverCheckLandingNowProbesPrimaryAndAllBackups(t *testing.T) {
	landingFixture(t)
	ssKey := "AAAAAAAAAAAAAAAAAAAAAA=="
	if w := landingRequest(landingsHandler, `{"name":"备1","enabled":false,"remote_enabled":true,"remote_type":"ss","remote_ss":{"host":"203.0.113.30","port":8388,"method":"2022-blake3-aes-128-gcm","password":"`+ssKey+`"}}`); w.Code != 200 {
		t.Fatalf("创建备1失败: %d %s", w.Code, w.Body.String())
	}
	if w := landingRequest(landingsHandler, `{"name":"备2","enabled":false,"remote_enabled":true,"remote_type":"socks","remote_socks":{"host":"203.0.113.31","port":1080,"user":"u2","password":"p2"}}`); w.Code != 200 {
		t.Fatalf("创建备2失败: %d %s", w.Code, w.Body.String())
	}
	w := landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":true,"failover_ids":["2","3"]}`)
	if w.Code != 200 {
		t.Fatalf("更新多备节点失败: %d %s", w.Code, w.Body.String())
	}
	secret := readSingBoxAPISecret()
	var mu sync.Mutex
	selected := "landing-out-1"
	healthy := map[string]bool{
		"landing-out-1": false, // 主节点故障
		"landing-out-2": true,
		"landing-out-3": false, // 备2也故障
	}
	probedCount := map[string]int{}
	clashSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies/landing-failover-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "landing-failover-1", "now": selected})
		case r.Method == http.MethodPut && r.URL.Path == "/proxies/landing-failover-1":
			var body struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			selected = body.Name
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delay"):
			tag := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			probedCount[tag]++
			if healthy[tag] {
				_ = json.NewEncoder(w).Encode(map[string]any{"delay": 33})
			} else {
				w.WriteHeader(http.StatusGatewayTimeout)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "timeout"})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer clashSrv.Close()

	mgr := newFailoverManager()
	mgr.apiBaseOverride = clashSrv.URL
	mgr.probeTimeout = 500 * time.Millisecond
	mgr.probeURLs = []string{"http://cp.cloudflare.com/generate_204"}
	mgr.singBoxActiveFn = func() bool { return true }

	// 场景 A：主节点第 1 次失败（未达切换阈值）时立即检测，仍必须探测全部主备节点
	st, err := mgr.CheckLandingNow(context.Background(), "1")
	if err != nil {
		t.Fatalf("CheckLandingNow: %v", err)
	}
	if len(st.Nodes) != 3 {
		t.Fatalf("预期 3 个节点状态，got %d", len(st.Nodes))
	}
	for _, nd := range st.Nodes {
		if !nd.Checked {
			t.Fatalf("主节点失败时 CheckLandingNow 漏测了节点 %s: %+v", nd.Tag, nd)
		}
	}
	if st.Nodes[0].Healthy || !st.Nodes[1].Healthy || st.Nodes[2].Healthy {
		t.Fatalf("主/备健康判定不符: %+v", st.Nodes)
	}

	// 场景 B：已处于备 1（故障转移态）时立即检测，仍必须探测主节点、备 1 与备 2
	mu.Lock()
	selected = "landing-out-2"
	healthy["landing-out-3"] = true
	probedCount = map[string]int{}
	mu.Unlock()
	st, err = mgr.CheckLandingNow(context.Background(), "1")
	if err != nil {
		t.Fatalf("CheckLandingNow(failed_over): %v", err)
	}
	mu.Lock()
	for _, tag := range []string{"landing-out-1", "landing-out-2", "landing-out-3"} {
		if probedCount[tag] == 0 {
			mu.Unlock()
			t.Fatalf("故障转移态下 CheckLandingNow 漏测了节点 %s", tag)
		}
	}
	mu.Unlock()
	if !st.Nodes[2].Healthy {
		t.Fatalf("备2恢复后状态未更新: %+v", st.Nodes[2])
	}
}

func TestProbeRemoteSocks5ProtocolAuthAndProxy(t *testing.T) {
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer targetSrv.Close()

	oldURLs := probeHTTPURLs
	probeHTTPURLs = []string{targetSrv.URL}
	t.Cleanup(func() { probeHTTPURLs = oldURLs })

	socksPort, stopSocks := startFakeSocks5Server(t, "alice", "secret123")
	defer stopSocks()

	// 1. 认证通过 + 真实 HTTP 代理成功
	okRes := probeRemoteEndpointDetail(remoteEndpointSpec{
		Protocol: "socks", Host: "127.0.0.1", Port: socksPort, User: "alice", Password: "secret123",
	}, 2*time.Second)
	if okRes.Status != "yes" || !strings.Contains(okRes.Reason, "SOCKS5 协议代理成功") {
		t.Fatalf("正常 SOCKS5 应返回 yes，got: %+v", okRes)
	}

	// 2. 密码错误应明确报认证失败
	badAuth := probeRemoteEndpointDetail(remoteEndpointSpec{
		Protocol: "socks", Host: "127.0.0.1", Port: socksPort, User: "alice", Password: "wrong",
	}, 2*time.Second)
	if badAuth.Status != "no" || !strings.Contains(badAuth.Reason, "认证失败") {
		t.Fatalf("错误密码应报认证失败，got: %+v", badAuth)
	}

	// 3. 指向非 SOCKS5 服务（纯 HTTP 服务）应报协议无效
	nonSocksPort := targetSrv.Listener.Addr().(*net.TCPAddr).Port
	nonSocks := probeRemoteEndpointDetail(remoteEndpointSpec{
		Protocol: "socks", Host: "127.0.0.1", Port: nonSocksPort, User: "alice", Password: "secret123",
	}, 2*time.Second)
	if nonSocks.Status != "no" {
		t.Fatalf("非 SOCKS5 端口不应误报 yes，got: %+v", nonSocks)
	}
}

func TestLandingProbeAndHealthCoverPrimaryAndBackups(t *testing.T) {
	landingFixture(t)
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer targetSrv.Close()

	oldURLs := probeHTTPURLs
	probeHTTPURLs = []string{targetSrv.URL}
	t.Cleanup(func() { probeHTTPURLs = oldURLs })

	p1, stop1 := startFakeSocks5Server(t, "u1", "p1")
	defer stop1()
	p2, stop2 := startFakeSocks5Server(t, "u2", "p2")
	defer stop2()

	// 先准备两个纯备用落地节点（#2 密码错，#3 密码正常）
	wBadBak := landingRequest(landingsHandler, `{
		"name": "错误备节点",
		"enabled": false,
		"remote_enabled": true,
		"remote_type": "socks",
		"remote_socks": {"host": "127.0.0.1", "port": `+strconv.Itoa(p2)+`, "user": "u2", "password": "bad"}
	}`)
	if wBadBak.Code != 200 {
		t.Fatalf("创建错误备节点失败: %d %s", wBadBak.Code, wBadBak.Body.String())
	}
	wGoodBak := landingRequest(landingsHandler, `{
		"name": "正常备节点",
		"enabled": false,
		"remote_enabled": true,
		"remote_type": "socks",
		"remote_socks": {"host": "127.0.0.1", "port": `+strconv.Itoa(p2)+`, "user": "u2", "password": "p2"}
	}`)
	if wGoodBak.Code != 200 {
		t.Fatalf("创建正常备节点失败: %d %s", wGoodBak.Code, wGoodBak.Body.String())
	}

	// 1. 保存前预检测草稿：主节点正常 + 备1(#2 密码错) + direct 兜底正常，且不修改已存配置
	beforeCfg := configGet()
	w := landingRequest(landingProbeHandler, `{
		"name": "预检测线路",
		"remote_enabled": true,
		"remote_type": "socks",
		"remote_socks": {"host": "127.0.0.1", "port": `+strconv.Itoa(p1)+`, "user": "u1", "password": "p1"},
		"failover_ids": ["2", "direct"]
	}`)
	if w.Code != 200 {
		t.Fatalf("landingProbeHandler 失败: %d %s", w.Code, w.Body.String())
	}
	var probeResp struct {
		OK      bool                     `json:"ok"`
		AllOK   bool                     `json:"all_ok"`
		Summary string                   `json:"summary"`
		Nodes   []landingNodeProbeResult `json:"nodes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &probeResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if probeResp.AllOK {
		t.Fatalf("备节点异常时 all_ok 应为 false")
	}
	if len(probeResp.Nodes) != 3 {
		t.Fatalf("预期返回 3 个节点（主+备+direct），got %d", len(probeResp.Nodes))
	}
	if probeResp.Nodes[0].Role != "primary" || probeResp.Nodes[0].Status != "yes" {
		t.Fatalf("主节点应为 yes，got %+v", probeResp.Nodes[0])
	}
	if probeResp.Nodes[1].Role != "backup" || probeResp.Nodes[1].Status != "no" || !strings.Contains(probeResp.Nodes[1].Reason, "认证失败") {
		t.Fatalf("备节点应报认证失败，got %+v", probeResp.Nodes[1])
	}
	if probeResp.Nodes[2].Protocol != "direct" || probeResp.Nodes[2].Status != "yes" {
		t.Fatalf("兜底 direct 应为 yes，got %+v", probeResp.Nodes[2])
	}
	if !strings.Contains(probeResp.Summary, "1/2 个备用节点异常") {
		t.Fatalf("摘要未指明备用节点异常: %s", probeResp.Summary)
	}
	if len(configGet().Landings) != len(beforeCfg.Landings) {
		t.Fatalf("预检测不应改动持久化配置")
	}

	// 2. 纯备用落地（入站关闭、远端启用）：healthHandler 也能检测其主+备远端
	wCreate := landingRequest(landingsHandler, `{
		"name": "纯备线路",
		"enabled": false,
		"remote_enabled": true,
		"remote_type": "socks",
		"remote_socks": {"host": "127.0.0.1", "port": `+strconv.Itoa(p1)+`, "user": "u1", "password": "p1"},
		"failover_ids": ["3"]
	}`)
	if wCreate.Code != 200 {
		t.Fatalf("创建纯备线路失败: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var created struct {
		Landing struct{ ID string `json:"id"` } `json:"landing"`
	}
	_ = json.Unmarshal(wCreate.Body.Bytes(), &created)
	wh := landingRequest(healthHandler, `{"target":"landing-`+created.Landing.ID+`"}`)
	if wh.Code != 200 {
		t.Fatalf("healthHandler 失败: %d %s", wh.Code, wh.Body.String())
	}
	var hResp struct {
		Summary string                   `json:"summary"`
		Nodes   []landingNodeProbeResult `json:"landing_nodes"`
	}
	_ = json.Unmarshal(wh.Body.Bytes(), &hResp)
	if len(hResp.Nodes) != 2 || hResp.Nodes[0].Status != "yes" || hResp.Nodes[1].Status != "yes" {
		t.Fatalf("healthHandler 未返回全部主备正常结果: %+v", hResp)
	}
	if !strings.Contains(hResp.Summary, "主节点与全部 1 个备用节点均正常") {
		t.Fatalf("healthHandler 摘要异常: %s", hResp.Summary)
	}
}
