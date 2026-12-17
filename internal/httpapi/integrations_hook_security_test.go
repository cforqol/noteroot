package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/integrations"
)

func hookServer(t *testing.T) *Server {
	t.Helper()
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x\n"}))
	writeConfig(t, srv, "hooks", "inbox", "path = \"inbox/in.md\"\nmode = \"append\"\n")
	if rec := doReq(t, srv, http.MethodPost, "/n/work/integrations/reload", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("reload = %d, body=%s", rec.Code, rec.Body)
	}
	setSecret(t, srv, "hooks", "inbox", "topsecret")
	return srv
}

func tsHeaders(secret, ts string, body string) map[string]string {
	return map[string]string{
		"X-Noteroot-Timestamp": ts,
		"X-Noteroot-Signature": integrations.SignTimestamped(secret, ts, []byte(body)),
	}
}

func nowTS(offset time.Duration) string {
	return strconv.FormatInt(time.Now().Add(offset).Unix(), 10)
}

func TestWebhook_timestampedDeliveryAcceptedOnceThenRefusedAsReplay(t *testing.T) {
	srv := hookServer(t)
	body := "tick\n"
	h := tsHeaders("topsecret", nowTS(0), body)
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h); rec.Code != http.StatusOK {
		t.Fatalf("first = %d, body=%s", rec.Code, rec.Body)
	}
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h); rec.Code != http.StatusUnauthorized {
		t.Errorf("replay = %d, want 401", rec.Code)
	}
	// A fresh timestamp over the same body is a new delivery.
	// Offsets far apart: a clock tick between requests can never make
	// two of them share a timestamp and signature.
	h3 := tsHeaders("topsecret", nowTS(-2*time.Minute), body)
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h3); rec.Code != http.StatusOK {
		t.Errorf("fresh timestamp = %d, body=%s", rec.Code, rec.Body)
	}
}

func TestWebhook_timestampOutsideWindowRefused(t *testing.T) {
	srv := hookServer(t)
	body := "tick\n"
	for _, off := range []time.Duration{-10 * time.Minute, 10 * time.Minute} {
		h := tsHeaders("topsecret", nowTS(off), body)
		if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h); rec.Code != http.StatusUnauthorized {
			t.Errorf("offset %v = %d, want 401", off, rec.Code)
		}
	}
	h := tsHeaders("topsecret", "not-a-number", body)
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h); rec.Code != http.StatusUnauthorized {
		t.Errorf("garbage timestamp = %d, want 401", rec.Code)
	}
}

func TestWebhook_timestampBindsSignature(t *testing.T) {
	srv := hookServer(t)
	body := "tick\n"
	// Body-only signature with a timestamp header: no downgrade.
	h := map[string]string{
		"X-Noteroot-Timestamp": nowTS(0),
		"X-Noteroot-Signature": integrations.Sign("topsecret", []byte(body)),
	}
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h); rec.Code != http.StatusUnauthorized {
		t.Errorf("body-only sig + timestamp = %d, want 401", rec.Code)
	}
	// Timestamped signature with the timestamp header stripped.
	ts := tsHeaders("topsecret", nowTS(0), body)
	delete(ts, "X-Noteroot-Timestamp")
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, ts); rec.Code != http.StatusUnauthorized {
		t.Errorf("timestamped sig without timestamp = %d, want 401", rec.Code)
	}
	// Timestamp swapped after signing.
	sw := tsHeaders("topsecret", nowTS(0), body)
	sw["X-Noteroot-Timestamp"] = nowTS(-time.Minute)
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, sw); rec.Code != http.StatusUnauthorized {
		t.Errorf("swapped timestamp = %d, want 401", rec.Code)
	}
}

func TestWebhook_withoutTimestampAndGitHubFormStillWork(t *testing.T) {
	srv := hookServer(t)
	body := "plain\n"
	sig := integrations.Sign("topsecret", []byte(body))
	for i := 0; i < 2; i++ { // body-only repeats are accepted: no replay protection
		if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body,
			map[string]string{"X-Noteroot-Signature": sig}); rec.Code != http.StatusOK {
			t.Fatalf("body-only %d = %d", i, rec.Code)
		}
	}
	// GitHub header ignores any timestamp header and stays body-only.
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body,
		map[string]string{"X-Hub-Signature-256": sig, "X-Noteroot-Timestamp": "1"}); rec.Code != http.StatusOK {
		t.Errorf("github form = %d, body=%s", rec.Code, rec.Body)
	}
}

