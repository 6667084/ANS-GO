package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// installMockSystemBinaries 在临时目录部署可控的 ansgo-genconf 与 systemctl 桩脚本，
// 通过环境变量控制退出码并把全部调用顺序记录到 logPath。
func installMockSystemBinaries(t *testing.T) (dir, logPath string) {
	t.Helper()
	dir = t.TempDir()
	logPath = filepath.Join(dir, "cmd.log")
	oldGen := binGenConf
	binGenConf = filepath.Join(dir, "ansgo-genconf")
	t.Cleanup(func() { binGenConf = oldGen })
	t.Setenv("ANSGO_MOCK_LOG", logPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	genScript := `#!/bin/sh
printf 'genconf %s\n' "$*" >> "$ANSGO_MOCK_LOG"
if [ "${MOCK_GENCONF_FAIL:-0}" = "1" ]; then
  echo "mock genconf failed" >&2
  exit 1
fi
exit 0
`
	sysScript := `#!/bin/sh
printf 'systemctl %s\n' "$*" >> "$ANSGO_MOCK_LOG"
case "$1" in
enable)
  [ "${MOCK_ENABLE_FAIL:-0}" = "1" ] && exit 1
  exit 0
  ;;
stop)
  [ "${MOCK_STOP_FAIL:-0}" = "1" ] && exit 1
  exit 0
  ;;
disable)
  [ "${MOCK_DISABLE_FAIL:-0}" = "1" ] && exit 1
  exit 0
  ;;
restart)
  if [ "${MOCK_RESTART_FAIL_ONCE:-0}" = "1" ] && [ ! -f "$ANSGO_MOCK_LOG.restarted" ]; then
    touch "$ANSGO_MOCK_LOG.restarted"
    exit 1
  fi
  [ "${MOCK_RESTART_FAIL:-0}" = "1" ] && exit 1
  exit 0
  ;;
is-active)
  if [ "${MOCK_ACTIVE_STATE:-active}" = "active" ]; then
    echo active
    exit 0
  fi
  echo "${MOCK_ACTIVE_STATE}"
  exit 3
  ;;
esac
exit 0
`
	if err := os.WriteFile(binGenConf, []byte(genScript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(sysScript), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, logPath
}

// ---------- [C1] writeAcmeAccountConf Shell 注入与输入校验 ----------

func TestC1_AcmeCredAndEmailValidationAndQuoting(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()

	origAccount := acmeAccountConf
	acmeAccountConf = filepath.Join(t.TempDir(), "account.conf")
	t.Cleanup(func() { acmeAccountConf = origAccount })

	badPayloads := []map[string]any{
		{"dynu_api_key": "abc';id;#"},
		{"dynu_api_key": "abc$(whoami)"},
		{"dynu_api_key": "abc`id`"},
		{"dynu_api_key": "abc\"def"},
		{"dynu_api_key": "abc def"},
		{"dynu_api_key": "abc\ndef"},
		{"dynu_client_id": "cid;rm"},
		{"dynu_secret": "sec$1"},
		{"acme_email": "bad-email"},
		{"acme_email": "a@localhost"},
		{"acme_email": "Name <a@example.com>"},
		{"acme_email": "a'b@example.com"},
		{"acme_email": "a@example.com;id"},
	}
	for _, endpoint := range []string{"/admin/api/cert/config", "/admin/api/cert/issue"} {
		for _, payload := range badPayloads {
			raw, _ := json.Marshal(payload)
			req, _ := http.NewRequest("POST", srv.URL+endpoint, bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %v: %v", endpoint, payload, err)
			}
			resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Errorf("%s payload %v: want 400, got %d", endpoint, payload, resp.StatusCode)
			}
		}
	}

	// 仅更新 acme_email（ACME 模式，未设 Dynu 凭证）也必须同步写入 account.conf。
	raw, _ := json.Marshal(map[string]any{"acme_email": "ops@example.com"})
	req, _ := http.NewRequest("POST", srv.URL+"/admin/api/cert/config", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("仅更新 acme_email 应返回 200，实际 %d", resp.StatusCode)
	}
	accData, err := os.ReadFile(acmeAccountConf)
	if err != nil || !strings.Contains(string(accData), "ACCOUNT_EMAIL='ops@example.com'") {
		t.Fatalf("仅更新 acme_email 未写入 account.conf: %q (%v)", string(accData), err)
	}

	// 底层 writeAcmeAccountConf 必须对单引号执行 POSIX 转义并拒绝换行。
	if err := writeAcmeAccountConf(Config{DynuAPIKey: "a'b"}); err != nil {
		t.Fatalf("writeAcmeAccountConf single quote: %v", err)
	}
	accData, _ = os.ReadFile(acmeAccountConf)
	if !strings.Contains(string(accData), `DYNU_API_KEY='a'\''b'`) {
		t.Fatalf("未做 POSIX 单引号转义: %s", string(accData))
	}
	if err := writeAcmeAccountConf(Config{DynuAPIKey: "a\nb"}); err == nil {
		t.Fatal("writeAcmeAccountConf 应拒绝包含换行的值")
	}
}

// ---------- [H1] validateDisguise 防注入 + settingsHandler 失败回滚 ----------

func TestH1_ValidateDisguiseAndSettingsRollback(t *testing.T) {
	validCases := []string{
		"page",
		"proxy:https://example.com",
		"proxy:http://example.com:8080/path",
		"proxy:https://203.0.113.10:8443",
		"proxy:https://[2001:db8::1]:8443",
	}
	for _, v := range validCases {
		if !validateDisguise(v) {
			t.Errorf("合法伪装值被误拒: %q", v)
		}
	}
	invalidCases := []string{
		"",
		"proxy:",
		"proxy:ftp://example.com",
		"proxy:http://",
		"proxy:https://user:pass@example.com",
		"proxy:https://example.com:99999",
		"proxy:https://example.com\nrespond 200",
		"proxy:https://example.com { respond 200 }",
		"proxy:https://example.com#frag",
		`proxy:https://example.com/"x"`,
		"proxy:https://example.com/'x'",
		`proxy:https://example.com/\x`,
		"proxy:https://example.com/$ENV",
		"proxy:http://bad..example.com",
	}
	for _, v := range invalidCases {
		if validateDisguise(v) {
			t.Errorf("非法/注入伪装值未被拒绝: %q", v)
		}
	}

	// settingsHandler 修改伪装配置触发 Caddy 重载失败时，必须完整回滚 panel.json。
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()
	installMockSystemBinaries(t)
	t.Setenv("MOCK_GENCONF_FAIL", "1")

	beforeCfg := configGet()
	code, _ := postSettings(t, srv, cookie, map[string]any{
		"panel_title":    "WillRollback",
		"disguise_panel": "page",
	})
	if code != 500 {
		t.Fatalf("Caddy 重载失败应返回 500，实际 %d", code)
	}
	afterMem := configGet()
	afterDisk, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if afterMem.DisguisePanel != beforeCfg.DisguisePanel || afterMem.PanelTitle != beforeCfg.PanelTitle {
		t.Fatalf("内存配置未回滚: got %+v, want %+v", afterMem, beforeCfg)
	}
	if afterDisk.DisguisePanel != beforeCfg.DisguisePanel || afterDisk.PanelTitle != beforeCfg.PanelTitle {
		t.Fatalf("磁盘 panel.json 未回滚: got %+v, want %+v", afterDisk, beforeCfg)
	}
}

// ---------- [H6] 证书签发命令超时 ----------

func TestH6_CertIssueCommandTimeout(t *testing.T) {
	if got := commandTimeout(binCertIssue); got != 330*time.Second {
		t.Fatalf("binCertIssue timeout = %v, want 330s", got)
	}
	if got := commandTimeout("bash", binCertIssue); got != 330*time.Second {
		t.Fatalf("bash binCertIssue timeout = %v, want 330s", got)
	}
	if got := commandTimeout(binAcme, "--renew"); got != 300*time.Second {
		t.Fatalf("binAcme timeout = %v, want 300s", got)
	}
	if got := commandTimeout(binGenConf, "all"); got != 90*time.Second {
		t.Fatalf("binGenConf timeout = %v, want 90s", got)
	}
}

// ---------- [H7] 落地事务按需 enable/disable sing-box 及失败回滚 ----------

func TestH7_LandingEnableDisableSingBoxLifecycle(t *testing.T) {
	landingFixture(t)
	_, logPath := installMockSystemBinaries(t)
	// 恢复使用真实的默认落地应用函数（走 mock genconf + mock systemctl）。
	landingApply = applySingBoxForCurrentConfig

	// 初始：主服务全关且无落地（needSB = false）。
	c := configGet()
	c.SvcSSEnabled, c.SvcAnyTLSEnabled, c.SvcSocksEnabled = "false", "false", "false"
	c.Landings = nil
	c.LandingNextID = 1
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}

	// 1. 仅创建一个启用落地 -> 必须 enable + restart sing-box。
	w := landingRequest(landingsHandler, `{"name":"only-landing","port":23101}`)
	if w.Code != 200 {
		t.Fatalf("创建落地失败: %d %s", w.Code, w.Body.String())
	}
	calls, _ := os.ReadFile(logPath)
	s := string(calls)
	for _, want := range []string{"genconf sing-box", "systemctl enable sing-box", "systemctl restart sing-box", "systemctl is-active sing-box"} {
		if !strings.Contains(s, want) {
			t.Fatalf("缺少 %q，实际调用:\n%s", want, s)
		}
	}

	// 2. 删除唯一落地（needSB: true -> false）-> 必须 stop + disable sing-box。
	_ = os.WriteFile(logPath, nil, 0600)
	w = landingRequest(landingDeleteHandler, `{"id":"1"}`)
	if w.Code != 200 {
		t.Fatalf("删除落地失败: %d %s", w.Code, w.Body.String())
	}
	calls, _ = os.ReadFile(logPath)
	s = string(calls)
	for _, want := range []string{"genconf sing-box", "systemctl stop sing-box", "systemctl disable sing-box"} {
		if !strings.Contains(s, want) {
			t.Fatalf("删除最后落地后缺少 %q，实际调用:\n%s", want, s)
		}
	}

	// 3. needSB: false -> true 时 restart 失败 -> 必须回滚配置并 stop + disable sing-box。
	_ = os.WriteFile(logPath, nil, 0600)
	t.Setenv("MOCK_RESTART_FAIL_ONCE", "1")
	w = landingRequest(landingsHandler, `{"name":"fail-landing","port":23102}`)
	if w.Code != 500 {
		t.Fatalf("restart 失败应返回 500，实际 %d %s", w.Code, w.Body.String())
	}
	if len(configGet().Landings) != 0 {
		t.Fatalf("失败未回滚内存 landings: %+v", configGet().Landings)
	}
	calls, _ = os.ReadFile(logPath)
	s = string(calls)
	if !strings.Contains(s, "systemctl stop sing-box") || !strings.Contains(s, "systemctl disable sing-box") {
		t.Fatalf("回滚未恢复 sing-box 为 stop/disable:\n%s", s)
	}
}

// ---------- [H8] serviceHandler / portHandler / keyHandler 事务、回滚与冲突校验 ----------

func TestH8_ServiceHandlerPortConflictNaiveAndRollback(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()
	_, logPath := installMockSystemBinaries(t)

	postSvc := func(target, action string) *http.Response {
		raw, _ := json.Marshal(map[string]string{"target": target, "action": action})
		req, _ := http.NewRequest("POST", srv.URL+"/admin/api/service", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. 启动 ss 时若端口与面板冲突 -> 400 拒绝且配置不变。
	c := configGet()
	c.SSPort = c.PanelPort
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	resp := postSvc("ss", "start")
	resp.Body.Close()
	if resp.StatusCode != 400 || configGet().SvcSSEnabled == "true" {
		t.Fatalf("端口冲突未拦截: code=%d enabled=%s", resp.StatusCode, configGet().SvcSSEnabled)
	}

	// 2. 启动 ss 时 genconf 失败 -> 500 且回滚 SvcSSEnabled=false。
	c.SSPort = 33899
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MOCK_GENCONF_FAIL", "1")
	resp = postSvc("ss", "start")
	resp.Body.Close()
	if resp.StatusCode != 500 || configGet().SvcSSEnabled != "false" {
		t.Fatalf("genconf 失败未报错或未回滚: code=%d enabled=%s", resp.StatusCode, configGet().SvcSSEnabled)
	}
	t.Setenv("MOCK_GENCONF_FAIL", "0")

	// 3. CaddyEnable=true 时 stop naive -> SvcNaiveEnabled=false + restart caddy，绝不 stop caddy。
	c = configGet()
	c.CaddyEnable = "true"
	c.SvcNaiveEnabled = "true"
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(logPath, nil, 0600)
	resp = postSvc("naive", "stop")
	resp.Body.Close()
	if resp.StatusCode != 200 || configGet().SvcNaiveEnabled != "false" {
		t.Fatalf("stop naive 失败: code=%d enabled=%s", resp.StatusCode, configGet().SvcNaiveEnabled)
	}
	calls, _ := os.ReadFile(logPath)
	if strings.Contains(string(calls), "systemctl stop caddy") || !strings.Contains(string(calls), "systemctl restart caddy") {
		t.Fatalf("CaddyEnable=true 停 naive 不应停死 caddy:\n%s", string(calls))
	}

	// 4. CaddyEnable=false 时 stop naive -> stop + disable caddy。
	c = configGet()
	c.CaddyEnable = "false"
	c.SvcNaiveEnabled = "true"
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(logPath, nil, 0600)
	resp = postSvc("naive", "stop")
	resp.Body.Close()
	if resp.StatusCode != 200 || configGet().SvcNaiveEnabled != "false" {
		t.Fatalf("--no-caddy stop naive 失败: code=%d enabled=%s", resp.StatusCode, configGet().SvcNaiveEnabled)
	}
	calls, _ = os.ReadFile(logPath)
	if !strings.Contains(string(calls), "systemctl stop caddy") || !strings.Contains(string(calls), "systemctl disable caddy") {
		t.Fatalf("--no-caddy 停 naive 应 stop+disable caddy:\n%s", string(calls))
	}
}

func TestH8_PortHandlerRollbackAndPanelSessionReset(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()
	installMockSystemBinaries(t)

	// 阻止测试期间拉起真实 systemd-run 重启。
	restartMu.Lock()
	oldPending := restartPending
	restartPending = true
	restartMu.Unlock()
	t.Cleanup(func() {
		restartMu.Lock()
		restartPending = oldPending
		restartMu.Unlock()
	})

	// 1. 修改 ss 端口时 genconf 失败 -> 500 且 panel.json 完整回滚。
	t.Setenv("MOCK_GENCONF_FAIL", "1")
	oldSSPort := configGet().SSPort
	raw, _ := json.Marshal(map[string]any{"target": "ss", "port": 34567})
	req, _ := http.NewRequest("POST", srv.URL+"/admin/api/port", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	diskCfg, _ := loadConfig()
	if resp.StatusCode != 500 || configGet().SSPort != oldSSPort || diskCfg.SSPort != oldSSPort {
		t.Fatalf("改端口失败未回滚: code=%d mem=%d disk=%d want=%d", resp.StatusCode, configGet().SSPort, diskCfg.SSPort, oldSSPort)
	}

	// 2. [Low] 修改 panel 端口成功 -> 同步清空 SQLite sessions 表。
	if !sessionValid(cookie) {
		t.Fatal("前置失败：当前会话应有效")
	}
	raw, _ = json.Marshal(map[string]any{"target": "panel", "port": 15609})
	req, _ = http.NewRequest("POST", srv.URL+"/admin/api/port", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("改面板端口失败: %d", resp.StatusCode)
	}
	if sessionValid(cookie) {
		t.Fatal("面板改端口后未清空 SQLite sessions 表")
	}
}

func TestH8_KeyHandlerRollbackBothPanelAndSecrets(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()
	installMockSystemBinaries(t)
	t.Setenv("MOCK_GENCONF_FAIL", "1")

	origMethod := configGet().SSMethod
	origSecrets, _ := os.ReadFile(secretsPath)

	// 切换为 aes-256（32 字节 key）但 genconf 失败 -> secrets.env 与 panel.json(SSMethod) 均须回滚。
	key32 := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	raw, _ := json.Marshal(map[string]any{
		"target": "ss",
		"method": "2022-blake3-aes-256-gcm",
		"key":    key32,
	})
	req, _ := http.NewRequest("POST", srv.URL+"/admin/api/key", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 500 {
		t.Fatalf("期望 500，实际 %d", resp.StatusCode)
	}
	afterSecrets, _ := os.ReadFile(secretsPath)
	diskCfg, _ := loadConfig()
	if string(afterSecrets) != string(origSecrets) {
		t.Fatalf("secrets.env 未回滚: got %q want %q", string(afterSecrets), string(origSecrets))
	}
	if configGet().SSMethod != origMethod || diskCfg.SSMethod != origMethod {
		t.Fatalf("SSMethod 未回滚: mem=%q disk=%q want=%q", configGet().SSMethod, diskCfg.SSMethod, origMethod)
	}
}

// ---------- [H12] TrustedProxy 防伪造 X-Forwarded-For ----------

func TestH12_TrustedProxyClientIP(t *testing.T) {
	landingFixture(t)
	c := configGet()
	c.TrustedProxy = "true"
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		remoteAddr string
		xff        string
		xri        string
		want       string
	}{
		{"untrusted public remote ignores spoofed XFF", "198.51.100.9:5555", "203.0.113.1", "203.0.113.2", "198.51.100.9"},
		{"loopback proxy picks rightmost public IP", "127.0.0.1:5555", "192.0.2.1, 203.0.113.5", "", "203.0.113.5"},
		{"private proxy skips right private hop", "10.0.0.2:5555", "192.0.2.1, 203.0.113.5, 10.0.0.1", "", "203.0.113.5"},
		{"all private XFF falls back to leftmost", "127.0.0.1:5555", "192.168.1.10, 10.0.0.1", "", "192.168.1.10"},
		{"trusted proxy uses X-Real-IP when no XFF", "127.0.0.1:5555", "", "203.0.113.8", "203.0.113.8"},
		{"invalid XFF falls back to X-Real-IP", "127.0.0.1:5555", "not-an-ip", "203.0.113.9", "203.0.113.9"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if tc.xri != "" {
				req.Header.Set("X-Real-IP", tc.xri)
			}
			if got := clientIP(req); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

// ---------- [M3] tcpEstabCount 同时统计 tcp 与 tcp6 ----------

func TestM3_TCPEstabCountIncludesTCP6(t *testing.T) {
	dir := t.TempDir()
	tcp4 := filepath.Join(dir, "tcp")
	tcp6 := filepath.Join(dir, "tcp6")
	tcp4Body := "  sl  local_address rem_address   st tx_queue rx_queue\n" +
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000\n" +
		"   1: 0100007F:1F90 0100007F:C350 01 00000000:00000000\n" +
		"   2: 0100007F:1F90 0100007F:C351 06 00000000:00000000\n"
	tcp6Body := "  sl  local_address rem_address   st tx_queue rx_queue\n" +
		"   0: 00000000000000000000000000000001:1F90 00000000000000000000000000000001:C352 01 00000000:00000000\n" +
		"   1: 00000000000000000000000000000001:1F90 00000000000000000000000000000001:C353 01 00000000:00000000\n"
	if err := os.WriteFile(tcp4, []byte(tcp4Body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tcp6, []byte(tcp6Body), 0600); err != nil {
		t.Fatal(err)
	}
	old := procNetTCPPaths
	procNetTCPPaths = []string{tcp4, tcp6}
	t.Cleanup(func() { procNetTCPPaths = old })

	if got := tcpEstabCount(); got != 3 {
		t.Fatalf("tcpEstabCount = %d, want 3 (1 tcp + 2 tcp6)", got)
	}
}

// ---------- [M4] --no-caddy + NaiveProxy 下 healthHandler("caddy") 检测 NaivePort ----------

func TestM4_HealthHandlerCaddyUsesNaivePortWhenNoCaddy(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()
	installMockSystemBinaries(t)

	c := configGet()
	c.CaddyEnable = "false"
	c.SvcNaiveEnabled = "true"
	c.NaivePort = 44555
	if err := configSet(c); err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest("POST", srv.URL+"/admin/api/health", strings.NewReader(`{"target":"caddy"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["port"] != strconv.Itoa(c.NaivePort) {
		t.Fatalf("--no-caddy + naive 时 caddy 健康检测端口应为 %d，实际 %v", c.NaivePort, got["port"])
	}
}

// ---------- [M6] SSMethod 默认值、buildURIs 密码编码与 secretValue 引号往返 ----------

func TestM6_SSMethodDefaultURIEscapingAndQuotedSecretRoundTrip(t *testing.T) {
	landingFixture(t)

	// 1. loadConfig 对缺失 ss_method 补默认 2022-blake3-aes-128-gcm。
	if err := os.WriteFile(confPath, []byte(`{"domain":"your-domain.com","panel_port":15608}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.SSMethod != "2022-blake3-aes-128-gcm" {
		t.Fatalf("默认 SSMethod=%q, want 2022-blake3-aes-128-gcm", c.SSMethod)
	}

	// 2. buildURIs 对 AnyTLS 与落地密码中的特殊字符正确编码。
	specialPass := "p@ss?w#rd% 1:2/3"
	if err := setSecret("LANDING_1_PASS", specialPass); err != nil {
		t.Fatal(err)
	}
	if err := setSecret("LANDING_1_UUID", "11111111-1111-1111-1111-111111111111"); err != nil {
		t.Fatal(err)
	}
	c.ServerIP = "203.0.113.42"
	c.AnyTLSPort = 21111
	c.Landings = []LandingService{{ID: "1", Name: "LD1", Enabled: true, Port: 21112}}
	uris := buildURIs(c, secretData{AnyTLSPass: specialPass})
	for _, key := range []string{"anytls", "landing-1"} {
		parsed, err := url.Parse(uris[key])
		if err != nil {
			t.Fatalf("%s URI 无法解析 (%q): %v", key, uris[key], err)
		}
		if parsed.User == nil || parsed.User.Username() != specialPass {
			t.Fatalf("%s URI 密码解码不匹配: got %v want %q (uri=%q)", key, parsed.User, specialPass, uris[key])
		}
		if parsed.Query().Get("sni") != "your-domain.com" {
			t.Fatalf("%s URI sni 被破坏: %q", key, uris[key])
		}
	}

	// 3. setSecret + readSecrets 对首尾带成对/未配对引号的密码都能无损往返。
	for _, pw := range []string{`"quoted"`, `'quoted'`, `"unpaired`, `unpaired"`, `a"b"c`, `a'b'c`} {
		if err := setSecret("ANYTLS_PASS", pw); err != nil {
			t.Fatalf("setSecret(%q): %v", pw, err)
		}
		if got := readSecrets().AnyTLSPass; got != pw {
			t.Fatalf("引号密码往返损坏: want %q, got %q", pw, got)
		}
	}
}

// ---------- [M7] upgradeState --timestamp=unix 解析 ----------

func TestM7_SystemdUnixTimestampParsing(t *testing.T) {
	if got := parseSystemdTimestamp("@1732880000"); got != 1732880000 {
		t.Fatalf("@unix 解析错误: %d", got)
	}
	if got := parseSystemdTimestamp("@1732880000.987654"); got != 1732880000 {
		t.Fatalf("@unix.frac 解析错误: %d", got)
	}
	if got := parseSystemdTimestamp("1732880000"); got != 1732880000 {
		t.Fatalf("纯数字秒解析错误: %d", got)
	}
	if got := parseSystemdTimestamp("Fri 2024-11-29 19:33:20 +0800"); got != 1732880000 {
		t.Fatalf("数值时区兜底解析错误: %d", got)
	}
	if got := parseSystemdTimestamp("n/a"); got != 0 {
		t.Fatalf("n/a 应返回 0，实际 %d", got)
	}

	// 验证 upgradeState 传递 --timestamp=unix 并正确识别 @<sec>。
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "show.args")
	oldLock, oldResult := upgradeLockPath, upgradeResultPath
	upgradeLockPath, upgradeResultPath = filepath.Join(dir, "lock"), filepath.Join(dir, "result.json")
	t.Cleanup(func() { upgradeLockPath, upgradeResultPath = oldLock, oldResult })
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SHOW_ARGS_FILE", argsFile)
	nowSec := time.Now().Unix()
	t.Setenv("SHOW_START_TS", "@"+strconv.FormatInt(nowSec, 10))
	body := `#!/bin/sh
case "$1" in
list-units) printf 'ansgo-upgrade-example.service loaded inactive dead\n';;
show)
  printf '%s\n' "$@" > "$SHOW_ARGS_FILE"
  printf 'ActiveState=inactive\nInvocationID=inv-1\nExecMainStartTimestamp=%s\n' "$SHOW_START_TS"
  ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	// 写入比启动时间早的陈旧结果 -> 必须被过滤返回空。
	oldRec, _ := json.Marshal(upgradeResult{Result: "success", TaskID: "inv-1", StartedAt: nowSec - 10, FinishedAt: nowSec - 5})
	_ = os.WriteFile(upgradeResultPath, oldRec, 0600)
	if _, _, result, err := upgradeState(); err != nil || result != "" {
		t.Fatalf("陈旧结果应被 @unix 时间戳过滤: result=%q err=%v", result, err)
	}
	argv, _ := os.ReadFile(argsFile)
	if !strings.Contains(string(argv), "--timestamp=unix\n") {
		t.Fatalf("systemctl show 未传 --timestamp=unix:\n%s", string(argv))
	}
}

// ---------- [M13] HTTP 方法校验、安全响应头与登录时序 ----------

func TestM13_MethodGuardsSecurityHeadersAndDummyBcrypt(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()

	// 1. 安全响应头应出现在所有路由响应中（含 200 HTML、API、404）。
	for _, path := range []string{"/admin/", "/admin/api/auth", "/nonexistent"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Header.Get("X-Frame-Options") != "DENY" ||
			resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			resp.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s 缺少安全响应头: %v", path, resp.Header)
		}
	}

	// 2. HTTP 方法校验（405）。
	methodCases := []struct{ method, path string }{
		{"GET", "/admin/api/logout"},
		{"DELETE", "/admin/api/cert/config"},
		{"PUT", "/admin/api/settings"},
		{"POST", "/admin/api/detect-public-ip"},
	}
	for _, tc := range methodCases {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, nil)
		req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 405 {
			t.Errorf("%s %s: want 405, got %d", tc.method, tc.path, resp.StatusCode)
		}
	}

	// 3. 预计算 dummyBcryptHash 合法且 cost == DefaultCost，用户名错误时拒绝登录。
	cost, err := bcrypt.Cost([]byte(dummyBcryptHash))
	if err != nil || cost != bcrypt.DefaultCost {
		t.Fatalf("dummyBcryptHash 无效或 cost 异常: cost=%d err=%v", cost, err)
	}
	resp, err := http.Post(srv.URL+"/admin/api/login", "application/json", strings.NewReader(`{"user":"wrong-user","pass":"testpass123"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("错误用户名应返回 401，实际 %d", resp.StatusCode)
	}
}

// ---------- [M19] Docker memInfo cgroup 限额与 currentTimeDiag ----------

func TestM19_DockerCgroupMemInfoAndTimeDiag(t *testing.T) {
	dir := t.TempDir()
	oldProc, oldV2Max, oldV2Cur, oldV1Lim, oldV1Use := procMemInfoPath, cgroupV2MaxPath, cgroupV2CurPath, cgroupV1LimPath, cgroupV1UsePath
	t.Cleanup(func() {
		procMemInfoPath, cgroupV2MaxPath, cgroupV2CurPath, cgroupV1LimPath, cgroupV1UsePath = oldProc, oldV2Max, oldV2Cur, oldV1Lim, oldV1Use
	})

	procMemInfoPath = filepath.Join(dir, "meminfo")
	cgroupV2MaxPath = filepath.Join(dir, "v2.max")
	cgroupV2CurPath = filepath.Join(dir, "v2.cur")
	cgroupV1LimPath = filepath.Join(dir, "v1.lim")
	cgroupV1UsePath = filepath.Join(dir, "v1.use")

	// 宿主 4 GiB，可用 3 GiB。
	_ = os.WriteFile(procMemInfoPath, []byte("MemTotal:        4194304 kB\nMemAvailable:    3145728 kB\n"), 0600)
	// cgroup v2 限额 512 MiB，已用 128 MiB。
	_ = os.WriteFile(cgroupV2MaxPath, []byte("536870912\n"), 0600)
	_ = os.WriteFile(cgroupV2CurPath, []byte("134217728\n"), 0600)

	t.Setenv("ANSGO_DOCKER", "1")
	m := memInfo()
	if m["total"] != 524288 || m["used"] != 131072 || m["avail"] != 393216 {
		t.Fatalf("Docker cgroup v2 memInfo 错误: %+v", m)
	}

	// cgroup v2 为 max -> 回退 cgroup v1（256 MiB 限额，64 MiB 已用）。
	_ = os.WriteFile(cgroupV2MaxPath, []byte("max\n"), 0600)
	_ = os.WriteFile(cgroupV1LimPath, []byte("268435456\n"), 0600)
	_ = os.WriteFile(cgroupV1UsePath, []byte("67108864\n"), 0600)
	m = memInfo()
	if m["total"] != 262144 || m["used"] != 65536 || m["avail"] != 196608 {
		t.Fatalf("Docker cgroup v1 memInfo 错误: %+v", m)
	}

	// cgroup v1 为无限制哨兵值 -> 回退 /proc/meminfo。
	_ = os.WriteFile(cgroupV1LimPath, []byte("9223372036854771712\n"), 0600)
	m = memInfo()
	if m["total"] != 4194304 || m["avail"] != 3145728 {
		t.Fatalf("无有效 cgroup 限额时应回退 /proc/meminfo: %+v", m)
	}

	// currentTimeDiag 在 Docker 模式下使用 isDockerMode()（ANSGO_DOCKER=1）。
	binDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(binDir, "timedatectl"), []byte("#!/bin/sh\nexit 1\n"), 0700)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	td := currentTimeDiag()
	if td.NTPSynchronized != "host" {
		t.Fatalf("Docker 模式 currentTimeDiag 应返回 host，实际 %+v", td)
	}
}

// ---------- [Low] 默认版本同步 ----------

func TestLow_DefaultVersionIsCurrent(t *testing.T) {
	if version != "1.7.4" {
		t.Fatalf("默认 version = %q, want 1.7.4", version)
	}
}
