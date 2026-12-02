package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/config"
)

func TestRequestID_setsHeader(t *testing.T) {
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Header().Get("X-Request-Id") == "" {
		t.Error("X-Request-Id header not set")
	}
}

func TestRequestID_unique(t *testing.T) {
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	ids := make(map[string]bool)
	for i := 0; i < 20; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		id := rec.Header().Get("X-Request-Id")
		if id == "" {
			t.Fatal("empty request ID")
		}
		if ids[id] {
			t.Fatalf("duplicate request ID: %s", id)
		}
		ids[id] = true
	}
}

func TestRequestID_storesInContext(t *testing.T) {
	var ctxID string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := r.Context().Value(keyRequestID).(string); ok {
			ctxID = v
		}
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if ctxID == "" {
		t.Error("request ID not stored in context")
	}
	if ctxID != rec.Header().Get("X-Request-Id") {
		t.Errorf("context ID %q != header %q", ctxID, rec.Header().Get("X-Request-Id"))
	}
}

func TestRecover_fromPanic(t *testing.T) {
	h := Recover(newTestLogger())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("test panic")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}

func TestRecover_noOp(t *testing.T) {
	h := Recover(newTestLogger())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestLog_capturesExplicitStatus(t *testing.T) {
	h := Log(newTestLogger())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusCreated {
		t.Errorf("status = %d, want 201", rec.Code)
	}
}

func TestLog_defaultStatus(t *testing.T) {
	h := Log(newTestLogger())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// no explicit WriteHeader — implicit 200
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestAuth_modeNone_noHeader(t *testing.T) {
	called := false
	h := Auth(config.AuthNone)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if !called {
		t.Error("handler not called in AuthNone mode")
	}
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestAuth_modeForward_missingHeader(t *testing.T) {
	h := Auth(config.AuthForward)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
}

func TestAuth_modeForward_withHeader(t *testing.T) {
	var user string
	h := Auth(config.AuthForward)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _ = r.Context().Value(keyUser).(string)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Auth-User", "alice")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	if user != "alice" {
		t.Errorf("user in context = %q, want alice", user)
	}
}

func TestChain_order(t *testing.T) {
	var order []int
	mw := func(n int) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, n)
				next.ServeHTTP(w, r)
			})
		}
	}
	h := Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}),
		mw(1), mw(2), mw(3),
	)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	want := []int{1, 2, 3}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i, v := range order {
		if v != want[i] {
			t.Errorf("order[%d] = %d, want %d", i, v, want[i])
		}
	}
}

func TestSharedArrayBuffer_setsHeaders(t *testing.T) {
	h := SharedArrayBuffer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" {
		t.Errorf("COOP = %q, want same-origin", rec.Header().Get("Cross-Origin-Opener-Policy"))
	}
	if rec.Header().Get("Cross-Origin-Embedder-Policy") != "credentialless" {
		t.Errorf("COEP = %q, want credentialless", rec.Header().Get("Cross-Origin-Embedder-Policy"))
	}
}

func TestSharedArrayBuffer_callsNext(t *testing.T) {
	called := false
	h := SharedArrayBuffer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if !called {
		t.Error("next handler not called")
	}
}

// scriptSrc returns the sources of the CSP's script-src directive.
func scriptSrc(t *testing.T, csp string) []string {
	t.Helper()
	for _, d := range strings.Split(csp, ";") {
		f := strings.Fields(d)
		if len(f) > 0 && f[0] == "script-src" {
			return f[1:]
		}
	}
	t.Fatalf("no script-src directive in CSP %q", csp)
	return nil
}

// vim.wasm is compiled in the browser: without 'wasm-unsafe-eval' the
// CSP blocks WebAssembly.instantiate and the Vim editor never starts.
// JavaScript eval and inline scripts must stay blocked all the same.
func TestSecurityHeaders_cspAllowsWasmButNotEval(t *testing.T) {
	handlers := map[string]http.Handler{
		"SecurityHeaders":    SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})),
		"SecurityHeadersFor": SecurityHeadersFor("https://s3.example.com")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})),
	}
	for name, h := range handlers {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		srcs := scriptSrc(t, rec.Header().Get("Content-Security-Policy"))
		has := func(want string) bool {
			for _, s := range srcs {
				if s == want {
					return true
				}
			}
			return false
		}
		if !has("'self'") || !has("'wasm-unsafe-eval'") {
			t.Errorf("%s: script-src = %v, want 'self' and 'wasm-unsafe-eval'", name, srcs)
		}
		for _, banned := range []string{"'unsafe-eval'", "'unsafe-inline'", "*"} {
			if has(banned) {
				t.Errorf("%s: script-src = %v, must not contain %s", name, srcs, banned)
			}
		}
	}
}

func TestSecurityHeadersFor_extendsConnectSrcOnly(t *testing.T) {
	h := SecurityHeadersFor("https://s3.example.com")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "connect-src 'self' https://s3.example.com;") {
		t.Errorf("CSP = %q, want the extra origin in connect-src", csp)
	}
	if strings.Count(csp, "https://s3.example.com") != 1 {
		t.Errorf("CSP = %q, extra origin must appear in connect-src only", csp)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("missing nosniff / frame-sameorigin headers: %v", rec.Header())
	}
}

// #121: framing must stay same-origin-only (clickjacking protection), but
// same-origin framing must be allowed — the note view embeds a PDF
// attachment in its own <iframe>, which "frame-ancestors 'none'" /
// "X-Frame-Options: DENY" blocked even though it never left this origin.
func TestSecurityHeaders_allowsSameOriginFramingOnly(t *testing.T) {
	h := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Errorf("X-Frame-Options = %q, want SAMEORIGIN", got)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'self';") {
		t.Errorf("CSP = %q, want frame-ancestors 'self'", csp)
	}
	if strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("CSP = %q, must not forbid same-origin framing", csp)
	}
}
