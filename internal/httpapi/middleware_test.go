package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/vault"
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
		if v, ok := requestIDFrom(r.Context()), requestIDFrom(r.Context()) != ""; ok {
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
		// no third-party script origin (#345): mermaid is vendored
		for _, src := range srcs {
			if strings.Contains(src, "://") || strings.Contains(src, ".") {
				t.Errorf("%s: script-src = %v, must not allow the origin %s", name, srcs, src)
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

// The web app manifest is fetched with credentials; default-src 'none' alone
// blocks it, so the policy names it.
func TestSecurityHeaders_allowsTheSameOriginManifest(t *testing.T) {
	h := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "manifest-src 'self';") {
		t.Errorf("CSP = %q, want manifest-src 'self'", csp)
	}
}

// capture returns a logger writing JSON lines into the returned buffer.
//
// Writes take capturedLogMu so a test can read or reset the buffer
// (via the *Locked helpers) while background goroutines such as plugin
// event loops are still logging.
func captureLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewJSONHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

var capturedLogMu sync.Mutex

type lockedWriter struct{ buf *bytes.Buffer }

func (w lockedWriter) Write(p []byte) (int, error) {
	capturedLogMu.Lock()
	defer capturedLogMu.Unlock()
	return w.buf.Write(p)
}

// lockedBytes returns a copy of the buffer taken under the writer's lock.
func lockedBytes(buf *bytes.Buffer) []byte {
	capturedLogMu.Lock()
	defer capturedLogMu.Unlock()
	return bytes.Clone(buf.Bytes())
}

func resetCapturedLog(buf *bytes.Buffer) {
	capturedLogMu.Lock()
	defer capturedLogMu.Unlock()
	buf.Reset()
}

func lastLine(buf *bytes.Buffer) map[string]any {
	lines := bytes.Split(bytes.TrimSpace(lockedBytes(buf)), []byte("\n"))
	m := map[string]any{}
	_ = json.Unmarshal(lines[len(lines)-1], &m)
	return m
}

func runLogged(h http.HandlerFunc, path string) (*bytes.Buffer, *httptest.ResponseRecorder) {
	l, buf := captureLogger()
	rec := httptest.NewRecorder()
	Chain(h, RequestID, Log(l)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return buf, rec
}

func TestLog_levelFollowsStatusAndCarriesRequestID(t *testing.T) {
	cases := []struct {
		status int
		level  string
	}{{200, "INFO"}, {404, "WARN"}, {500, "ERROR"}}
	for _, c := range cases {
		buf, rec := runLogged(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(c.status) }, "/n/x/note")
		line := lastLine(buf)
		if line["level"] != c.level {
			t.Errorf("status %d logged at %v, want %s", c.status, line["level"], c.level)
		}
		if line["request_id"] != rec.Header().Get("X-Request-Id") || line["request_id"] == "" {
			t.Errorf("request_id = %v, header = %q", line["request_id"], rec.Header().Get("X-Request-Id"))
		}
	}
}

func TestLog_recordsBytesWritten(t *testing.T) {
	buf, _ := runLogged(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("hello")) }, "/n/x/note")
	if lastLine(buf)["bytes"] != float64(5) {
		t.Errorf("bytes = %v", lastLine(buf)["bytes"])
	}
}

func TestLog_noiseIsDebug(t *testing.T) {
	for _, p := range []string{"/healthz", "/readyz", "/app.js", "/"} {
		buf, _ := runLogged(func(w http.ResponseWriter, r *http.Request) {}, p)
		if lastLine(buf)["level"] != "DEBUG" {
			t.Errorf("%s logged at %v, want DEBUG", p, lastLine(buf)["level"])
		}
	}
	// ...but a failing static/health request is still surfaced.
	buf, _ := runLogged(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, "/healthz")
	if lastLine(buf)["level"] != "ERROR" {
		t.Errorf("failing /healthz logged at %v", lastLine(buf)["level"])
	}
}

func TestLog_panicStillProducesRequestLineAs500(t *testing.T) {
	l, buf := captureLogger()
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("kaboom") }),
		RequestID, Recover(l), Log(l))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/n/x/note", nil))

	var req, pan map[string]any
	for _, ln := range bytes.Split(bytes.TrimSpace(lockedBytes(buf)), []byte("\n")) {
		m := map[string]any{}
		_ = json.Unmarshal(ln, &m)
		switch m["msg"] {
		case "req":
			req = m
		case "panic":
			pan = m
		}
	}
	if req == nil || req["status"] != float64(500) || req["level"] != "ERROR" {
		t.Errorf("req line = %v", req)
	}
	if pan == nil {
		t.Fatal("no panic line")
	}
	if pan["request_id"] != rec.Header().Get("X-Request-Id") || pan["method"] != "GET" {
		t.Errorf("panic missing context: %v", pan)
	}
	if s, _ := pan["stack"].(string); !strings.Contains(s, "goroutine") {
		t.Errorf("panic has no stack: %v", pan["stack"])
	}
}

