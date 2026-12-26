package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/login"
	"noteroot/internal/notebooks"
)

const (
	testLoginUser = "admin"
	testLoginPass = "correct horse battery"
)

var (
	loginHashOnce sync.Once
	loginHashVal  string
)

func testLoginHash(t testing.TB) string {
	t.Helper()
	loginHashOnce.Do(func() {
		h, err := login.HashPassword(testLoginPass)
		if err != nil {
			t.Fatal(err)
		}
		loginHashVal = h
	})
	return loginHashVal
}

func newLoginServer(t testing.TB, mutate func(*config.Config)) (*Server, *bytes.Buffer) {
	t.Helper()
	reg, problems := notebooks.Open(t.TempDir())
	if len(problems) != 0 {
		t.Fatalf("notebooks.Open: %v", problems)
	}
	cfg := config.Config{
		DataDir:           filepath.Join(t.TempDir(), "data"),
		ListenAddr:        ":0",
		LogLevel:          "info",
		AuthMode:          config.AuthLogin,
		LoginUser:         testLoginUser,
		LoginPasswordHash: testLoginHash(t),
		SessionIdle:       config.DefaultSessionIdle,
		SessionMax:        config.DefaultSessionMax,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	var buf bytes.Buffer
	return stopBackgroundOnCleanup(t, New(cfg, slog.New(slog.NewJSONHandler(lockedWriter{&buf}, nil)), reg)), &buf
}

func do(srv *Server, method, path, body string, hdr map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", "http://example.com")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func loginBody(user, pass string) string {
	b, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	return string(b)
}

func sessionCookie(t testing.TB, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == "nr_session" {
			return c
		}
	}
	t.Fatalf("no nr_session cookie in %v", rec.Result().Header["Set-Cookie"])
	return nil
}

