package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOriginAllowed(t *testing.T) {
	cases := []struct {
		name       string
		value, pub string
		hosts      []string
		want       bool
	}{
		{"public origin exact", "https://notes.example.com", "https://notes.example.com", nil, true},
		{"public origin with trailing slash configured", "https://notes.example.com", "https://notes.example.com/", nil, true},
		{"referer is a full url", "https://notes.example.com/n/a/note?x=1", "https://notes.example.com", nil, true},
		{"letter case", "HTTPS://Notes.Example.COM", "https://notes.example.com", nil, true},
		{"default port spelled out", "https://notes.example.com:443", "https://notes.example.com", nil, true},
		{"other port", "https://notes.example.com:8443", "https://notes.example.com", nil, false},
		{"other scheme", "http://notes.example.com", "https://notes.example.com", nil, false},
		{"other host", "https://evil.example", "https://notes.example.com", nil, false},
		{"suffix trick", "https://notes.example.com.evil.example", "https://notes.example.com", nil, false},
		{"unparseable public origin falls back to literal", "x", "x", nil, false},
		{"null origin", "null", "https://notes.example.com", nil, false},
		{"no public origin: host match", "https://notes.example.com", "", []string{"notes.example.com"}, true},
		{"no public origin: host with port", "http://127.0.0.1:8080", "", []string{"127.0.0.1:8080"}, true},
		{"no public origin: forwarded host", "https://notes.example.com", "", []string{"noteroot:8080", "notes.example.com"}, true},
		{"no public origin: mismatch", "https://notes.example.com", "", []string{"noteroot:8080"}, false},
		{"no public origin: empty host", "https://notes.example.com", "", []string{""}, false},
		{"ipv6", "http://[::1]:8080", "http://[::1]:8080", nil, true},
		{"junk", "%zz", "", []string{"a"}, false},
	}
	for _, c := range cases {
		if got := originAllowed(c.value, c.pub, c.hosts...); got != c.want {
			t.Errorf("%s: originAllowed(%q, %q, %v) = %v, want %v", c.name, c.value, c.pub, c.hosts, got, c.want)
		}
	}
}

func csrfRequest(t *testing.T, public string, set func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	h := CSRF(public)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	r := httptest.NewRequest(http.MethodPut, "http://noteroot:8080/n/a/note", strings.NewReader("x"))
	r.Header.Set("Content-Type", "text/markdown")
	set(r)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestCSRF_behindAProxy(t *testing.T) {
	// the browser says https://notes.example.com while the app sees Host noteroot:8080
	w := csrfRequest(t, "", func(r *http.Request) { r.Header.Set("Origin", "https://notes.example.com") })
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "cross-origin forbidden") || !strings.Contains(w.Body.String(), "hint") {
		t.Fatalf("a rewritten Host without a public origin must be refused with a hint: %d %s", w.Code, w.Body)
	}
	// the configured public origin fixes it, with Origin or with a Referer URL
	for _, hdr := range []struct{ k, v string }{
		{"Origin", "https://notes.example.com"},
		{"Referer", "https://notes.example.com/n/a/"},
	} {
		w = csrfRequest(t, "https://notes.example.com/", func(r *http.Request) { r.Header.Set(hdr.k, hdr.v) })
		if w.Code != http.StatusNoContent {
			t.Errorf("%s with the public origin: %d %s", hdr.k, w.Code, w.Body)
		}
	}
	// a foreign origin is still refused, and bare API clients still pass
	w = csrfRequest(t, "https://notes.example.com", func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	if w.Code != http.StatusForbidden {
		t.Errorf("foreign origin: %d", w.Code)
	}
	w = csrfRequest(t, "https://notes.example.com", func(*http.Request) {})
	if w.Code != http.StatusNoContent {
		t.Errorf("no Origin or Referer: %d", w.Code)
	}
}

func TestRequestHosts_forwardedHostOnlyFromATrustedPeer(t *testing.T) {
	r := httptest.NewRequest(http.MethodPut, "http://noteroot:8080/x", nil)
	r.Header.Set("X-Forwarded-Host", "notes.example.com, other")
	// no trusted-proxy policy in the context: every peer counts as trusted
	got := requestHosts(r)
	if len(got) != 2 || got[1] != "notes.example.com" {
		t.Fatalf("requestHosts = %v", got)
	}
	r2 := httptest.NewRequest(http.MethodPut, "http://noteroot:8080/x", nil)
	if got := requestHosts(r2); len(got) != 1 {
		t.Fatalf("no forwarded header: %v", got)
	}
}

func TestLoggedOrigin(t *testing.T) {
	if got := loggedOrigin("https://Notes.example.com:443/n/secret/plan.md?q=1"); got != "https://notes.example.com" {
		t.Errorf("a Referer is reduced to its origin: %q", got)
	}
	long := strings.Repeat("x", 500)
	if got := loggedOrigin(long); len(got) > maxLoggedHeader+8 {
		t.Errorf("a junk value is clipped: %d", len(got))
	}
	if got := clip("short"); got != "short" {
		t.Errorf("clip: %q", got)
	}
}