func TestStatusWriter_flushAndUnwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: rec, code: 200}
	sw.Flush()
	if !rec.Flushed {
		t.Error("Flush not forwarded")
	}
	if sw.Unwrap() != http.ResponseWriter(rec) {
		t.Error("Unwrap wrong")
	}
}

func TestLog_truncatesSpoofableHeaders(t *testing.T) {
	l, buf := captureLogger()
	req := httptest.NewRequest(http.MethodGet, "/n/x/note", nil)
	req.Header.Set("X-Auth-User", strings.Repeat("u", 500))
	req.Header.Set("X-Forwarded-For", strings.Repeat("1", 500))
	// Through Auth: the request log only names a user Auth accepted.
	Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), Log(l), Auth(config.AuthForward)).
		ServeHTTP(httptest.NewRecorder(), req)
	line := lastLine(buf)
	if len(line["user"].(string)) > 131 || len(line["ip"].(string)) > 131 {
		t.Errorf("not truncated: user=%d ip=%d", len(line["user"].(string)), len(line["ip"].(string)))
	}
}

func TestVaultError_logsOnlyUnexpectedFailures(t *testing.T) {
	l, buf := captureLogger()
	s := &Server{log: l}
	req := httptest.NewRequest(http.MethodPut, "/n/work/note?path=a.md", nil)
	req.SetPathValue("slug", "work")
	rec := httptest.NewRecorder()
	s.vaultError(rec, req, vault.ErrNotFound)
	if rec.Code != 404 || len(lockedBytes(buf)) != 0 {
		t.Errorf("sentinel: code=%d logged=%q", rec.Code, lockedBytes(buf))
	}
	rec = httptest.NewRecorder()
	s.vaultError(rec, req, errors.New("write /secret/abs/path: no space left on device"))
	line := lastLine(buf)
	if line["level"] != "WARN" || line["notebook"] != "work" || line["method"] != "PUT" ||
		!strings.Contains(line["err"].(string), "no space left") {
		t.Errorf("log line = %v", line)
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("response leaked the path: %s", rec.Body.String())
	}
}

func TestLog_5xxIncludesResponseExcerpt(t *testing.T) {
	buf, _ := runLogged(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":"resources unavailable"}`))
		_, _ = w.Write([]byte(strings.Repeat("x", 1000)))
	}, "/n/x/resources")
	line := lastLine(buf)
	resp, _ := line["response"].(string)
	if !strings.HasPrefix(resp, `{"error":"resources unavailable"}`) || len(resp) > 300 {
		t.Errorf("response excerpt = %q (len %d)", resp, len(resp))
	}
}

func TestLog_non5xxHasNoResponseExcerpt(t *testing.T) {
	buf, _ := runLogged(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}, "/n/x/note")
	if _, ok := lastLine(buf)["response"]; ok {
		t.Error("4xx should not carry a response excerpt")
	}
}

func imgSrc(t *testing.T, csp string) []string {
	t.Helper()
	for _, d := range strings.Split(csp, ";") {
		f := strings.Fields(d)
		if len(f) > 0 && f[0] == "img-src" {
			return f[1:]
		}
	}
	t.Fatalf("no img-src in %q", csp)
	return nil
}

// A note must not make the browser contact another host (#346): remote images
// are refused unless the operator lists the host.
func TestSecurityHeaders_imgSrcAllowsNoRemoteHostByDefault(t *testing.T) {
	noop := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for name, h := range map[string]http.Handler{
		"SecurityHeaders":    SecurityHeaders(noop),
		"SecurityHeadersFor": SecurityHeadersFor("https://s3.example.com")(noop),
		"With empty":         SecurityHeadersWith("", "")(noop),
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		got := strings.Join(imgSrc(t, rec.Header().Get("Content-Security-Policy")), " ")
		if got != "'self' data: blob:" {
			t.Errorf("%s: img-src = %q", name, got)
		}
	}
}

func TestSecurityHeadersWith_listsTheAllowedImageHosts(t *testing.T) {
	h := SecurityHeadersWith("", "https://img.example.com https://*.cdn.example.org")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	got := strings.Join(imgSrc(t, rec.Header().Get("Content-Security-Policy")), " ")
	if got != "'self' data: blob: https://img.example.com https://*.cdn.example.org" {
		t.Fatalf("img-src = %q", got)
	}
}
