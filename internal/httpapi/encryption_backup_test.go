package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/backup"
	"noteroot/internal/crypt"
)

func backupOnce(t *testing.T, srv *Server) backup.Manifest {
	t.Helper()
	rec := postJSON(t, srv, "/n/work/backup", ``)
	if rec.Code != http.StatusOK {
		t.Fatalf("backup: %d %s", rec.Code, rec.Body)
	}
	var m backup.Manifest
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEncryptedNotebookBackupsAreCiphertext(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	_ = os.MkdirAll(nb.Layout.Backups(), 0o755)

	// A plaintext backup taken before encryption is converted by enable.
	old := backupOnce(t, srv)
	oldPath := filepath.Join(nb.Layout.Backups(), old.BundlePath)
	if raw, _ := os.ReadFile(oldPath); crypt.IsEncrypted(raw) {
		t.Fatal("precondition: pre-encryption backup is plaintext")
	}
	enableEnc(t, srv)
	if raw, _ := os.ReadFile(oldPath); !crypt.IsEncrypted(raw) {
		t.Fatal("existing backup not encrypted by enable")
	}

	// A new backup while unlocked is sealed, with matching hashes.
	m := backupOnce(t, srv)
	for _, name := range []string{m.BundlePath, m.StatePath} {
		raw, err := os.ReadFile(filepath.Join(nb.Layout.Backups(), name))
		if err != nil || !crypt.IsEncrypted(raw) {
			t.Fatalf("%s: not ciphertext (%v)", name, err)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(nb.Layout.Backups(), m.BundlePath)); bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("plaintext in sealed backup")
	}

	// A locked notebook refuses manual backups like any other write.
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	if rec := postJSON(t, srv, "/n/work/backup", ``); rec.Code != http.StatusLocked {
		t.Fatalf("locked backup: %d", rec.Code)
	}
}

func TestDisableDecryptsBackups(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	enableEnc(t, srv)
	m := backupOnce(t, srv)
	p := filepath.Join(nb.Layout.Backups(), m.BundlePath)
	if raw, _ := os.ReadFile(p); !crypt.IsEncrypted(raw) {
		t.Fatal("precondition")
	}
	postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`)
	if st := waitJob(t, srv); st.Job.State != "done" {
		t.Fatalf("%+v", st.Job)
	}
	if raw, _ := os.ReadFile(p); crypt.IsEncrypted(raw) {
		t.Fatal("backup still encrypted after decrypt")
	}
}
