package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/git"
)

func requireGitBinary(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary missing")
	}
}

// vaultWithHistory gives the fixture notebook's vault a plaintext git history.
func vaultWithHistory(t *testing.T, srv *Server) string {
	t.Helper()
	requireGitBinary(t)
	nb, _ := srv.reg.Get("work")
	dir := nb.Layout.Vault()
	if err := git.Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if err := git.CommitAll(context.Background(), dir, "c1 TOP-SECRET-SUBJECT-IS-NOT-HIDDEN"); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestEncryption_gitHistoryIsArchivedOnEnableAndRestoredOnDisable(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	vaultDir := vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	out, _ := exec.Command("git", "-C", vaultDir, "show", "HEAD:a.md").Output()
	if !strings.Contains(string(out), "TOP-SECRET") {
		t.Fatal("precondition: history should hold the plaintext note")
	}

	enableEnc(t, srv)

	// History now only has the marker commit, over ciphertext.
	if s, _ := git.HeadSubject(context.Background(), vaultDir); s != "noteroot: history before encryption archived" {
		t.Fatalf("head = %q", s)
	}
	if out, err := exec.Command("git", "-C", vaultDir, "log", "--all", "-p").CombinedOutput(); err != nil || bytes.Contains(out, []byte("TOP-SECRET")) {
		t.Fatalf("new history leaks plaintext: %v", err)
	}
	if out, _ := exec.Command("git", "-C", vaultDir, "rev-list", "--all", "--count").Output(); strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("commit count %q", out)
	}
	raw, err := os.ReadFile(nb.Layout.HistoryArchive())
	if err != nil || !crypt.IsEncrypted(raw) {
		t.Fatalf("archive missing or not encrypted: %v", err)
	}

	// Decrypting brings the old history back as an ordinary bundle.
	postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`)
	if st := waitJob(t, srv); st.Job.State != "done" {
		t.Fatalf("%+v", st.Job)
	}
	if out, err := exec.Command("git", "-C", vaultDir, "bundle", "verify", nb.Layout.HistoryArchive()).CombinedOutput(); err != nil {
		t.Fatalf("restored bundle invalid: %v\n%s", err, out)
	}
}

func TestEncryption_historyArchiveFailureIsReportedAndResumable(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	// A file where the history directory must go makes archiving fail.
	_ = os.MkdirAll(nb.Layout.App(), 0o755)
	if err := os.WriteFile(nb.Layout.History(), []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("%d", rec.Code)
	}
	st := waitJob(t, srv)
	if st.Job.State != "failed" || !strings.Contains(st.Job.Error, "git history") || st.Pending != "encrypt" {
		t.Fatalf("%+v %+v", st, st.Job)
	}
	if strings.Contains(st.Job.Error, nb.Layout.Root()) {
		t.Fatalf("error leaks a path: %s", st.Job.Error)
	}
	// The old repository must still be intact after a failed archive.
	if _, ok := git.HeadSubject(context.Background(), nb.Layout.Vault()); !ok {
		t.Fatal("old history lost despite failed archive")
	}
	if err := os.Remove(nb.Layout.History()); err != nil {
		t.Fatal(err)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/resume", `{"password":"`+encPW+`"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	if st := waitJob(t, srv); st.Job.State != "done" {
		t.Fatalf("%+v", st.Job)
	}
	if _, err := os.Stat(nb.Layout.HistoryArchive()); err != nil {
		t.Fatalf("archive not written on retry: %v", err)
	}
}

func TestEncryption_autocommitAfterEnableCommitsCiphertext(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	vaultDir := vaultWithHistory(t, srv)
	enableEnc(t, srv)

	rec := get(t, srv, notePath("a.md"), nil)
	etag := rec.Header().Get("ETag")
	req, _ := http.NewRequest(http.MethodPut, putNotePath("a.md"), strings.NewReader("second TOP-SECRET"))
	req.Header.Set("If-Match", etag)
	w := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK && w.Code != http.StatusNoContent {
		t.Fatalf("write: %d %s", w.Code, w.Body)
	}
	srv.flushGit() // commits what the write marked dirty
	if out, err := exec.Command("git", "-C", vaultDir, "log", "--all", "-p").CombinedOutput(); err != nil || bytes.Contains(out, []byte("TOP-SECRET")) {
		t.Fatalf("autocommit leaked plaintext into history: %v", err)
	}
}

// Encrypting replaces the repository; the shipped plaintext history must not
// stay in the store, and the new one replaces it.
func TestEncryption_shippedPlaintextHistoryIsReplacedInTheStore(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	vaultDir := vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	if err := os.MkdirAll(nb.Layout.App(), 0o700); err != nil {
		t.Fatal(err)
	}
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	srv.gitShip.delay = time.Hour
	readyGit(srv)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	old := gitObjects(f)
	if len(old) != 2 {
		t.Fatalf("setup: objects = %v", old)
	}

	enableEnc(t, srv)
	if err := srv.shipGit(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	newHead, _ := exec.Command("git", "-C", vaultDir, "rev-parse", "HEAD").Output()
	m, _ := f.Object(manifestKey(f))
	if !strings.Contains(string(m), strings.TrimSpace(string(newHead))) {
		t.Fatalf("manifest does not name the new history: %s", m)
	}
	for _, k := range gitObjects(f) {
		raw, _ := f.Object(k)
		if bytes.Contains(raw, []byte("TOP-SECRET")) {
			t.Errorf("plaintext history still in the store: %s", k)
		}
	}
	for _, k := range old {
		if !strings.HasSuffix(k, "/manifest") {
			if _, ok := f.Object(k); ok {
				t.Errorf("old bundle still in the store: %s", k)
			}
		}
	}
}
