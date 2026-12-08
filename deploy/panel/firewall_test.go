package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fwReq(handler http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/", strings.NewReader(body))
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func mockFWEnv(t *testing.T, look func(string) (string, error), execFn func(string, ...string) (string, string, error)) {
	t.Helper()
	oldLook, oldExec := fwLookPath, fwExec
	oldSSH, oldGlob := fwSSHDConfigPaths, fwSSHDConfigGlob
	oldTCP, oldUDP := procNetTCPPaths, procNetUDPPaths
	fwLookPath = look
	fwExec = execFn
	tmp := t.TempDir()
	sshdCfg := filepath.Join(tmp, "sshd_config")
	_ = os.WriteFile(sshdCfg, []byte("# comment\nPort 2222\n"), 0600)
	fwSSHDConfigPaths = []string{sshdCfg}
	fwSSHDConfigGlob = ""

	// 模拟 /proc/net/tcp（23456=0x5BA0, 23458=0x5BA2, 23457=0x5BA1）与 udp（23457=0x5BA1）
	tcpFile := filepath.Join(tmp, "tcp")
	udpFile := filepath.Join(tmp, "udp")
	_ = os.WriteFile(tcpFile, []byte(
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 00000000:5BA0 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 100 1 0 100 0 0 10 0\n"+
			"   1: 00000000:5BA1 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 101 1 0 100 0 0 10 0\n"+
			"   2: 00000000:5BA2 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 102 1 0 100 0 0 10 0\n",
	), 0600)
	_ = os.WriteFile(udpFile, []byte(
		"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
			"   0: 00000000:5BA1 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 103 1 0 100 0 0 10 0\n",
	), 0600)
	procNetTCPPaths = []string{tcpFile}
	procNetUDPPaths = []string{udpFile}

	t.Cleanup(func() {
		fwLookPath = oldLook
		fwExec = oldExec
		fwSSHDConfigPaths = oldSSH
		fwSSHDConfigGlob = oldGlob
		procNetTCPPaths = oldTCP
		procNetUDPPaths = oldUDP
	})
}

func TestDeleteDefaultServicesCleanupAndEmptyList(t *testing.T) {
	landingFixture(t)
	dir, _ := installMockSystemBinaries(t)
	oldSB, oldCaddy := serviceSingBoxPath, serviceCaddyPath
	serviceSingBoxPath = filepath.Join(dir, "sing-box.json")
	serviceCaddyPath = filepath.Join(dir, "Caddyfile")
	t.Cleanup(func() {
		serviceSingBoxPath = oldSB
		serviceCaddyPath = oldCaddy
	})

	// 关闭防火墙外部命令干扰
	mockFWEnv(t, func(string) (string, error) { return "", os.ErrNotExist }, func(string, ...string) (string, string, error) {
		return "", "", os.ErrNotExist
	})

	c0 := configGet()
	c0.CaddyEnable = "false"
	c0.SvcSSEnabled = "true"
	c0.SvcAnyTLSEnabled = "true"
	c0.SvcNaiveEnabled = "true"
	c0.SvcSocksEnabled = "false"
	migrateServices(&c0)
	if err := configSet(c0); err != nil {
		t.Fatal(err)
	}
	if err := writeSecretsBatch(nil, nil, []secretKV{
		{"SS_METHOD", "2022-blake3-aes-128-gcm"},
		{"SS_KEY", "AAAAAAAAAAAAAAAAAAAAAA=="},
		{"ANYTLS_PASS", "at-pass"},
		{"ANYTLS_UUID", "11111111-2222-4333-8444-555555555555"},
		{"NAIVE_USER", "nvuser"},
		{"NAIVE_PASS", "nvpass"},
		{"SOCKS_USER", "skuser"},
		{"SOCKS_PASS", "skpass"},
	}); err != nil {
		t.Fatal(err)
	}

	// 删除全部 4 个默认代理服务，均应成功并彻底清理对应 secrets.env 凭证
	for _, id := range []string{"anytls", "naive", "ss", "socks"} {
		w := fwReq(serviceDeleteHandler, "POST", `{"id":"`+id+`"}`)
		if w.Code != 200 {
			t.Fatalf("删除默认服务 %s 失败: %d %s", id, w.Code, w.Body.String())
		}
	}

	// 验证磁盘 panel.json 明确包含 "services": [] 且无残留密钥
	rawConf, err := os.ReadFile(confPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawConf), `"services": []`) {
		t.Fatalf("删除全部服务后 panel.json 必须保留空数组 services: []，实际：\n%s", string(rawConf))
	}
	rawSec, _ := os.ReadFile(secretsPath)
	for _, k := range []string{"SS_KEY=", "ANYTLS_PASS=", "NAIVE_PASS=", "SOCKS_PASS="} {
		if strings.Contains(string(rawSec), k) {
			t.Fatalf("删除默认服务后仍残留密钥 %s:\n%s", k, string(rawSec))
		}
	}

	// dashboard / node 接口返回空数组与 services_schema=1，不会幽灵回退为旧 4 服务
	wDash := fwReq(dashboardHandler, "GET", "")
	var dash struct {
		Schema int              `json:"services_schema"`
		Items  []map[string]any `json:"service_items"`
	}
	if err := json.Unmarshal(wDash.Body.Bytes(), &dash); err != nil {
		t.Fatal(err)
	}
	if dash.Schema != 1 || dash.Items == nil || len(dash.Items) != 0 {
		t.Fatalf("清空全部服务后 dashboard 返回异常: schema=%d items=%#v", dash.Schema, dash.Items)
	}

	wNode := fwReq(nodeHandler, "GET", "")
	var node struct {
		Schema   int              `json:"services_schema"`
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal(wNode.Body.Bytes(), &node); err != nil {
		t.Fatal(err)
	}
	if node.Schema != 1 || node.Services == nil || len(node.Services) != 0 {
		t.Fatalf("清空全部服务后 node 返回异常: schema=%d services=%#v", node.Schema, node.Services)
	}

	// 删除后再新建服务应正常运行
	wNew := fwReq(servicesHandler, "POST", `{"type":"anytls","name":"新 AnyTLS","port":24555,"enabled":true}`)
	if wNew.Code != 200 {
		t.Fatalf("清空后重新创建服务失败: %d %s", wNew.Code, wNew.Body.String())
	}
	if len(effectiveServices(configGet())) != 1 {
		t.Fatalf("预期 1 个代理服务，got %d", len(effectiveServices(configGet())))
	}
}

func TestFirewallUFWInspectSyncAutoSyncAndProtect(t *testing.T) {
	landingFixture(t)
	dir, _ := installMockSystemBinaries(t)
	oldSB, oldCaddy := serviceSingBoxPath, serviceCaddyPath
	serviceSingBoxPath = filepath.Join(dir, "sing-box.json")
	serviceCaddyPath = filepath.Join(dir, "Caddyfile")
	t.Cleanup(func() {
		serviceSingBoxPath = oldSB
		serviceCaddyPath = oldCaddy
	})

	c := configGet()
	c.PanelPort = 23456
	c.SSPort = 23457
	c.AnyTLSPort = 23458
	c.NaivePort = 23460
	c.CaddyEnable = "false"
	c.SvcSSEnabled = "true"
	c.SvcAnyTLSEnabled = "true"
	c.SvcNaiveEnabled = "false"
	c.SvcSocksEnabled = "false"
	c.Landings = nil
	migrateServices(&c)
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	_ = writeSecretsBatch(nil, nil, []secretKV{
		{"SS_METHOD", "2022-blake3-aes-128-gcm"},
		{"SS_KEY", "AAAAAAAAAAAAAAAAAAAAAA=="},
		{"ANYTLS_PASS", "pass123"},
		{"ANYTLS_UUID", "11111111-2222-4333-8444-555555555555"},
	})

	// 模拟有状态的 UFW 规则集
	type ufwEntry struct {
		spec    string
		comment string
	}
	entries := []ufwEntry{
		{"22/tcp", "OpenSSH"},
		{"2222/tcp", "custom-ssh"},
		{"23456/tcp", "ansgo"},
		{"23457/tcp", "ansgo"}, // 故意缺少 23457/udp 和 23458/tcp
	}
	var calls []string

	renderNumbered := func() string {
		var b strings.Builder
		b.WriteString("Status: active\n\n     To                         Action      From\n     --                         ------      ----\n")
		for i, e := range entries {
			line := fmt.Sprintf("[%2d] %-26s ALLOW IN    Anywhere", i+1, e.spec)
			if e.comment != "" {
				line += " # " + e.comment
			}
			b.WriteString(line + "\n")
		}
		return b.String()
	}

	mockFWEnv(t, func(name string) (string, error) {
		if name == "ufw" {
			return "/usr/sbin/ufw", nil
		}
		return "", os.ErrNotExist
	}, func(name string, args ...string) (string, string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if name != "ufw" {
			return "", "", os.ErrNotExist
		}
		if len(args) >= 2 && args[0] == "status" && args[1] == "verbose" {
			return "Status: active\nLogging: on (low)\nDefault: deny (incoming), allow (outgoing), disabled (routed)\n", "", nil
		}
		if len(args) >= 2 && args[0] == "status" && args[1] == "numbered" {
			return renderNumbered(), "", nil
		}
		if len(args) >= 2 && args[0] == "allow" {
			spec := args[1]
			comment := ""
			if len(args) >= 4 && args[2] == "comment" {
				comment = args[3]
			}
			entries = append(entries, ufwEntry{spec: spec, comment: comment})
			return "Rule added\n", "", nil
		}
		if len(args) >= 3 && args[0] == "--force" && args[1] == "delete" {
			n := 0
			_, _ = fmt.Sscanf(args[2], "%d", &n)
			if n >= 1 && n <= len(entries) {
				entries = append(entries[:n-1], entries[n:]...)
				return "Rule deleted\n", "", nil
			}
			return "", "bad rule num", fmt.Errorf("bad rule num")
		}
		return "", "", nil
	})

	// 1. GET /api/firewall：识别 UFW、SSH(22, 2222) 与面板(23456)保护、SS(23457) partial 缺 UDP、AnyTLS(23458) missing
	wGet := fwReq(firewallHandler, "GET", "")
	if wGet.Code != 200 {
		t.Fatalf("GET /api/firewall 失败: %d %s", wGet.Code, wGet.Body.String())
	}
	var snap fwSnapshot
	if err := json.Unmarshal(wGet.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Backend != "ufw" || !snap.Active || !snap.Enforcing || snap.MissingCount != 2 {
		t.Fatalf("UFW 快照状态异常: backend=%s active=%v enforcing=%v missing=%d", snap.Backend, snap.Active, snap.Enforcing, snap.MissingCount)
	}
	if !isProtectedPort(22, snap.ProtectedPorts) || !isProtectedPort(2222, snap.ProtectedPorts) || !isProtectedPort(23456, snap.ProtectedPorts) {
		t.Fatalf("受保护端口缺少 SSH 或面板端口: %v", snap.ProtectedPorts)
	}
	byPort := map[int]fwRequiredPort{}
	for _, rp := range snap.RequiredPorts {
		byPort[rp.Port] = rp
	}
	if byPort[23457].FirewallAllowed != "partial" || len(byPort[23457].MissingProtocols) != 1 || byPort[23457].MissingProtocols[0] != "udp" {
		t.Fatalf("SS 23457 应为 partial 缺 udp，got %+v", byPort[23457])
	}
	if byPort[23458].FirewallAllowed != "no" || !byPort[23458].TCPListening {
		t.Fatalf("AnyTLS 23458 应为 listening=true 且 firewall=no，got %+v", byPort[23458])
	}

	// 2. 禁止删除 SSH(22/2222) 与面板(23456)端口，且拒绝非法 action(如 drop)
	for _, body := range []string{
		`{"action":"delete","port":22,"proto":"tcp"}`,
		`{"action":"delete","port":2222,"proto":"tcp"}`,
		`{"action":"delete","port":23456,"proto":"tcp"}`,
		`{"action":"drop","port":8080,"proto":"tcp"}`,
	} {
		wBad := fwReq(firewallRuleHandler, "POST", body)
		if wBad.Code != 400 {
			t.Fatalf("危险防火墙操作应被 400 拒绝 (%s): got %d %s", body, wBad.Code, wBad.Body.String())
		}
	}

	// 3. 一键同步全部缺失端口（应补齐 23457/udp 和 23458/tcp）
	wSync := fwReq(firewallSyncHandler, "POST", `{}`)
	if wSync.Code != 200 {
		t.Fatalf("一键同步失败: %d %s", wSync.Code, wSync.Body.String())
	}
	var syncResp struct {
		Opened   []string   `json:"opened"`
		Firewall fwSnapshot `json:"firewall"`
	}
	_ = json.Unmarshal(wSync.Body.Bytes(), &syncResp)
	if syncResp.Firewall.MissingCount != 0 || len(syncResp.Opened) != 2 {
		t.Fatalf("一键同步后应零缺失，opened=%v missing=%d", syncResp.Opened, syncResp.Firewall.MissingCount)
	}

	// 4. 修改 AnyTLS 端口 23458 -> 24458：自动放行 24458/tcp 并自动清理旧规则 23458/tcp
	wUpd := fwReq(serviceUpdateHandler, "POST", `{"id":"anytls","port":24458}`)
	if wUpd.Code != 200 {
		t.Fatalf("修改 AnyTLS 端口失败: %d %s", wUpd.Code, wUpd.Body.String())
	}
	var updResp struct {
		Firewall *fwSyncSummary `json:"firewall"`
	}
	_ = json.Unmarshal(wUpd.Body.Bytes(), &updResp)
	if updResp.Firewall == nil || len(updResp.Firewall.Opened) != 1 || updResp.Firewall.Opened[0] != "24458/tcp" || len(updResp.Firewall.Removed) != 1 || updResp.Firewall.Removed[0] != "23458/tcp" {
		t.Fatalf("修改端口后防火墙自动同步异常: %+v", updResp.Firewall)
	}

	// 5. 关闭 auto_cleanup 后删除 SS 服务：只停服务删密钥，保留旧放行规则
	wSet := fwReq(firewallSettingsHandler, "POST", `{"auto_sync":true,"auto_cleanup":false}`)
	if wSet.Code != 200 {
		t.Fatalf("保存防火墙策略失败: %d %s", wSet.Code, wSet.Body.String())
	}
	wDel := fwReq(serviceDeleteHandler, "POST", `{"id":"ss"}`)
	if wDel.Code != 200 {
		t.Fatalf("删除 SS 服务失败: %d %s", wDel.Code, wDel.Body.String())
	}
	hasSSRule := false
	for _, e := range entries {
		if strings.HasPrefix(e.spec, "23457/") {
			hasSSRule = true
		}
	}
	if !hasSSRule {
		t.Fatalf("auto_cleanup=false 时不应自动删除旧规则 23457")
	}

	// 6. 手动放行 & 移除规则
	wAllow := fwReq(firewallRuleHandler, "POST", `{"action":"allow","port":28888,"proto":"both","comment":"my-test"}`)
	if wAllow.Code != 200 {
		t.Fatalf("手动放行失败: %d %s", wAllow.Code, wAllow.Body.String())
	}
	wRemove := fwReq(firewallRuleHandler, "POST", `{"action":"delete","port":28888,"proto":"both"}`)
	if wRemove.Code != 200 {
		t.Fatalf("手动移除放行失败: %d %s", wRemove.Code, wRemove.Body.String())
	}
	for _, e := range entries {
		if strings.HasPrefix(e.spec, "28888/") {
			t.Fatalf("28888 规则移除后仍残留: %+v", entries)
		}
	}
}

func TestFirewallNFTablesFirewalldIPTablesAndDocker(t *testing.T) {
	landingFixture(t)
	c := configGet()
	c.PanelPort = 23456
	c.CaddyEnable = "false"
	c.SvcAnyTLSEnabled = "true"
	c.AnyTLSPort = 23458
	c.SvcSSEnabled = "false"
	c.SvcNaiveEnabled = "false"
	c.SvcSocksEnabled = "false"
	c.Landings = nil
	migrateServices(&c)
	_ = configSet(c)

	// 1. nftables：含 trailing drop handle 99，应使用 position 99 插入放行规则
	var nftCmds []string
	nftRuleset := `table inet filter {
	chain input { # handle 1
		type filter hook input priority 0; policy accept;
		ct state established,related accept # handle 2
		tcp dport 22 accept # handle 3
		tcp dport 23456 accept comment "ansgo" # handle 4
		drop # handle 99
	}
}`
	mockFWEnv(t, func(name string) (string, error) {
		if name == "nft" {
			return "/usr/sbin/nft", nil
		}
		return "", os.ErrNotExist
	}, func(name string, args ...string) (string, string, error) {
		nftCmds = append(nftCmds, name+" "+strings.Join(args, " "))
		if name == "nft" && len(args) >= 3 && args[0] == "-a" && args[1] == "list" {
			return nftRuleset, "", nil
		}
		return "", "", nil
	})
	snapNFT := inspectFirewallState(c)
	if snapNFT.Backend != "nftables" || !snapNFT.Enforcing || snapNFT.MissingCount != 1 {
		t.Fatalf("nftables 解析异常: %+v", snapNFT)
	}
	if err := openFirewallPortOnSnap(snapNFT, 23458, "tcp", "ansgo"); err != nil {
		t.Fatalf("nftables 放行失败: %v", err)
	}
	wantNFT := "nft insert rule inet filter input position 99 tcp dport 23458 accept comment ansgo"
	if len(nftCmds) == 0 || nftCmds[len(nftCmds)-1] != wantNFT {
		t.Fatalf("nftables 应插在 drop handle 前:\ngot : %v\nwant: %s", nftCmds, wantNFT)
	}

	// 2. firewalld：解析 services(ssh/https) 与 ports
	var fwdCmds []string
	mockFWEnv(t, func(name string) (string, error) {
		if name == "firewall-cmd" {
			return "/usr/bin/firewall-cmd", nil
		}
		return "", os.ErrNotExist
	}, func(name string, args ...string) (string, string, error) {
		fwdCmds = append(fwdCmds, name+" "+strings.Join(args, " "))
		if len(args) == 1 && args[0] == "--state" {
			return "running\n", "", nil
		}
		if len(args) == 1 && args[0] == "--list-all" {
			return "public (active)\n  target: default\n  services: ssh https\n  ports: 23456/tcp\n", "", nil
		}
		return "success\n", "", nil
	})
	snapFWD := inspectFirewallState(c)
	if snapFWD.Backend != "firewalld" || !snapFWD.Enforcing || snapFWD.MissingCount != 1 {
		t.Fatalf("firewalld 解析异常: %+v", snapFWD)
	}
	if err := openFirewallPortOnSnap(snapFWD, 23458, "tcp", "ansgo"); err != nil {
		t.Fatalf("firewalld 放行失败: %v", err)
	}
	joinedFWD := strings.Join(fwdCmds, "\n")
	if !strings.Contains(joinedFWD, "--add-port=23458/tcp") || !strings.Contains(joinedFWD, "--permanent --add-port=23458/tcp") {
		t.Fatalf("firewalld 应同时写入运行时与永久规则: %s", joinedFWD)
	}

	// 3. iptables：解析 DROP 规则行号并在其前插入
	var iptCmds []string
	mockFWEnv(t, func(name string) (string, error) {
		if name == "iptables" {
			return "/usr/sbin/iptables", nil
		}
		return "", os.ErrNotExist
	}, func(name string, args ...string) (string, string, error) {
		iptCmds = append(iptCmds, name+" "+strings.Join(args, " "))
		if len(args) == 2 && args[0] == "-S" && args[1] == "INPUT" {
			return "-P INPUT ACCEPT\n-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT\n-A INPUT -p tcp -m tcp --dport 23456 -j ACCEPT\n-A INPUT -j DROP\n", "", nil
		}
		if len(args) >= 2 && args[0] == "-C" {
			return "", "No rule", fmt.Errorf("exit 1")
		}
		return "", "", nil
	})
	snapIPT := inspectFirewallState(c)
	if snapIPT.Backend != "iptables" || !snapIPT.Enforcing || snapIPT.iptDropLine != 3 {
		t.Fatalf("iptables 解析异常: backend=%s enf=%v dropLine=%d", snapIPT.Backend, snapIPT.Enforcing, snapIPT.iptDropLine)
	}
	if err := openFirewallPortOnSnap(snapIPT, 23458, "tcp", "ansgo"); err != nil {
		t.Fatalf("iptables 放行失败: %v", err)
	}
	if !strings.Contains(strings.Join(iptCmds, "\n"), "iptables -I INPUT 3 -p tcp --dport 23458") {
		t.Fatalf("iptables 应在 DROP 规则行(3)之前插入: %v", iptCmds)
	}

	// 4. Docker 模式：只返回宿主机命令与对账，拒绝修改操作
	t.Setenv("ANSGO_DOCKER", "1")
	wDoc := fwReq(firewallHandler, "GET", "")
	if wDoc.Code != 200 {
		t.Fatalf("Docker GET /api/firewall 失败: %d %s", wDoc.Code, wDoc.Body.String())
	}
	var docSnap fwSnapshot
	_ = json.Unmarshal(wDoc.Body.Bytes(), &docSnap)
	if docSnap.Supported || docSnap.Backend != "docker-host" || len(docSnap.HostCommands) < 3 {
		t.Fatalf("Docker 防火墙快照异常: %+v", docSnap)
	}
	if w := fwReq(firewallSyncHandler, "POST", `{}`); w.Code != 400 {
		t.Fatalf("Docker 模式 sync 应返回 400: %d", w.Code)
	}
}