func signIn(t testing.TB, srv *Server) *http.Cookie {
	t.Helper()
	rec := do(srv, http.MethodPost, "/api/v1/auth/login", loginBody(testLoginUser, testLoginPass), nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	return sessionCookie(t, rec)
}

func TestLogin_protectedRoutesNeedASession(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	if rec := do(srv, http.MethodGet, "/api/v1/notebooks", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
	// A forward-auth header means nothing in login mode, even from a
	// peer that would be trusted in forward mode.
	if rec := do(srv, http.MethodGet, "/api/v1/notebooks", "", map[string]string{"X-Auth-User": "admin"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("X-Auth-User accepted in login mode: %d", rec.Code)
	}
	bogus := &http.Cookie{Name: "nr_session", Value: "not-a-session"}
	if rec := do(srv, http.MethodGet, "/api/v1/notebooks", "", nil, bogus); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bogus cookie: %d", rec.Code)
	}
	ck := signIn(t, srv)
	if rec := do(srv, http.MethodGet, "/api/v1/notebooks", "", nil, ck); rec.Code != http.StatusOK {
		t.Fatalf("with session: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLogin_openRoutesStayOpen(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	for _, p := range []string{"/healthz", "/readyz", "/"} {
		if rec := do(srv, http.MethodGet, p, "", nil); rec.Code != http.StatusOK {
			t.Errorf("%s = %d", p, rec.Code)
		}
	}
}

func TestLogin_badCredentialsAreIndistinguishable(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	wrongPass := do(srv, http.MethodPost, "/api/v1/auth/login", loginBody(testLoginUser, "wrong wrong wrong"), nil)
	wrongUser := do(srv, http.MethodPost, "/api/v1/auth/login", loginBody("nobody", testLoginPass), nil)
	for _, rec := range []*httptest.ResponseRecorder{wrongPass, wrongUser} {
		if rec.Code != http.StatusUnauthorized || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("status %d, cookies %v", rec.Code, rec.Result().Cookies())
		}
	}
	if wrongPass.Body.String() != wrongUser.Body.String() {
		t.Fatalf("responses differ: %q vs %q", wrongPass.Body.String(), wrongUser.Body.String())
	}
}

func TestLogin_cookieFlags(t *testing.T) {
	cases := map[string]struct {
		mutate func(*config.Config)
		hdr    map[string]string
		secure bool
	}{
		"plain http": {nil, nil, false},
		"https public origin": {func(c *config.Config) {
			c.PublicOrigin, c.PublicOrigins = "https://notes.example.com", []string{"https://notes.example.com"}
		}, nil, true},
		"trusted proxy proto": {nil, map[string]string{"X-Forwarded-Proto": "https"}, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _ := newLoginServer(t, c.mutate)
			hdr := map[string]string{}
			for k, v := range c.hdr {
				hdr[k] = v
			}
			if c.mutate != nil {
				hdr["Origin"] = "https://notes.example.com"
			}
			ck := sessionCookie(t, do(srv, http.MethodPost, "/api/v1/auth/login", loginBody(testLoginUser, testLoginPass), hdr))
			if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.Secure != c.secure {
				t.Errorf("cookie = %+v, want HttpOnly Strict Path=/ Secure=%v", ck, c.secure)
			}
			if ck.Expires.IsZero() || time.Until(ck.Expires) > srv.cfg.SessionMax {
				t.Errorf("expiry = %v", ck.Expires)
			}
		})
	}
}

func TestLogin_forwardedProtoIgnoredFromUntrustedPeer(t *testing.T) {
	srv, _ := newLoginServer(t, func(c *config.Config) {
		tp, err := config.ParseProxyTrust("10.0.0.0/8")
		if err != nil {
			t.Fatal(err)
		}
		c.TrustedProxies = tp
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(loginBody(testLoginUser, testLoginPass)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.RemoteAddr = "203.0.113.9:4444"
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if ck := sessionCookie(t, rec); ck.Secure {
		t.Error("Secure set from a forwarding header of an untrusted peer")
	}
}

func TestLogin_sessionEndpoint(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	var out map[string]any
	rec := do(srv, http.MethodGet, "/api/v1/auth/session", "", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusOK || out["mode"] != "login" || out["authenticated"] != false || out["user"] != nil {
		t.Fatalf("anonymous: %d %v", rec.Code, out)
	}
	rec = do(srv, http.MethodGet, "/api/v1/auth/session", "", nil, signIn(t, srv))
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["authenticated"] != true || out["user"] != testLoginUser {
		t.Fatalf("signed in: %v", out)
	}
}

func TestLogin_sessionEndpointOutsideLoginMode(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	var out map[string]any
	rec := do(srv, http.MethodGet, "/api/v1/auth/session", "", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["mode"] != "none" || out["authenticated"] != true {
		t.Fatalf("none mode: %v", out)
	}
	if rec := do(srv, http.MethodPost, "/api/v1/auth/login", loginBody("a", "b"), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("login outside login mode = %d", rec.Code)
	}
	if rec := do(srv, http.MethodPost, "/api/v1/auth/logout", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("logout outside login mode = %d", rec.Code)
	}
	fwd := newTestServer(t, config.AuthForward, nil)
	rec = do(fwd, http.MethodGet, "/api/v1/auth/session", "", map[string]string{"X-Auth-User": "me"})
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["mode"] != "forward" || out["authenticated"] != true {
		t.Fatalf("forward mode with header: %v", out)
	}
	rec = do(fwd, http.MethodGet, "/api/v1/auth/session", "", nil)
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["authenticated"] != false {
		t.Fatalf("forward mode without header: %v", out)
	}
}

func TestLogin_logoutEndsTheSession(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	ck := signIn(t, srv)
	rec := do(srv, http.MethodPost, "/api/v1/auth/logout", "", nil, ck)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", rec.Code)
	}
	cleared := sessionCookie(t, rec)
	if cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Errorf("cookie not cleared: %+v", cleared)
	}
	if rec := do(srv, http.MethodGet, "/api/v1/notebooks", "", nil, ck); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie still works: %d", rec.Code)
	}
	// Logging out without a session is an error, not a crash.
	if rec := do(srv, http.MethodPost, "/api/v1/auth/logout", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous logout = %d", rec.Code)
	}
}

func TestLogin_otherSessionsSurviveLogout(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	a, b := signIn(t, srv), signIn(t, srv)
	do(srv, http.MethodPost, "/api/v1/auth/logout", "", nil, a)
	if rec := do(srv, http.MethodGet, "/api/v1/notebooks", "", nil, b); rec.Code != http.StatusOK {
		t.Fatalf("second session killed: %d", rec.Code)
	}
}

func TestLogin_sessionExpires(t *testing.T) {
	srv, _ := newLoginServer(t, func(c *config.Config) { c.SessionIdle = 30 * time.Millisecond })
	ck := signIn(t, srv)
	time.Sleep(80 * time.Millisecond)
	if rec := do(srv, http.MethodGet, "/api/v1/notebooks", "", nil, ck); rec.Code != http.StatusUnauthorized {
		t.Fatalf("idle session still valid: %d", rec.Code)
	}
}

func TestLogin_rejectsBadRequests(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"not json":    {"username=admin&password=x", http.StatusBadRequest},
		"missing":     {`{"username":"admin"}`, http.StatusUnauthorized},
		"huge":        {`{"username":"admin","password":"` + strings.Repeat("x", 10_000) + `"}`, http.StatusBadRequest},
		"extra field": {`{"username":"admin","password":"x","is_admin":true}`, http.StatusBadRequest},
	} {
		if rec := do(srv, http.MethodPost, "/api/v1/auth/login", c.body, nil); rec.Code != c.want {
			t.Errorf("%s: %d, want %d", name, rec.Code, c.want)
		}
	}
	form := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader("username=admin&password=x"))
	form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, form)
	if rec.Code != http.StatusForbidden {
		t.Errorf("form post = %d, want 403", rec.Code)
	}
}

func TestLogin_apiTokensAreUnaffected(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	ck := signIn(t, srv)
	// The bearer routes authenticate with a token, not the UI session.
	rec := do(srv, http.MethodGet, "/api/v1/n/nb/note?path=a.md", "", nil, ck)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid token") {
		t.Fatalf("session cookie authenticated a token route: %d %s", rec.Code, rec.Body.String())
	}
}

func TestLogin_logsOutcomesWithoutSecrets(t *testing.T) {
	srv, buf := newLoginServer(t, nil)
	do(srv, http.MethodPost, "/api/v1/auth/login", loginBody("typed-by-mistake", "my secret passphrase"), nil)
	ck := signIn(t, srv)
	do(srv, http.MethodPost, "/api/v1/auth/logout", "", nil, ck)
	out := string(lockedBytes(buf))
	for _, want := range []string{"auth login failed", "auth login ok", "auth logout", `"request_id"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q", want)
		}
	}
	for _, secret := range []string{"typed-by-mistake", "my secret passphrase", testLoginPass, ck.Value, testLoginHash(t)} {
		if strings.Contains(out, secret) {
			t.Errorf("log contains a secret: %q", secret)
		}
	}
}
