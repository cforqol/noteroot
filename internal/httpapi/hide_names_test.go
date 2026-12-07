package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/git"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// legacyEncrypted turns the fixture notebook into one encrypted before the
// opaque layout existed: notes encrypted in place under their plain names,
// git history archived, the key loaded. It returns the first archive.
func legacyEncrypted(t *testing.T, srv *Server) []byte {
	t.Helper()
	vaultWithHistory(t, srv)
	params, err := fastKDF()
	if err != nil {
		t.Fatal(err)
	}
	key, params, err := crypt.Setup([]byte(encPW), params)
	if err != nil {
		t.Fatal(err)
	}
	nb, err := srv.reg.SetEncryption("work", notebooks.NewEncryption(params))
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range nb.Layout.CryptRoots() {
		crypt.Keys.Unlock(root, key)
	}
	v := vault.Open(nb.Layout.Vault())
	files, _ := v.ConvertFiles()
	for _, rel := range files {
		if _, err := v.Convert(rel, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := notebooks.ArchiveHistory(context.Background(), nb.Layout, key); err != nil {
		t.Fatal(err)
	}
	// The notebook has been in use since: a commit in the fresh repository.
	if err := git.CommitAll(context.Background(), nb.Layout.Vault(), "noteroot: alice write acme/q4-plan.md"); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(nb.Layout.HistoryArchive())
	key.Zero()
	return first
}

func hideNamesReq(t *testing.T, srv *Server, password string) *httptest.ResponseRecorder {
	t.Helper()
	return postJSON(t, srv, "/n/work/encryption/hide-names", `{"password":"`+password+`"}`)
}

// #218: a notebook encrypted before the opaque layout converts on request.
func TestHideNamesConvertsAnAlreadyEncryptedNotebook(t *testing.T) {
	srv := encServer(t, map[string]string{
		"acme/q4-plan.md": "# Plan\nlayoffs TOP-SECRET\n",
		"open.md":         "# Open\n",
	})
	first := legacyEncrypted(t, srv)
	nb, _ := srv.reg.Get("work")
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "acme", "q4-plan.md")); err != nil {
		t.Fatalf("precondition: plain names on disk: %v", err)
	}
	if st := encState(t, srv); !st.Enabled || st.NamesHidden {
		t.Fatalf("precondition status = %+v", st)
	}

	rec := hideNamesReq(t, srv, encPW)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("hide-names = %d %s", rec.Code, rec.Body)
	}
	if st := waitJob(t, srv); st.Job == nil || st.Job.State != "done" {
		t.Fatalf("job = %+v", st.Job)
	}
	st := encState(t, srv)
	if !st.Enabled || st.Locked || st.Pending != "" || !st.NamesHidden {
		t.Fatalf("status after = %+v", st)
	}

	assertNoNames(t, srv, "after hiding names")
	if got := get(t, srv, notePath("acme/q4-plan.md"), nil); got.Code != http.StatusOK || !bytes.Contains(got.Body.Bytes(), []byte("TOP-SECRET")) {
		t.Fatalf("read after = %d %s", got.Code, got.Body)
	}
	if got := get(t, srv, "/n/work/search?q=layoffs", nil); got.Code != http.StatusOK || !bytes.Contains(got.Body.Bytes(), []byte("q4-plan")) {
		t.Fatalf("search after = %d %s", got.Code, got.Body)
	}
	// The plaintext-era archive is untouched; the old history, which listed
	// the plain names in its trees, is in a second encrypted archive.
	if after, _ := os.ReadFile(nb.Layout.HistoryArchive()); !bytes.Equal(after, first) {
		t.Fatal("the first history archive was overwritten")
	}
	if b, err := os.ReadFile(nb.Layout.HistoryArchive2()); err != nil || !crypt.IsEncrypted(b) {
		t.Fatalf("second archive: %v", err)
	}
	if s, _ := git.HeadSubject(context.Background(), nb.Layout.Vault()); s != notebooks.HistoryArchive2Marker {
		t.Fatalf("repo subject = %q", s)
	}

	// Doing it twice is refused, and decrypting still restores everything.
	if again := hideNamesReq(t, srv, encPW); again.Code != http.StatusConflict {
		t.Fatalf("second hide-names = %d", again.Code)
	}
	postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`)
	if st := waitJob(t, srv); st.Job == nil || st.Job.State != "done" {
		t.Fatalf("disable: %+v", st.Job)
	}
	if b, err := os.ReadFile(filepath.Join(nb.Layout.Vault(), "acme", "q4-plan.md")); err != nil || !bytes.Contains(b, []byte("TOP-SECRET")) {
		t.Fatalf("decrypted note = %q %v", b, err)
	}
	for _, p := range []string{nb.Layout.HistoryArchive(), nb.Layout.HistoryArchive2()} {
		if b, _ := os.ReadFile(p); crypt.IsEncrypted(b) {
			t.Fatalf("%s still encrypted after decrypt", filepath.Base(p))
		}
	}
}

func TestHideNamesRefusals(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	// Not encrypted.
	if rec := hideNamesReq(t, srv, encPW); rec.Code != http.StatusConflict {
		t.Fatalf("plain notebook = %d", rec.Code)
	}
	legacyEncrypted(t, srv)
	// Wrong password changes nothing.
	if rec := hideNamesReq(t, srv, "not the password"); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong password = %d", rec.Code)
	}
	nb, _ := srv.reg.Get("work")
	if vault.IsOpaque(nb.Layout.Vault()) || nb.Manifest.Encryption.Pending != "" {
		t.Fatal("a refused request changed the notebook")
	}
	if rec := postJSON(t, srv, "/n/work/encryption/hide-names", `{`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body = %d", rec.Code)
	}
	if rec := postJSON(t, srv, "/n/nope/encryption/hide-names", `{"password":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown notebook = %d", rec.Code)
	}
	// An unfinished run must be resumed, not stacked on.
	pending := *nb.Manifest.Encryption
	pending.Pending = notebooks.PendingEncrypt
	if _, err := srv.reg.SetEncryption("work", &pending); err != nil {
		t.Fatal(err)
	}
	if rec := hideNamesReq(t, srv, encPW); rec.Code != http.StatusConflict {
		t.Fatalf("pending run = %d", rec.Code)
	}
}

// An interrupted hide-names is finished by the ordinary resume.
func TestHideNamesResumesThroughResume(t *testing.T) {
	srv := encServer(t, map[string]string{"acme/q4-plan.md": "layoffs TOP-SECRET\n"})
	legacyEncrypted(t, srv)
	nb, _ := srv.reg.Get("work")
	pending := *nb.Manifest.Encryption
	pending.Pending = notebooks.PendingEncrypt
	if _, err := srv.reg.SetEncryption("work", &pending); err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, srv, "/n/work/encryption/resume", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d %s", rec.Code, rec.Body)
	}
	if st := waitJob(t, srv); st.Job == nil || st.Job.State != "done" {
		t.Fatalf("job = %+v", st.Job)
	}
	if !encState(t, srv).NamesHidden {
		t.Fatal("resume did not hide the names")
	}
	assertNoNames(t, srv, "after resume")
}

// A notebook that gets encrypted now has hidden names from the start.
func TestNewEncryptionReportsNamesHidden(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	if st := encState(t, srv); st.NamesHidden {
		t.Fatal("a plain notebook reports hidden names")
	}
	enableEnc(t, srv)
	if st := encState(t, srv); !st.NamesHidden {
		t.Fatalf("status = %+v", st)
	}
}
