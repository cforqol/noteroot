package httpapi

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/notebooks"
)

func loginViaXFF(srv *Server, peer, xff, pass string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(loginBody(testLoginUser, pass)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-Forwarded-For", xff)
	req.RemoteAddr = peer + ":5555"
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec.Code
}

// With no trusted-proxy setting X-Forwarded-For is attacker-chosen, so a
// fresh value per guess must not reset the per-IP budget.
func TestLoginThrottle_rotatingXForwardedForDoesNotEvade(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	var last int
	for i := 0; i < 8; i++ {
		last = loginViaXFF(srv, "198.51.100.7", "203.0.113."+string(rune('1'+i)), "wrong wrong wrong")
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("8th guess with rotating XFF = %d, want 429", last)
	}
	if got := loginViaXFF(srv, "198.51.100.7", "203.0.113.99", testLoginPass); got != http.StatusTooManyRequests {
		t.Fatalf("right password while throttled = %d, want 429", got)
	}
}

// A configured trusted proxy still lets distinct clients behind it keep
// separate budgets.
func TestLoginThrottle_trustedProxyKeysOnForwardedClient(t *testing.T) {
	tp, err := config.ParseProxyTrust("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := newLoginServer(t, func(c *config.Config) { c.TrustedProxies = tp })
	for i := 0; i < 6; i++ {
		loginViaXFF(srv, "10.0.0.2", "203.0.113.5", "wrong wrong wrong")
	}
	if got := loginViaXFF(srv, "10.0.0.2", "203.0.113.5", testLoginPass); got != http.StatusTooManyRequests {
		t.Errorf("blocked client = %d, want 429", got)
	}
	if got := loginViaXFF(srv, "10.0.0.2", "203.0.113.6", testLoginPass); got != http.StatusNoContent {
		t.Errorf("other client behind the proxy = %d, want 204", got)
	}
}

func hostReq(srv *Server, host, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func hostCheckServer(t *testing.T, listen string, allowed ...string) *Server {
	t.Helper()
	reg, problems := notebooks.Open(t.TempDir())
	if len(problems) != 0 {
		t.Fatalf("notebooks.Open: %v", problems)
	}
	cfg := config.Config{
		DataDir:      filepath.Join(t.TempDir(), "data"),
		ListenAddr:   listen,
		LogLevel:     "info",
		AuthMode:     config.AuthNone,
		HostCheck:    true,
		AllowedHosts: allowed,
	}
	return stopBackgroundOnCleanup(t, New(cfg, newTestLogger(), reg))
}

func TestHostGuard(t *testing.T) {
	cases := []struct {
		name   string
		listen string
		extra  []string
		host   string
		want   int
	}{
		{"rebound name refused", ":8080", nil, "evil.example.com:8080", http.StatusMisdirectedRequest},
		{"rebound name refused on loopback bind", "127.0.0.1:8080", nil, "evil.example.com", http.StatusMisdirectedRequest},
		{"localhost", ":8080", nil, "localhost:8080", http.StatusOK},
		{"subdomain of localhost", ":8080", nil, "app.localhost", http.StatusOK},
		{"loopback v4", "127.0.0.1:8080", nil, "127.0.0.1:8080", http.StatusOK},
		{"loopback v6", "[::1]:8080", nil, "[::1]:8080", http.StatusOK},
		{"ip literal on wildcard bind", "0.0.0.0:8080", nil, "192.168.1.20:8080", http.StatusOK},
		{"ip literal on empty-host bind", ":8080", nil, "10.1.2.3", http.StatusOK},
		{"lan ip refused on loopback bind", "127.0.0.1:8080", nil, "192.168.1.20", http.StatusMisdirectedRequest},
		{"listen host allowed", "192.168.1.20:8080", nil, "192.168.1.20:8080", http.StatusOK},
		{"configured name", ":8080", []string{"notes.lan"}, "Notes.LAN:8080", http.StatusOK},
		{"unconfigured name", ":8080", []string{"notes.lan"}, "other.lan", http.StatusMisdirectedRequest},
		{"empty host", ":8080", nil, "", http.StatusMisdirectedRequest},
		{"trailing dot is not a bypass", ":8080", nil, "evil.example.com.", http.StatusMisdirectedRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := hostCheckServer(t, c.listen, c.extra...)
			if got := hostReq(srv, c.host, "/n/work/tree").Code == http.StatusMisdirectedRequest; got != (c.want == http.StatusMisdirectedRequest) {
				t.Errorf("Host %q on %q: refused=%v, want %d", c.host, c.listen, got, c.want)
			}
		})
	}
}

func TestHostGuard_probesExemptAndOffByDefault(t *testing.T) {
	srv := hostCheckServer(t, ":8080")
	if rec := hostReq(srv, "evil.example.com", "/healthz"); rec.Code == http.StatusMisdirectedRequest {
		t.Error("/healthz must be reachable by any Host")
	}
	if rec := hostReq(srv, "evil.example.com", "/n/work/tree"); rec.Code != http.StatusMisdirectedRequest {
		t.Errorf("API under a rebound Host = %d, want 421", rec.Code)
	}
	off := newTestServer(t, config.AuthNone, nil)
	if rec := hostReq(off, "evil.example.com", "/healthz"); rec.Code == http.StatusMisdirectedRequest {
		t.Error("host check must be off unless configured")
	}
}

func TestHSTS(t *testing.T) {
	srv, _ := newLoginServer(t, func(c *config.Config) { c.PublicOrigin = "https://notes.example.com" })
	if got := hostReq(srv, "notes.example.com", "/healthz").Header().Get("Strict-Transport-Security"); !strings.HasPrefix(got, "max-age=") {
		t.Errorf("https origin: HSTS = %q, want max-age", got)
	}
	plain, _ := newLoginServer(t, nil)
	if got := hostReq(plain, "example.com", "/healthz").Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("plain http: HSTS = %q, want none", got)
	}
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	plain.http.Handler.ServeHTTP(rec, req)
	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Error("TLS terminated by the proxy: HSTS expected")
	}
}

