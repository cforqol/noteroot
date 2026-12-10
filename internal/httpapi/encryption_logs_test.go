package httpapi

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/platform"
)

// #207: the audit trail of an encrypted notebook names the event and the
// notebook, never the note.
func TestAuditOfEncryptedNotebookCarriesNoPaths(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	enableEnc(t, srv)
	nb, _ := srv.reg.Get("work")
	srv.emit(httptest.NewRequest("PUT", "/n/work/note", nil), nb, "note.rename", "clients/acme/q4.md",
		map[string]any{"from": "clients/acme/old.md"})

	db, _, err := platform.Open(context.Background(), nb.Layout.PlatformDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	entries, err := db.AuditQuery(context.Background(), 10)
	if err != nil || len(entries) == 0 {
		t.Fatalf("audit: %v %v", entries, err)
	}
	e := entries[0]
	if e.Action != "note.rename" || e.Resource != "work" {
		t.Errorf("entry = %+v, want action note.rename on resource work", e)
	}
	if strings.Contains(e.Resource+e.Detail, "acme") {
		t.Errorf("audit leaks a name: %+v", e)
	}
}

func TestAuditOfPlainNotebookKeepsPaths(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	nb, _ := srv.reg.Get("work")
	srv.emit(httptest.NewRequest("PUT", "/n/work/note", nil), nb, "note.write", "a.md", nil)
	db, _, _ := platform.Open(context.Background(), nb.Layout.PlatformDB())
	defer func() { _ = db.Close() }()
	entries, _ := db.AuditQuery(context.Background(), 10)
	if len(entries) == 0 || entries[0].Resource != "work/a.md" {
		t.Fatalf("plain audit changed: %+v", entries)
	}
}

// Log lines about an encrypted notebook's notes never carry the path.
func TestLogPathRedactsOnlyEncryptedNotebooks(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	nb, _ := srv.reg.Get("work")
	if got := srv.logPath(nb, "a.md"); got != "a.md" {
		t.Errorf("plain notebook path = %q", got)
	}
	enableEnc(t, srv)
	nb, _ = srv.reg.Get("work") // the registry swaps in the updated manifest
	if got := srv.logPath(nb, "a.md"); got != redactedPath {
		t.Errorf("encrypted notebook path = %q, want %q", got, redactedPath)
	}
	if got := srv.logPathSlug("work", "a.md"); got != redactedPath {
		t.Errorf("by slug = %q", got)
	}
	if got := srv.logPathSlug("nope", "a.md"); got != "a.md" {
		t.Errorf("a slug naming no notebook has nothing to protect, got %q", got)
	}
}

func TestImportFailureLogOmitsPathOfEncryptedNotebook(t *testing.T) {
	srv, buf := tracedServer(t, notesFixture(t, map[string]string{"a.md": "alpha"}))
	srv.encParams = fastKDF
	enableEnc(t, srv)
	buf.Reset()
	_ = srv.importVaultFailure(httptest.NewRequest("POST", "/n/work/import", nil), "work", "write",
		"secret-plans/q4.md", errors.New("disk exploded"))
	if strings.Contains(string(lockedBytes(buf)), "secret-plans") {
		t.Fatalf("log leaks a path: %s", string(lockedBytes(buf)))
	}
	if !strings.Contains(string(lockedBytes(buf)), "import: note failed") {
		t.Fatalf("failure not logged: %s", string(lockedBytes(buf)))
	}
}
