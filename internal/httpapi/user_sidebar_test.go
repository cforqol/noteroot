package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/config"
)

func sidebarHidden(t *testing.T, srv *Server, hdr map[string]string) []string {
	t.Helper()
	rec := doReq(t, srv, http.MethodGet, "/api/v1/user/sidebar", "", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", rec.Code, rec.Body)
	}
	var out struct {
		Hidden []string `json:"hidden"`
	}
	decodeJSON(t, rec, &out)
	return out.Hidden
}

func putSidebar(t *testing.T, srv *Server, body string, hdr map[string]string) int {
	t.Helper()
	h := map[string]string{"Content-Type": "application/json", "Origin": "http://example.com"}
	for k, v := range hdr {
		h[k] = v
	}
	return doReq(t, srv, http.MethodPut, "/api/v1/user/sidebar", body, h).Code
}

func TestUserSidebar_defaultsToNothingHidden(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	got := sidebarHidden(t, srv, nil)
	if got == nil || len(got) != 0 {
		t.Fatalf("hidden = %#v, want an empty list", got)
	}
}

func TestUserSidebar_storesAndSurvivesARestart(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	if code := putSidebar(t, srv, `{"hidden":["tags","daily-notes","tags"]}`, nil); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	if got := sidebarHidden(t, srv, nil); len(got) != 2 || got[0] != "daily-notes" || got[1] != "tags" {
		t.Fatalf("hidden = %v", got)
	}
	// A second server on the same data dir (another device, after a restart).
	again := New(srv.cfg, newTestLogger(), srv.reg)
	stopBackgroundOnCleanup(t, again)
	if got := sidebarHidden(t, again, nil); len(got) != 2 {
		t.Fatalf("after restart hidden = %v", got)
	}
}

func TestUserSidebar_isPerUser(t *testing.T) {
	srv := newTestServer(t, config.AuthForward, nil)
	alice := map[string]string{"X-Auth-User": "alice"}
	bob := map[string]string{"X-Auth-User": "bob"}
	if code := putSidebar(t, srv, `{"hidden":["tags"]}`, alice); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	if got := sidebarHidden(t, srv, bob); len(got) != 0 {
		t.Fatalf("bob sees alice's choice: %v", got)
	}
	if got := sidebarHidden(t, srv, alice); len(got) != 1 {
		t.Fatalf("alice lost her choice: %v", got)
	}
}

func TestUserSidebar_refusesToHideTrash(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	rec := doReq(t, srv, http.MethodPut, "/api/v1/user/sidebar", `{"hidden":["tags","trash"]}`,
		map[string]string{"Content-Type": "application/json", "Origin": "http://example.com"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "trash") {
		t.Errorf("error should name the trash: %s", rec.Body)
	}
	if got := sidebarHidden(t, srv, nil); len(got) != 0 {
		t.Errorf("a refused write stored %v", got)
	}
}

func TestUserSidebar_rejectsBadInput(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	for _, body := range []string{`{`, `{"hidden":"tags"}`, `{"hidden":["Bad Id"]}`, `{"hidden":null}`, `{}`} {
		if code := putSidebar(t, srv, body, nil); code != http.StatusBadRequest {
			t.Errorf("%s -> %d, want 400", body, code)
		}
	}
}

func TestUserSidebar_storeFailureIs5xxAndNeverLeaksPath(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	if err := os.MkdirAll(filepath.Join(srv.cfg.DataDir, userPrefsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := doReq(t, srv, http.MethodGet, "/api/v1/user/sidebar", "", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), srv.cfg.DataDir) {
		t.Errorf("response leaks a path: %s", rec.Body)
	}
	if code := putSidebar(t, srv, `{"hidden":["tags"]}`, nil); code != http.StatusInternalServerError {
		t.Errorf("PUT = %d, want 500", code)
	}
}

func TestUserSidebar_requiresCredentialsAndRefusesTokens(t *testing.T) {
	srv := newTestServer(t, config.AuthForward, openTestRegistry(t, "work"))
	if rec := doReq(t, srv, http.MethodGet, "/api/v1/user/sidebar", "", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("no credentials = %d, want 401", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodGet, "/api/v1/user/sidebar", "",
		map[string]string{"Authorization": "Bearer nr_notarealtoken"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("bearer token = %d, want 401: preferences are session only", rec.Code)
	}
}

func TestUserSidebar_logsTheChangeWithoutPersonalData(t *testing.T) {
	var buf bytes.Buffer
	srv := newTestServer(t, config.AuthNone, nil)
	srv.log = slog.New(slog.NewJSONHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if code := putSidebar(t, srv, `{"hidden":["tags"]}`, nil); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	line := string(lockedBytes(&buf))
	if !strings.Contains(line, "sidebar sections updated") || !strings.Contains(line, `"hidden":1`) {
		t.Errorf("missing log event: %s", line)
	}
	var rec map[string]any
	_ = json.Unmarshal(bytes.SplitN(lockedBytes(&buf), []byte("\n"), 2)[0], &rec)
	if _, has := rec["user"]; has {
		t.Errorf("log carries the user: %s", line)
	}
}
