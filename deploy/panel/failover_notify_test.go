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
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestLandingInlineFailoverRemotesMultiHopAndValidation(t *testing.T) {
	landingFixture(t)
	ssKeyRaw := "AAAAAAAAAAAAAAAAAAAAAA" // 无 padding，验证自动规范化
	ssKeyPad := "AAAAAAAAAAAAAAAAAAAAAA=="

	// 1. 校验拦截：坏协议、坏端口、SOCKS 缺凭证、SS 密钥无效、超 16 个、非法 host 空白
	for _, bad := range []struct {
		body string
		want string
	}{
		{`{"id":"1","remote_enabled":true,"failover_remotes":[{"type":"vmess","host":"203.0.113.30","port":8388}]}`, "ss 或 socks"},
		{`{"id":"1","remote_enabled":true,"failover_remotes":[{"type":"ss","host":"203.0.113.30","port":0,"password":"` + ssKeyPad + `"}]}`, "1-65535"},
		{`{"id":"1","remote_enabled":true,"failover_remotes":[{"type":"ss","host":"bad host","port":8388,"password":"` + ssKeyPad + `"}]}`, "有效远端地址"},
		{`{"id":"1","remote_enabled":true,"failover_remotes":[{"type":"socks","host":"203.0.113.30","port":1080,"user":"u","password":""}]}`, "用户名和密码"},
		{`{"id":"1","remote_enabled":true,"failover_remotes":[{"type":"socks","host":"203.0.113.30","port":1080,"user":"u:bad","password":"p"}]}`, "冒号或空白"},
		{`{"id":"1","remote_enabled":true,"failover_remotes":[{"type":"ss","host":"203.0.113.30","port":8388,"method":"2022-blake3-aes-128-gcm","password":"not-valid-base64!!!"}]}`, "base64"},
	} {
		w := landingRequest(landingUpdateHandler, bad.body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), bad.want) {
			t.Fatalf("应拦截非法 failover_remotes (%s): got %d %s", bad.want, w.Code, w.Body.String())
		}
	}

	// 2. 超出上限 16 个必须拦截
	tooMany := make([]FailoverRemote, 17)
	for i := range tooMany {
		tooMany[i] = FailoverRemote{Type: "ss", Host: "203.0.113.30", Port: 8388 + i, Password: ssKeyPad}
	}
	rawTooMany, _ := json.Marshal(map[string]any{"id": "1", "remote_enabled": true, "failover_remotes": tooMany})
	if w := landingRequest(landingUpdateHandler, string(rawTooMany)); w.Code != 400 || !strings.Contains(w.Body.String(), "16") {
		t.Fatalf("超 16 个应拒绝: %d %s", w.Code, w.Body.String())
	}

	// 3. 单个落地服务（failover_id=""）直接新增多个 SS + SOCKS5 转移节点 + direct 兜底
	w := landingRequest(landingUpdateHandler, `{
		"id":"1","remote_enabled":true,"failover_id":"direct",
		"failover_remotes":[
			{"name":"日本SS备","type":"ss","host":"203.0.113.30","port":8389,"password":"`+ssKeyRaw+`"},
			{"name":"","type":"socks","host":"203.0.113.31","port":1081,"user":"fbuser","password":"fbpass"}
		]
	}`)
	if w.Code != 200 {
		t.Fatalf("保存多转移节点失败: %d %s", w.Code, w.Body.String())
	}
	c := configGet()
	if c.SingBoxAPIPort <= 0 || readSingBoxAPISecret() == "" {
		t.Fatalf("启用内联转移节点后未自动分配 API 端口与密钥")
	}
	if len(c.Landings[0].FailoverRemotes) != 2 {
		t.Fatalf("转移节点数量异常: %+v", c.Landings[0].FailoverRemotes)
	}
	if c.Landings[0].FailoverRemotes[0].ID != "1" || c.Landings[0].FailoverRemotes[0].Password != ssKeyPad {
		t.Fatalf("SS 转移节点未规范化 ID/padding: %+v", c.Landings[0].FailoverRemotes[0])
	}
	if c.Landings[0].FailoverRemotes[1].ID != "2" {
		t.Fatalf("SOCKS5 转移节点 ID 异常: %+v", c.Landings[0].FailoverRemotes[1])
	}

	// 验证 cloneConfig 深拷贝隔离 FailoverRemotes
	cloned := cloneConfig(c)
	cloned.Landings[0].FailoverRemotes[0].Host = "mutated.example.com"
	if configGet().Landings[0].FailoverRemotes[0].Host != "203.0.113.30" {
		t.Fatalf("cloneConfig 未深拷贝 FailoverRemotes")
	}

	// 验证展开候选链顺序：主 -> 备1(SS) -> 备2(SOCKS5) -> direct
	chain := resolveLandingFailoverChain(c, c.Landings[0])
	if len(chain) != 4 ||
		chain[0].Tag != "landing-out-1" ||
		chain[1].Tag != "landing-out-1-fb-1" || chain[1].Name != "日本SS备" ||
		chain[2].Tag != "landing-out-1-fb-2" || !strings.Contains(chain[2].Name, "SOCKS5 203.0.113.31:1081") ||
		chain[3].Tag != "direct" {
		t.Fatalf("候选链异常: %+v", chain)
	}

	// 4. 多跳故障转移状态机：主故障 -> 备1(SS) -> 备1故障 -> 备2(SOCKS5) -> 备1恢复3次 -> 回切备1 -> 主恢复3次 -> 回切主
	secret := readSingBoxAPISecret()
	var mu sync.Mutex
	selected := "landing-out-1"
	healthy := map[string]bool{
		"landing-out-1":      true,
		"landing-out-1-fb-1": true,
		"landing-out-1-fb-2": true,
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
	// 主故障 2 次 -> 切到备1(SS)
	mu.Lock()
	healthy["landing-out-1"] = false
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur := selected
	mu.Unlock()
	if cur != "landing-out-1-fb-1" {
		t.Fatalf("主故障应切到备1(SS)，当前 %s", cur)
	}

	// 备1(SS) 也故障 2 次 -> 切到备2(SOCKS5)
	mu.Lock()
	healthy["landing-out-1-fb-1"] = false
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-1-fb-2" {
		t.Fatalf("备1故障应切到备2(SOCKS5)，当前 %s", cur)
	}

	// 备1(SS) 恢复 3 次 -> 从备2提升回备1
	mu.Lock()
	healthy["landing-out-1-fb-1"] = true
	mu.Unlock()
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mgr.CheckAll(ctx)
	mu.Lock()
	cur = selected
	mu.Unlock()
	if cur != "landing-out-1-fb-1" {
		t.Fatalf("备1恢复3次应平滑回切备1，当前 %s", cur)
	}

	// 主节点恢复 3 次 -> 平滑回切主节点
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

	// 5. 调整顺序并移除备1，验证 pruneRemoved 清理过期节点状态且保留有效 ID
	w = landingRequest(landingUpdateHandler, `{
		"id":"1","remote_enabled":true,"failover_id":"",
		"failover_remotes":[
			{"id":"2","name":"保留SOCKS备","type":"socks","host":"203.0.113.31","port":1081,"user":"fbuser","password":"fbpass"}
		]
	}`)
	if w.Code != 200 {
		t.Fatalf("更新转移节点失败: %d %s", w.Code, w.Body.String())
	}
	mgr.pruneRemoved(configGet())
	st := mgr.Snapshot(configGet(), configGet().Landings[0])
	if st == nil || len(st.Nodes) != 2 || st.Nodes[1].Tag != "landing-out-1-fb-2" {
		t.Fatalf("更新后快照异常: %+v", st)
	}

	// 6. 关闭 remote_enabled 保留草稿不报错
	w = landingRequest(landingUpdateHandler, `{"id":"1","remote_enabled":false}`)
	if w.Code != 200 {
		t.Fatalf("关闭 remote_enabled 应保留 failover_remotes 草稿: %d %s", w.Code, w.Body.String())
	}
	if len(configGet().Landings[0].FailoverRemotes) != 1 {
		t.Fatalf("关闭远端不应清空 failover_remotes 草稿")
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
