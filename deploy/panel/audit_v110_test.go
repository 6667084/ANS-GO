package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionCookieScopedAndCSRFCrossSiteBlocked(t *testing.T) {
	srv, _ := setupPanel(t)
	defer srv.Close()
	defer db.Close()

	body, _ := json.Marshal(map[string]string{"user": "admin", "pass": "testpass123"})
	resp, err := http.Post(srv.URL+"/admin/api/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close()

	var scopedCookie *http.Cookie
	var rootClear *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name != "bv_sess" {
			continue
		}
		if ck.Path == "/" && ck.MaxAge < 0 {
			rootClear = ck
		} else if ck.Path == "/admin/" && ck.Value != "" {
			scopedCookie = ck
		}
	}
	if rootClear == nil {
		t.Fatalf("expected clearing cookie for legacy Path=/, got %+v", resp.Cookies())
	}
	if scopedCookie == nil {
		t.Fatalf("expected scoped bv_sess cookie with Path=/admin/, got %+v", resp.Cookies())
	}

	// Cross-site Sec-Fetch-Site must be rejected on state-changing POST
	req, _ := http.NewRequest("POST", srv.URL+"/admin/api/settings", strings.NewReader(`{"panel_title":"Evil"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.AddCookie(scopedCookie)
	r1, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("cross-site POST: %v", err)
	}
	r1.Body.Close()
	if r1.StatusCode != 403 {
		t.Fatalf("expected 403 for cross-site Sec-Fetch-Site, got %d", r1.StatusCode)
	}

	// Cross-origin Origin header must be rejected on POST
	req2, _ := http.NewRequest("POST", srv.URL+"/admin/api/settings", strings.NewReader(`{"panel_title":"Evil"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", "https://evil.example.com")
	req2.AddCookie(scopedCookie)
	r2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("cross-origin POST: %v", err)
	}
	r2.Body.Close()
	if r2.StatusCode != 403 {
		t.Fatalf("expected 403 for mismatched Origin, got %d", r2.StatusCode)
	}

	// Same-origin POST succeeds
	req3, _ := http.NewRequest("POST", srv.URL+"/admin/api/settings", strings.NewReader(`{"panel_title":"SafeTitle"}`))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Origin", srv.URL)
	req3.Header.Set("Sec-Fetch-Site", "same-origin")
	req3.AddCookie(scopedCookie)
	r3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("same-origin POST: %v", err)
	}
	r3.Body.Close()
	if r3.StatusCode != 200 {
		t.Fatalf("expected 200 for same-origin POST, got %d", r3.StatusCode)
	}
}

func TestSettingsCredentialChangeRevokesOldSessionsAndValidatesURLPath(t *testing.T) {
	srv, cookie := setupPanel(t)
	defer srv.Close()
	defer db.Close()

	// Bad URL paths rejected
	for _, bad := range []string{"/bad?x=1", "/bad#frag", "/bad space/", "/a//b/", "/../etc/"} {
		st, _ := postSettings(t, srv, cookie, map[string]any{"url_path": bad})
		if st != 400 {
			t.Fatalf("expected 400 for url_path %q, got %d", bad, st)
		}
	}

	// Changing password revokes ALL sessions and signals relogin: true
	st, body := postSettings(t, srv, cookie, map[string]any{"admin_pass": "newstrongpass99"})
	if st != 200 {
		t.Fatalf("expected 200 changing password, got %d: %+v", st, body)
	}
	if body["relogin"] != true {
		t.Fatalf("expected relogin=true on password change, got %+v", body)
	}

	// Old session cookie is immediately invalid
	req, _ := http.NewRequest("GET", srv.URL+"/admin/api/settings", nil)
	req.AddCookie(&http.Cookie{Name: "bv_sess", Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET with revoked cookie: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 for revoked session after password change, got %d", resp.StatusCode)
	}
}

func TestValidBcryptHashStrict(t *testing.T) {
	realHash, err := bcryptHash("valid-secret-123")
	if err != nil {
		t.Fatal(err)
	}
	if !validBcryptHash(realHash) {
		t.Fatalf("expected real bcrypt hash to be valid")
	}
	badCases := []string{
		"",
		"$2a$10$short",
		"$2a$10$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",   // 59 chars (too short)
		"$2a$10$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", // 61 chars (too long)
		"$2a$10$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa+",  // invalid char '+'
		"$2a$10$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=",  // invalid char '='
		"$2x$10$aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",  // unsupported version
		"$2a$31$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234",  // cost > 14
		"$2a$03$abcdefghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234",  // cost < MinCost
		"$2a$10$abc defghijklmnopqrstuvABCDEFGHIJKLMNOPQRSTUVWXYZ01234",
	}
	for _, h := range badCases {
		if validBcryptHash(h) {
			t.Fatalf("expected invalid bcrypt hash %q to be rejected", h)
		}
	}
}

func TestReloadProxyServicesIncludesExtraMultiPort(t *testing.T) {
	dir, logPath := installMockSystemBinaries(t)
	tmp := t.TempDir()
	oldConf := confPath
	confPath = filepath.Join(tmp, "panel.json")
	t.Cleanup(func() { confPath = oldConf })

	// Default 4 slots are ALL disabled, only extra sing-box + extra caddy services enabled
	c := Config{
		Domain:           "your-domain.com",
		PanelPort:        23456,
		CaddyEnable:      "false",
		SvcSSEnabled:     "false",
		SvcAnyTLSEnabled: "false",
		SvcSocksEnabled:  "false",
		SvcNaiveEnabled:  "false",
		ServicesSchema:   1,
		Services: []ProxyService{
			{ID: "anytls", Type: "anytls", Name: "AnyTLS", Enabled: false, Port: 23458},
			{ID: "naive", Type: "naive", Name: "NaiveProxy", Enabled: false, Port: 23460},
			{ID: "ss", Type: "ss", Name: "Shadowsocks", Enabled: false, Port: 23457},
			{ID: "socks", Type: "socks", Name: "SOCKS5", Enabled: false, Port: 23459},
			{ID: "1", Type: "anytls", Name: "Extra-AT", Enabled: true, Port: 24501},
			{ID: "2", Type: "naive", Name: "Extra-NV", Enabled: true, Port: 24502},
		},
	}
	_ = dir
	raw, _ := json.Marshal(c)
	if err := os.WriteFile(confPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfgMu.Lock()
	cfg = c
	cfgMu.Unlock()

	if err := reloadProxyServices(); err != nil {
		t.Fatalf("reloadProxyServices: %v", err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	logs := string(data)
	if !strings.Contains(logs, "systemctl restart sing-box") {
		t.Fatalf("expected sing-box restart for extra AnyTLS service, got:\n%s", logs)
	}
	if !strings.Contains(logs, "systemctl restart caddy") {
		t.Fatalf("expected caddy restart for extra Naive service, got:\n%s", logs)
	}
}

func TestServiceMetadataUpdateSkipsRestart(t *testing.T) {
	setupTransferFixture(t)
	seedRichServerState(t)

	// Rename extra service "1" without touching runtime fields -> restarted must be false
	req := httptest.NewRequest("POST", "/api/services/update", strings.NewReader(`{"id":"1","name":"AnyTLS 重命名"}`))
	w := httptest.NewRecorder()
	serviceUpdateHandler(w, req)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["restarted"] != false {
		t.Fatalf("expected restarted=false for name-only update, got %+v", resp)
	}
}

func TestTransferMergePreservesDefaultSlotsAndDesensitizedNotifyGuard(t *testing.T) {
	setupTransferFixture(t)
	seedRichServerState(t)

	// Export desensitized bundle
	expReq := httptest.NewRequest("POST", "/api/config/export", strings.NewReader(`{"select_all":true,"include_secrets":false}`))
	expW := httptest.NewRecorder()
	configExportHandler(expW, expReq)
	if expW.Code != 200 {
		t.Fatalf("export failed: %d %s", expW.Code, expW.Body.String())
	}
	var expResp struct {
		Bundle configBundle `json:"bundle"`
	}
	if err := json.Unmarshal(expW.Body.Bytes(), &expResp); err != nil {
		t.Fatal(err)
	}

	// Mutate bundle: change default anytls port, and change notify TG/SMTP endpoints without providing secrets
	for i := range expResp.Bundle.Services {
		if expResp.Bundle.Services[i].ID == "anytls" {
			expResp.Bundle.Services[i].Port = 26666
			expResp.Bundle.Services[i].Pass = "new-imported-pass"
		}
	}
	expResp.Bundle.Notify.TGAPIBase = "https://attacker.example.com"
	expResp.Bundle.Notify.SMTPHost = "evil-smtp.example.com"
	expResp.Bundle.Notify.EmailEnabled = true

	// Merge import with auto_resolve_ports: default slot "anytls" must remain on 23458 while imported becomes new extra ID
	impBody, _ := json.Marshal(map[string]any{
		"bundle":             expResp.Bundle,
		"mode":               "merge",
		"dry_run":            false,
		"auto_resolve_ports": true,
		"sections":           []string{"services", "notify"},
		"service_ids":        []string{"anytls"},
	})
	impReq := httptest.NewRequest("POST", "/api/config/import", bytes.NewReader(impBody))
	impW := httptest.NewRecorder()
	configImportHandler(impW, impReq)
	if impW.Code != 200 {
		t.Fatalf("merge import failed: %d %s", impW.Code, impW.Body.String())
	}
	var impResp map[string]any
	if err := json.Unmarshal(impW.Body.Bytes(), &impResp); err != nil {
		t.Fatal(err)
	}
	if _, ok := impResp["impact"]; !ok {
		t.Fatalf("expected structured impact in import response")
	}

	cur := configGet()
	var defAT, extraAT *ProxyService
	for i := range cur.Services {
		s := &cur.Services[i]
		if s.ID == "anytls" {
			defAT = s
		} else if s.Type == "anytls" && s.Port == 26666 {
			extraAT = s
		}
	}
	if defAT == nil || defAT.Port != 23458 {
		t.Fatalf("expected target default anytls slot to stay at 23458, got %+v", defAT)
	}
	if extraAT == nil {
		t.Fatalf("expected imported default slot to be added as extra service on 26666, got %+v", cur.Services)
	}

	// Desensitized notify with changed endpoints MUST NOT inherit old local secrets
	if cur.Notify.TGBotToken != "" || cur.Notify.TGEnabled {
		t.Fatalf("expected TG token cleared and disabled when tg_api_base changed without token, got %+v", cur.Notify)
	}
	if cur.Notify.SMTPPass != "" || cur.Notify.EmailEnabled {
		t.Fatalf("expected SMTP pass cleared and disabled when smtp_host changed without pass, got %+v", cur.Notify)
	}
}

func TestSocks5DialNoUnauthDowngrade(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	greetingCh := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 8)
		n, _ := io.ReadAtLeast(conn, buf, 3)
		greetingCh <- append([]byte(nil), buf[:n]...)
		_, _ = conn.Write([]byte{0x05, 0xff}) // reject so dial returns immediately
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = dialSocks5Target(ctx, ln.Addr().String(), "alice", "secret", "example.com:443")

	got := <-greetingCh
	// Must be [0x05, 0x01, 0x02] (ONLY username/password auth, NEVER 0x00 no-auth)
	if len(got) != 3 || got[0] != 0x05 || got[1] != 0x01 || got[2] != 0x02 {
		t.Fatalf("expected strict SOCKS5 auth greeting [5 1 2], got %v", got)
	}
}

func TestSMTPAutoRefusesPlaintextFallback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		_, _ = rw.WriteString("220 fake-smtp ESMTP\r\n")
		_ = rw.Flush()
		line, _ := rw.ReadString('\n')
		if strings.HasPrefix(strings.ToUpper(line), "EHLO") {
			// Intentionally omit STARTTLS
			_, _ = rw.WriteString("250-fake-smtp\r\n250 AUTH PLAIN LOGIN\r\n")
			_ = rw.Flush()
		}
		_, _ = rw.ReadString('\n')
		_, _ = rw.WriteString("221 Bye\r\n")
		_ = rw.Flush()
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	for _, ch := range portStr {
		port = port*10 + int(ch-'0')
	}
	m := newNotifyManager()
	n := NotifyConfig{
		EmailEnabled: true,
		SMTPHost:     host,
		SMTPPort:     port,
		SMTPTLS:      "auto",
		SMTPUser:     "ops@example.com",
		SMTPPass:     "secret",
		EmailTo:      "dest@example.com",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = m.SendEmail(ctx, n, "test", "body")
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("expected auto SMTP mode to refuse plaintext fallback without STARTTLS, got: %v", err)
	}
}

func TestFailoverControlPlaneErrorClassification(t *testing.T) {
	if !isControlPlaneOrCancelErr(context.Canceled) {
		t.Fatal("expected context.Canceled to be classified as control-plane/cancel error")
	}
	if !isControlPlaneOrCancelErr(&controlPlaneError{err: errors.New("401 unauthorized")}) {
		t.Fatal("expected controlPlaneError to be classified as control-plane error")
	}
	if isControlPlaneOrCancelErr(errors.New("remote upstream timeout")) {
		t.Fatal("ordinary upstream error should not be classified as control-plane error")
	}
}

func TestLandingMigrationRespects64Cap(t *testing.T) {
	c := Config{LandingsSchema: 2, LandingNextID: 65}
	for i := 1; i <= 63; i++ {
		c.Landings = append(c.Landings, LandingService{
			ID: string(rune('a' + (i % 26))) + strings.Repeat("1", i/26),
			Name: "L", Enabled: true, Port: 20000 + i,
		})
	}
	c.Landings[0].RemoteEnabled = true
	c.Landings[0].FailoverRemotes = []FailoverRemote{
		{Name: "B1", Type: "socks", Host: "203.0.113.1", Port: 1080, User: "u", Password: "p"},
		{Name: "B2", Type: "socks", Host: "203.0.113.2", Port: 1080, User: "u", Password: "p"},
		{Name: "B3", Type: "socks", Host: "203.0.113.3", Port: 1080, User: "u", Password: "p"},
	}
	migrateLandingsWithSplit(&c)
	if len(c.Landings) > maxLandings {
		t.Fatalf("expected migration to cap landings at %d, got %d", maxLandings, len(c.Landings))
	}
}