func TestHostGuard_messageNamesHostAndSetting(t *testing.T) {
	srv := hostCheckServer(t, ":8080")
	rec := hostReq(srv, "evil.example.com:8080", "/n/work/tree")
	body := rec.Body.String()
	if rec.Code != http.StatusMisdirectedRequest || !strings.Contains(body, "evil.example.com:8080") ||
		!strings.Contains(body, "NOTEROOT_PUBLIC_ORIGIN") || strings.Contains(body, "ALLOWED_HOSTS") {
		t.Fatalf("421 must name the Host and the one setting: %d %s", rec.Code, body)
	}
	// the scheme is the proxy's business: the hint offers both, not http only
	if !strings.Contains(body, "https://evil.example.com:8080") || !strings.Contains(body, "http://evil.example.com:8080") ||
		!strings.Contains(body, "scheme") || !strings.Contains(body, "port") {
		t.Errorf("421 hint must be scheme neutral and mention the port: %s", body)
	}
	long := strings.Repeat("a", 500) + ".example"
	if b := hostReq(srv, long, "/n/work/tree").Body.String(); strings.Contains(b, long) {
		t.Error("the rejected Host must be clipped")
	}
}

func originGuardServer(t *testing.T, trusted string) *Server {
	t.Helper()
	reg, problems := notebooks.Open(t.TempDir())
	if len(problems) != 0 {
		t.Fatalf("notebooks.Open: %v", problems)
	}
	cfg := config.Config{
		DataDir:       filepath.Join(t.TempDir(), "data"),
		ListenAddr:    ":8080",
		LogLevel:      "info",
		AuthMode:      config.AuthNone,
		HostCheck:     true,
		PublicOrigins: []string{"https://notes.example.com", "http://nas.lan:8443"},
		PublicOrigin:  "https://notes.example.com",
	}
	if trusted != "" {
		tp, err := config.ParseProxyTrust(trusted)
		if err != nil {
			t.Fatal(err)
		}
		cfg.TrustedProxies = tp
	}
	return stopBackgroundOnCleanup(t, New(cfg, newTestLogger(), reg))
}

func TestHostGuard_publicOriginHostsAllowedOthersRefused(t *testing.T) {
	srv := originGuardServer(t, "")
	for host, refused := range map[string]bool{
		"notes.example.com":      false,
		"Notes.Example.com:443":  false, // port ignored, like ALLOWED_HOSTS
		"nas.lan:9999":           false,
		"localhost:8080":         false,
		"evil.example":           true, // rebinding-style Host
		"notes.example.com.evil": true,
	} {
		if got := hostReq(srv, host, "/n/work/tree").Code == http.StatusMisdirectedRequest; got != refused {
			t.Errorf("Host %q: refused=%v, want %v", host, got, refused)
		}
	}
	if rec := hostReq(srv, "evil.example", "/healthz"); rec.Code == http.StatusMisdirectedRequest {
		t.Error("/healthz must stay exempt")
	}
	body := hostReq(srv, "evil.example", "/n/work/tree").Body.String()
	if !strings.Contains(body, "evil.example") || !strings.Contains(body, "add its origin to NOTEROOT_PUBLIC_ORIGIN") {
		t.Errorf("421 hint: %s", body)
	}
}

// With NOTEROOT_TRUSTED_PROXIES unset every peer counts as trusted for
// forwarding headers, but a rebinding page can send X-Forwarded-Host itself,
// so the Host guard must ignore it.
func TestHostGuard_forwardedHostIgnoredWithoutExplicitTrustedProxies(t *testing.T) {
	srv := originGuardServer(t, "")
	req := httptest.NewRequest(http.MethodGet, "/n/work/tree", nil)
	req.Host = "evil.example"
	req.RemoteAddr = "203.0.113.9:4321"
	req.Header.Set("X-Forwarded-Host", "notes.example.com")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Errorf("status %d, want 421: X-Forwarded-Host must be ignored when trusted proxies are not set", rec.Code)
	}
}

func TestHostGuard_forwardedHostOnlyFromTrustedPeerAndOnlyWhenListed(t *testing.T) {
	srv := originGuardServer(t, "10.0.0.0/8")
	get := func(peer, host, fwd string) bool {
		req := httptest.NewRequest(http.MethodGet, "/n/work/tree", nil)
		req.Host = host
		req.RemoteAddr = peer + ":4321"
		if fwd != "" {
			req.Header.Set("X-Forwarded-Host", fwd)
		}
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		return rec.Code == http.StatusMisdirectedRequest
	}
	if get("10.1.1.1", "backend.internal", "notes.example.com, other") {
		t.Error("trusted peer with a listed forwarded host must pass")
	}
	if !get("10.1.1.1", "backend.internal", "evil.example") {
		t.Error("an unlisted forwarded host must be refused")
	}
	if !get("10.1.1.1", "backend.internal", "evil.example, notes.example.com") {
		t.Error("only the first forwarded value counts")
	}
	if !get("203.0.113.9", "backend.internal", "notes.example.com") {
		t.Error("an untrusted peer must not use X-Forwarded-Host")
	}
}
