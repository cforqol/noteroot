package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/config"
)

// New hands its logger to the vault package, so a failure the vault
// swallows (here: a trash sidecar that is not JSON) reaches the server
// log and the recent-errors ring.
func TestNew_vaultFailuresReachTheServerLog(t *testing.T) {
	reg := notesFixture(t, map[string]string{"a.md": "a"})
	srv := newTestServer(t, config.AuthNone, reg)
	nb, _ := reg.Get("work")
	if err := os.MkdirAll(nb.Layout.Trash(), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"gone.md": "x", "gone.md.json": "{not json"} {
		if err := os.WriteFile(filepath.Join(nb.Layout.Trash(), name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if rec := get(t, srv, "/n/work/trash", nil); rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	for _, e := range srv.recentLogs.Snapshot() {
		if e.Message == "trash: unreadable sidecar" && e.Attrs["name"] == "gone.md" {
			return
		}
	}
	t.Errorf("no report in the server log: %+v", srv.recentLogs.Snapshot())
}