func TestWebhook_failedSignatureThrottle(t *testing.T) {
	srv := hookServer(t)
	body := "x\n"
	bad := map[string]string{"X-Noteroot-Signature": "sha256=bad"}
	for i := 0; i < integrations.HookFailuresPerMinute; i++ {
		if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, bad); rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad %d = %d, want 401", i, rec.Code)
		}
	}
	rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, bad)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over limit = %d, want 429", rec.Code)
	}
	if n, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || n < 1 {
		t.Errorf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	// Even a correctly signed request from the throttled client waits:
	// the check runs before signature work.
	good := map[string]string{"X-Noteroot-Signature": integrations.Sign("topsecret", []byte(body))}
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, good); rec.Code != http.StatusTooManyRequests {
		t.Errorf("good while throttled = %d, want 429", rec.Code)
	}
	// Another client address is unaffected.
	req := httptest.NewRequest(http.MethodPost, "/hooks/work/inbox", strings.NewReader(body))
	req.RemoteAddr = "198.51.100.7:4444"
	req.Header.Set("X-Noteroot-Signature", good["X-Noteroot-Signature"])
	other := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(other, req)
	if other.Code != http.StatusOK {
		t.Errorf("other client = %d, body=%s", other.Code, other.Body)
	}
}

func TestWebhook_replaysAndStaleTimestampsDoNotFeedTheThrottle(t *testing.T) {
	srv := hookServer(t)
	body := "tick\n"
	h := tsHeaders("topsecret", nowTS(0), body)
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h); rec.Code != http.StatusOK {
		t.Fatalf("first = %d, body=%s", rec.Code, rec.Body)
	}
	stale := tsHeaders("topsecret", nowTS(-10*time.Minute), body)
	for i := 0; i < integrations.HookFailuresPerMinute*2; i++ {
		if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, h); rec.Code != http.StatusUnauthorized {
			t.Fatalf("replay %d = %d, want 401", i, rec.Code)
		}
		if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, stale); rec.Code != http.StatusUnauthorized {
			t.Fatalf("stale %d = %d, want 401", i, rec.Code)
		}
	}
	// The same client can still deliver afterwards.
	fresh := tsHeaders("topsecret", nowTS(-2*time.Minute), body)
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, fresh); rec.Code != http.StatusOK {
		t.Errorf("fresh after replays = %d, body=%s", rec.Code, rec.Body)
	}
}

func TestWebhook_unparseableTimestampsCountTowardThrottle(t *testing.T) {
	srv := hookServer(t)
	body := "x\n"
	bad := tsHeaders("topsecret", "not-a-number", body)
	for i := 0; i < integrations.HookFailuresPerMinute; i++ {
		if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, bad); rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad %d = %d, want 401", i, rec.Code)
		}
	}
	if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, bad); rec.Code != http.StatusTooManyRequests {
		t.Errorf("over limit = %d, want 429", rec.Code)
	}
}

func TestWebhook_successfulDeliveriesDoNotCountTowardThrottle(t *testing.T) {
	srv := hookServer(t)
	body := "x\n"
	good := map[string]string{"X-Noteroot-Signature": integrations.Sign("topsecret", []byte(body))}
	for i := 0; i < integrations.HookFailuresPerMinute*3; i++ {
		if rec := doReq(t, srv, http.MethodPost, "/hooks/work/inbox", body, good); rec.Code != http.StatusOK {
			t.Fatalf("good %d = %d", i, rec.Code)
		}
	}
}

func TestWebhook_unknownAnswersAreIndistinguishable(t *testing.T) {
	srv := hookServer(t)
	writeConfig(t, srv, "hooks", "nosecret", "path = \"inbox/n.md\"\n")
	if rec := doReq(t, srv, http.MethodPost, "/n/work/integrations/reload", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("reload = %d", rec.Code)
	}
	hdr := map[string]string{"X-Noteroot-Signature": "sha256=bad"}
	var first string
	for _, target := range []string{"/hooks/work/ghost", "/hooks/work/nosecret", "/hooks/nowhere/inbox"} {
		rec := doReq(t, srv, http.MethodPost, target, "x", hdr)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", target, rec.Code)
		}
		if first == "" {
			first = rec.Body.String()
		} else if rec.Body.String() != first {
			t.Errorf("%s body %q differs from %q", target, rec.Body.String(), first)
		}
	}
}
