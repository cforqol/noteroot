package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"noteroot/internal/backup"
	"noteroot/internal/config"
	"noteroot/internal/crypt"
)

func drillLatest(t *testing.T, dir string, key *crypt.Key) backup.Report {
	t.Helper()
	p, err := backup.LatestManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := backup.LoadManifest(p)
	if err != nil {
		t.Fatal(err)
	}
	r, err := backup.Drill(context.Background(), backup.DrillOptions{Dir: dir, Manifest: m, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCreateBackup_savesAManifestThatAPassingDrillAccepts(t *testing.T) {
	reg := notesFixture(t, map[string]string{"index.md": "# Test"})
	srv := newTestServer(t, config.AuthNone, reg)
	nb := reg.List()[0]
	initGitVault(t, nb.Layout.Vault())

	req := httptest.NewRequest(http.MethodPost, "/n/work/backup", nil)
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	if r := drillLatest(t, nb.Layout.Backups(), nil); !r.OK() {
		t.Fatalf("drill: %+v", r.Checks)
	}
}

func TestBackupSweep_savesAManifestToo(t *testing.T) {
	reg := notesFixture(t, map[string]string{"index.md": "# Test"})
	srv := newTestServer(t, config.AuthNone, reg)
	nb := reg.List()[0]
	initGitVault(t, nb.Layout.Vault())
	srv.runBackupSweep()
	if r := drillLatest(t, nb.Layout.Backups(), nil); !r.OK() {
		t.Fatalf("drill: %+v", r.Checks)
	}
}

func TestBackupManifest_ofAnEncryptedNotebookMatchesTheSealedFiles(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	vaultWithHistory(t, srv)
	enableEnc(t, srv)
	backupOnce(t, srv)
	nb, _ := srv.reg.Get("work")
	key, err := encryptionKeyFor(nb)
	if err != nil || key == nil {
		t.Fatalf("key: %v", err)
	}
	defer key.Zero()
	if r := drillLatest(t, nb.Layout.Backups(), key); !r.OK() {
		t.Fatalf("drill: %+v", r.Checks)
	}
}
