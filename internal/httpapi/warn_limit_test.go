package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func hit(h http.Handler, remote string) {
	req := httptest.NewRequest(http.MethodGet, "/n/x/note", nil)
	req.RemoteAddr = remote
	h.ServeHTTP(httptest.NewRecorder(), req)
}

// #136 item 3: a client that keeps getting 4xx cannot make the log (and
// the recent-errors ring) grow without bound, but the first lines, every
// 401/403 and every 5xx always get through.
func TestLog_limitsWarnLinesPerPeer(t *testing.T) {
	l, buf := captureLogger()
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }),
		RequestID, logWith(l, newWarnLimiter(clk.now, 3, time.Minute)))

	for i := 0; i < 7; i++ {
		hit(h, "192.0.2.1:1000")
	}
	if got := len(logLines(t, buf, "req")); got != 7 {
		t.Fatalf("every request still leaves a line, got %d", got)
	}
	count := func(level string) (n int) {
		for _, m := range logLines(t, buf, "req") {
			if m["level"] == level {
				n++
			}
		}
		return
	}
	if count("WARN") != 3 || count("DEBUG") != 4 {
		t.Errorf("warn=%d debug=%d, want 3 and 4", count("WARN"), count("DEBUG"))
	}
	notice := logLines(t, buf, "request warnings rate limited")
	if len(notice) != 1 || notice[0]["level"] != "WARN" || notice[0]["peer"] != "192.0.2.1" ||
		notice[0]["limit"] != float64(3) || notice[0]["window"] != "1m0s" {
		t.Errorf("one notice names the peer and the limit, got %v", notice)
	}

	// Another peer has its own allowance.
	hit(h, "192.0.2.2:1000")
	if last := lastLine(buf); last["level"] != "WARN" || last["remote_addr"] != "192.0.2.2" {
		t.Errorf("other peer line = %v", last)
	}

	// The next window starts afresh and says what it swallowed.
	clk.t = clk.t.Add(2 * time.Minute)
	hit(h, "192.0.2.1:1000")
	last := lastLine(buf)
	if last["level"] != "WARN" || last["suppressed"] != float64(4) {
		t.Errorf("first line of the new window = %v, want WARN with suppressed=4", last)
	}
	hit(h, "192.0.2.1:1000")
	if _, has := lastLine(buf)["suppressed"]; has {
		t.Error("suppressed count must be reported once")
	}
}

func TestLog_neverLimitsAuthFailuresOrServerErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		level  string
	}{{http.StatusUnauthorized, "WARN"}, {http.StatusForbidden, "WARN"}, {http.StatusInternalServerError, "ERROR"}} {
		l, buf := captureLogger()
		clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
		status := tc.status
		h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }),
			RequestID, logWith(l, newWarnLimiter(clk.now, 1, time.Minute)))
		for i := 0; i < 5; i++ {
			hit(h, "192.0.2.1:1")
		}
		for _, m := range logLines(t, buf, "req") {
			if m["level"] != tc.level {
				t.Errorf("status %d demoted to %v", tc.status, m["level"])
			}
		}
	}
}

// 429 is the flood signal itself and is limited like any other 4xx; 2xx
// is untouched.
func TestLog_limitCoversTooManyRequestsAndSkipsSuccess(t *testing.T) {
	l, buf := captureLogger()
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	lim := newWarnLimiter(clk.now, 1, time.Minute)
	status := http.StatusTooManyRequests
	h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }), RequestID, logWith(l, lim))
	hit(h, "192.0.2.1:1")
	hit(h, "192.0.2.1:1")
	if got := logLines(t, buf, "req"); got[0]["level"] != "WARN" || got[1]["level"] != "DEBUG" {
		t.Errorf("429 lines = %v / %v", got[0]["level"], got[1]["level"])
	}
	status = http.StatusOK
	hit(h, "192.0.2.1:1")
	if got := logLines(t, buf, "req"); got[2]["level"] != "INFO" {
		t.Errorf("200 line = %v", got[2]["level"])
	}
}

// The peer table is bounded: a flood of distinct peers cannot grow it.
func TestWarnLimiter_boundedPeerTable(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	lim := newWarnLimiter(clk.now, 1, time.Minute)
	for i := 0; i < maxLimiterPeers*3; i++ {
		lim.admit(time.Duration(i).String())
	}
	if n := lim.size(); n > maxLimiterPeers {
		t.Errorf("table grew to %d", n)
	}
	// Expired entries are reclaimed.
	clk.t = clk.t.Add(2 * time.Minute)
	lim.admit("fresh")
	if n := lim.size(); n > maxLimiterPeers {
		t.Errorf("table after expiry = %d", n)
	}
}
