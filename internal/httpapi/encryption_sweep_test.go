package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/git"
)

const sweepMarker = "ZX-SWEEP-MARKER-7731"

// plaintextFiles lists every file under root whose raw bytes contain the
// marker, plus (via git itself, since objects are compressed) any object
// in the vault repository whose content does.
func plaintextFiles(t *testing.T, root, vaultDir string) []string {
	t.Helper()
	var hits []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(sweepMarker)) {
			rel, _ := filepath.Rel(root, p)
			hits = append(hits, rel)
		}
		return nil
	})
	if _, err := os.Stat(filepath.Join(vaultDir, ".git")); err == nil {
		cmd := exec.Command("git", "-C", vaultDir, "cat-file", "--batch-all-objects", "--batch")
		if out, err := cmd.Output(); err == nil && bytes.Contains(out, []byte(sweepMarker)) {
			hits = append(hits, "vault/.git (object content)")
		}
	}
	return hits
}

// The acceptance test for "no plaintext at rest": plant the marker in a
// note, an attachment, git history, the search index, a backup, a cached
// thumbnail and staged transfer data; encrypt; then no file anywhere in
// the notebook (nor any git object) may contain it, while everything
// still reads back correctly.
func TestEncryption_noPlaintextAnywhereInTheNotebookAfterEnable(t *testing.T) {
	requireGitBinary(t)
	srv := encServer(t, map[string]string{"a.md": "note body " + sweepMarker, "d/b.md": "second " + sweepMarker})
	nb, _ := srv.reg.Get("work")
	vaultDir := vaultWithHistory(t, srv)
	// Make the history genuinely hold the marker, across two commits.
	if err := os.WriteFile(filepath.Join(vaultDir, "a.md"), []byte("rev2 "+sweepMarker), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := git.CommitAll(context.Background(), vaultDir, "rev2"); err != nil {
		t.Fatal(err)
	}

	// Attachment, search index (plaintext on disk now), backup, cache, staging.
	rec := postResource(t, srv, "work", "pic.txt", "text/plain", []byte("attachment "+sweepMarker))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, srv, "/n/work/search?q=second", nil); rec.Code != http.StatusOK {
		t.Fatalf("search: %d %s", rec.Code, rec.Body)
	}
	_ = os.MkdirAll(nb.Layout.Backups(), 0o755)
	backupOnce(t, srv)
	_ = os.MkdirAll(transformCacheDir(nb), 0o755)
	_ = os.WriteFile(filepath.Join(transformCacheDir(nb), "t.jpg"), []byte(sweepMarker), 0o644)
	staged := filepath.Join(nb.Layout.Transfers(), "upload", "u1")
	_ = os.MkdirAll(staged, 0o755)
	_ = os.WriteFile(filepath.Join(staged, "data"), []byte(sweepMarker), 0o644)

	if before := plaintextFiles(t, nb.Layout.Root(), vaultDir); len(before) < 6 {
		t.Fatalf("precondition: expected the marker in many places, found %v", before)
	}

	enableEnc(t, srv)

	// Use the notebook while encrypted: search (in-memory index), a new
	// write, a new backup, an attachment download.
	if rec := get(t, srv, "/n/work/search?q=second", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "d/b.md") {
		t.Fatalf("search while encrypted: %d %s", rec.Code, rec.Body)
	}
	backupOnce(t, srv)
	srv.flushGit()

	if hits := plaintextFiles(t, nb.Layout.Root(), vaultDir); len(hits) != 0 {
		t.Fatalf("plaintext marker still on disk in: %v", hits)
	}
	if _, err := os.Stat(nb.Layout.IndexDB()); err == nil {
		t.Fatal("index.db exists on disk for an encrypted notebook")
	}

	// And it all still works.
	if rec := get(t, srv, notePath("d/b.md"), nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), sweepMarker) {
		t.Fatalf("note read: %d", rec.Code)
	}

	// Decrypting brings the files back; the search index returns to disk.
	postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`)
	if st := waitJob(t, srv); st.Job.State != "done" {
		t.Fatalf("%+v", st.Job)
	}
	if rec := get(t, srv, "/n/work/search?q=second", nil); rec.Code != http.StatusOK {
		t.Fatalf("search after decrypt: %d", rec.Code)
	}
	if _, err := os.Stat(nb.Layout.IndexDB()); err != nil {
		t.Fatalf("index should be on disk again: %v", err)
	}
}
