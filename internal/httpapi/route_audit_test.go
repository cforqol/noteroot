package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"noteroot/internal/config"
)

// openRoutes are the only routes that answer without forward-auth or a
// bearer token (#134). Adding to this list is a security decision: it
// must also be reflected in the route table in README.md and
// docs/threat-model.md.
//
//	GET /healthz, GET /readyz  open probes
//	/                          static shell (web/ assets, no note data)
//	POST /hooks/{slug}/{name}  HMAC-signed inbound webhook
//	GET /api/v1/auth/session   tells the UI whether to show the login form
//	POST /api/v1/auth/login    the sign-in itself (ADR 0005); throttled
var openRoutes = map[string]bool{
	"GET /healthz":             true,
	"GET /readyz":              true,
	"/":                        true,
	"GET /api/v1/auth/session": true,
	"POST /api/v1/auth/login":  true,
}

const hookRoute = "POST /hooks/{slug}/{name}"

var routeRE = regexp.MustCompile(`mux\.Handle(?:Func)?\("([^"]+)"`)
var pathVarRE = regexp.MustCompile(`\{[a-z]+\}`)

// Every route registered in server.go, hit with no credentials in
// forward-auth mode, must be refused unless it is on the openRoutes
// list. A new route that forgets its auth wrapper fails here.
func TestRoutes_everyRouteRequiresCredentialsExceptTheOpenList(t *testing.T) {
	auditRoutes(t, newTestServer(t, config.AuthForward, openTestRegistry(t, "work")))
}

// The same audit in login mode: only a session cookie opens a route.
func TestRoutes_loginModeRequiresASessionExceptTheOpenList(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	auditRoutes(t, srv)
}

// The AI proxy routes exist only with NOTEROOT_AI_URL set (#239); with it set
// they obey the same audit, in both auth modes.
func TestRoutes_aiProxyRoutesRequireCredentialsWhenEnabled(t *testing.T) {
	auditRoutes(t, newAIServerReg(t, config.AuthForward, openTestRegistry(t, "work"), "http://127.0.0.1:1"))
	srv, _ := newLoginServer(t, func(c *config.Config) { c.AIURL, c.AISecret = "http://127.0.0.1:1", aiTestSecret })
	auditRoutes(t, srv)
}

func auditRoutes(t *testing.T, srv *Server) {
	t.Helper()
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	matches := routeRE.FindAllStringSubmatch(string(src), -1)
	if len(matches) < 80 {
		t.Fatalf("parsed only %d routes from server.go; the pattern is stale", len(matches))
	}
	seen := map[string]bool{}
	seenAI := false
	defer func() {
		if !seenAI {
			t.Error("server.go registers no /ai/ proxy route")
		}
	}()
	for _, m := range matches {
		pattern := m[1]
		seen[pattern] = true
		method, path := http.MethodGet, pattern
		if i := strings.IndexByte(pattern, ' '); i >= 0 {
			method, path = pattern[:i], pattern[i+1:]
		}
		path = pathVarRE.ReplaceAllString(path, "work")
		if strings.Contains(path, "/ai/") {
			seenAI = true
			if srv.cfg.AIURL == "" {
				continue // not registered without NOTEROOT_AI_URL
			}
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader("{}"))
		srv.http.Handler.ServeHTTP(rec, req)

		switch {
		case openRoutes[pattern]:
			// The sign-in route may refuse bad credentials; what an open
			// route must never say is "unauthenticated".
			if rec.Code == http.StatusUnauthorized && !strings.Contains(rec.Body.String(), "invalid credentials") {
				t.Errorf("%s is listed open but answered 401", pattern)
			}
		case pattern == hookRoute:
			// Open to the network, closed to anyone without the hook's
			// HMAC secret: an unsigned call is never a success.
			if rec.Code < 400 {
				t.Errorf("%s accepted an unsigned request: %d", pattern, rec.Code)
			}
		default:
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s without credentials = %d, want 401", pattern, rec.Code)
			}
		}
	}
	for p := range openRoutes {
		if !seen[p] {
			t.Errorf("openRoutes lists %q, which server.go no longer registers", p)
		}
	}
	if !seen[hookRoute] {
		t.Errorf("%s is not registered", hookRoute)
	}
}

// The hook route stays closed to a missing or wrong signature even when
// the notebook exists and no forward-auth is involved.
func TestWebhook_rejectsMissingAndBadSignature(t *testing.T) {
	srv := newTestServer(t, config.AuthForward, openTestRegistry(t, "work"))
	for _, sig := range []string{"", "sha256=deadbeef"} {
		req := httptest.NewRequest(http.MethodPost, "/hooks/work/nohook", strings.NewReader("{}"))
		if sig != "" {
			req.Header.Set("X-Noteroot-Signature", sig)
		}
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		if rec.Code < 400 {
			t.Errorf("signature %q accepted: %d", sig, rec.Code)
		}
	}
}
