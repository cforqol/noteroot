package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"noteroot/internal/config"
)

var jsonHdr = map[string]string{"Content-Type": "application/json"}

func postClientError(t *testing.T, srv *Server, body string, hdr map[string]string) int {
	t.Helper()
	if hdr == nil {
		hdr = jsonHdr
	}
	return doReq(t, srv, http.MethodPost, "/api/v1/client-errors", body, hdr).Code
}

// clientErrorLines returns the "client error" lines of a captured log.
func clientErrorLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range bytes.Split(bytes.TrimSpace(lockedBytes(buf)), []byte("\n")) {
		m := map[string]any{}
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatalf("log line is not JSON: %q", l)
		}
		if m["msg"] == "client error" {
			out = append(out, m)
		}
	}
	return out
}

func TestClientErrors_reportIsLogged(t *testing.T) {
	srv, buf := loggedServer(t, config.AuthNone, nil)
	body := `{"kind":"error","message":"TypeError: x is undefined\n    at save (/app.js:12:3)","page":"/n/work/"}`
	hdr := map[string]string{"Content-Type": "application/json", "User-Agent": "TestBrowser/1.0"}
	if code := postClientError(t, srv, body, hdr); code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	lines := clientErrorLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("lines = %s", buf)
	}
	l := lines[0]
	if l["level"] != "WARN" || l["kind"] != "error" || l["page"] != "/n/work/" || l["user_agent"] != "TestBrowser/1.0" ||
		l["message"] != "TypeError: x is undefined\n    at save (/app.js:12:3)" {
		t.Errorf("line = %v", l)
	}
	if id, _ := l["request_id"].(string); id == "" {
		t.Errorf("no request id: %v", l)
	}
	// Warn and above also lands in the ring the diagnostics bundle reads.
	found := false
	for _, e := range srv.recentLogs.Snapshot() {
		found = found || e.Message == "client error"
	}
	if !found {
		t.Error("the report should reach the recent-errors ring")
	}
}

func TestClientErrors_rejectsWhatItCannotUse(t *testing.T) {
	srv, buf := loggedServer(t, config.AuthNone, nil)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"not json":        {`kind=error`, http.StatusBadRequest},
		"unknown kind":    {`{"kind":"<script>","message":"m"}`, http.StatusBadRequest},
		"no message":      {`{"kind":"error","message":"  "}`, http.StatusBadRequest},
		"unknown field":   {`{"kind":"error","message":"m","extra":{"a":1}}`, http.StatusBadRequest},
		"trailing data":   {`{"kind":"error","message":"m"}{"kind":"error","message":"again"}`, http.StatusBadRequest},
		"body over limit": {`{"kind":"error","message":"` + strings.Repeat("x", maxClientErrorBody) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		if code := postClientError(t, srv, tc.body, nil); code != tc.want {
			t.Errorf("%s: status = %d, want %d", name, code, tc.want)
		}
	}
	if lines := clientErrorLines(t, buf); len(lines) != 0 {
		t.Errorf("a rejected report must not be logged: %v", lines)
	}
}

// A report is a client's word: every field is bounded before it is logged.
func TestClientErrors_fieldsAreClipped(t *testing.T) {
	srv, buf := loggedServer(t, config.AuthNone, nil)
	body, _ := json.Marshal(map[string]string{
		"kind":    "unhandledrejection",
		"message": strings.Repeat("é", 2000), // 4000 bytes
		"page":    "/" + strings.Repeat("p", 1000),
	})
	hdr := map[string]string{"Content-Type": "application/json", "User-Agent": strings.Repeat("u", 1000)}
	if code := postClientError(t, srv, string(body), hdr); code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	l := clientErrorLines(t, buf)[0]
	msg, page, ua := l["message"].(string), l["page"].(string), l["user_agent"].(string)
	if len(msg) > maxClientErrorMessage+3 || !utf8.ValidString(msg) || !strings.HasSuffix(msg, "...") {
		t.Errorf("message: %d bytes, valid=%v", len(msg), utf8.ValidString(msg))
	}
	if len(page) > maxClientErrorPage+3 || len(ua) > maxLoggedHeader+3 {
		t.Errorf("page = %d bytes, user_agent = %d bytes", len(page), len(ua))
	}
}

func TestClientErrors_needsTheSameAccessAsAnyMutation(t *testing.T) {
	srv, buf := loggedServer(t, config.AuthForward, nil)
	body := `{"kind":"error","message":"m"}`

	if code := postClientError(t, srv, body, nil); code != http.StatusUnauthorized {
		t.Errorf("unauthenticated: status = %d, want 401", code)
	}
	cross := map[string]string{"Content-Type": "application/json", "X-Auth-User": "alice", "Origin": "https://evil.example"}
	if code := postClientError(t, srv, body, cross); code != http.StatusForbidden {
		t.Errorf("cross-origin: status = %d, want 403", code)
	}
	if lines := clientErrorLines(t, buf); len(lines) != 0 {
		t.Fatalf("nothing should be logged yet: %v", lines)
	}

	ok := map[string]string{"Content-Type": "application/json", "X-Auth-User": "alice"}
	if code := postClientError(t, srv, body, ok); code != http.StatusNoContent {
		t.Fatalf("authenticated: status = %d", code)
	}
	if l := clientErrorLines(t, buf)[0]; l["user"] != "alice" {
		t.Errorf("line = %v", l)
	}
}

// One broken page in a loop must not become the whole log.
func TestClientErrors_rateLimited(t *testing.T) {
	srv, buf := loggedServer(t, config.AuthNone, nil)
	now := time.Unix(1_700_000_000, 0)
	srv.clientErrs.now = func() time.Time { return now }
	body := `{"kind":"error","message":"again"}`

	for i := 0; i < clientErrorBurst; i++ {
		if code := postClientError(t, srv, body, nil); code != http.StatusNoContent {
			t.Fatalf("report %d: status = %d", i, code)
		}
	}
	for i := 0; i < 5; i++ {
		if code := postClientError(t, srv, body, nil); code != http.StatusTooManyRequests {
			t.Fatalf("over the limit: status = %d, want 429", code)
		}
	}
	if n := len(clientErrorLines(t, buf)); n != clientErrorBurst {
		t.Errorf("logged %d reports, want %d", n, clientErrorBurst)
	}
	if n := strings.Count(string(lockedBytes(buf)), "client error reports dropped: rate limit reached"); n != 1 {
		t.Errorf("the drop should be announced once per window, got %d", n)
	}

	now = now.Add(clientErrorWindow)
	if code := postClientError(t, srv, body, nil); code != http.StatusNoContent {
		t.Errorf("a new window should accept reports again: %d", code)
	}
}

func TestClipText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"short", 10, "short"},
		{"exactly10!", 10, "exactly10!"},
		{"abcdef", 3, "abc..."},
		{"aé", 2, "a..."}, // never cuts a rune in half
	} {
		if got := clipText(tc.in, tc.max); got != tc.want {
			t.Errorf("clipText(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}
