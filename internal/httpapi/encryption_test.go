package httpapi

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

const encPW = "correct horse battery"

func fastKDF() (crypt.Params, error) {
	p, err := crypt.NewParams()
	p.Time, p.MemoryKiB, p.Threads = 1, 8, 1
	return p, err
}

func encServer(t *testing.T, files map[string]string) *Server {
	t.Helper()
	reg := notesFixture(t, files)
	srv := newTestServer(t, config.AuthNone, reg)
	srv.encParams = fastKDF
	nb, _ := reg.Get("work")
	t.Cleanup(func() {
		srv.encWG.Wait()
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	return srv
}

func postJSON(t *testing.T, srv *Server, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

type encStatus struct {
	Enabled     bool   `json:"enabled"`
	Locked      bool   `json:"locked"`
	Pending     string `json:"pending"`
	NamesHidden bool   `json:"namesHidden"`
	Job         *struct {
		State     string `json:"state"`
		Direction string `json:"direction"`
		Done      int    `json:"done"`
		Total     int    `json:"total"`
		Error     string `json:"error"`
		Paused    bool   `json:"paused"`
	} `json:"job"`
}

func encState(t *testing.T, srv *Server) encStatus {
	t.Helper()
	var st encStatus
	decodeJSON(t, get(t, srv, "/n/work/encryption", nil), &st)
	return st
}

func waitJob(t *testing.T, srv *Server) encStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := encState(t, srv)
		if st.Job == nil || st.Job.State != "running" {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("conversion did not finish")
	return encStatus{}
}

func rawNote(t *testing.T, srv *Server, rel string) []byte {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	// An encrypted notebook stores the note under its id (ADR 0006).
	if root := nb.Layout.Vault(); vault.IsOpaque(root) {
		if key := crypt.Keys.Lookup(root).Key; key != nil {
			if idx, err := vault.OpenNames(root, *key); err == nil {
				if id, ok := idx.Lookup(rel); ok {
					rel = vault.FileFor(id)
				}
			}
		}
	}
	b, err := os.ReadFile(filepath.Join(nb.Layout.Vault(), rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func enableEnc(t *testing.T, srv *Server) {
	t.Helper()
	rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	if st := waitJob(t, srv); st.Job == nil || st.Job.State != "done" {
		t.Fatalf("job: %+v", st.Job)
	}
}

func TestEncryption_statusPlain(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	if st := encState(t, srv); st.Enabled || st.Locked || st.Job != nil {
		t.Fatalf("%+v", st)
	}
}

func TestEncryption_enableEncryptsFilesAndKeepsNotesReadable(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET", "d/b.md": "beta TOP-SECRET"})
	enableEnc(t, srv)

	st := encState(t, srv)
	if !st.Enabled || st.Locked || st.Pending != "" || st.Job.Done != st.Job.Total {
		t.Fatalf("%+v job %+v", st, st.Job)
	}
	for _, rel := range []string{"a.md", "d/b.md"} {
		raw := rawNote(t, srv, rel)
		if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("TOP-SECRET")) {
			t.Fatalf("%s not encrypted on disk", rel)
		}
	}
	rec := get(t, srv, notePath("a.md"), nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "alpha TOP-SECRET") {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	// A new write is stored encrypted too.
	etag := rec.Header().Get("ETag")
	req := httptest.NewRequest(http.MethodPut, putNotePath("a.md"), strings.NewReader("changed TOP-SECRET"))
	req.Header.Set("If-Match", etag)
	w := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK && w.Code != http.StatusNoContent {
		t.Fatalf("write: %d %s", w.Code, w.Body)
	}
	if raw := rawNote(t, srv, "a.md"); bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("new write is plaintext")
	}
	// Manifest holds no password or key.
	nb, _ := srv.reg.Get("work")
	mf, _ := os.ReadFile(nb.Layout.Manifest())
	if bytes.Contains(mf, []byte(encPW)) || !bytes.Contains(mf, []byte("[encryption]")) {
		t.Fatalf("manifest: %s", mf)
	}
}

func TestEncryption_enableValidation(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"bad json":       {"{", http.StatusBadRequest},
		"missing":        {`{}`, http.StatusBadRequest},
		"short password": {`{"password":"short"}`, http.StatusBadRequest},
	} {
		if rec := postJSON(t, srv, "/n/work/encryption/enable", tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if encState(t, srv).Enabled {
		t.Fatal("failed enable must not enable")
	}
	if rec := postJSON(t, srv, "/n/nope/encryption/enable", `{"password":"`+encPW+`"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown notebook: %d", rec.Code)
	}
	enableEnc(t, srv)
	if rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`); rec.Code != http.StatusConflict {
		t.Fatalf("double enable: %d", rec.Code)
	}
}

func TestEncryption_lockUnlockAndWrongPassword(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	enableEnc(t, srv)

	if rec := postJSON(t, srv, "/n/work/encryption/lock", ``); rec.Code != http.StatusOK {
		t.Fatalf("lock: %d", rec.Code)
	}
	if st := encState(t, srv); !st.Enabled || !st.Locked {
		t.Fatalf("%+v", st)
	}
	rec := get(t, srv, notePath("a.md"), nil)
	if rec.Code != http.StatusLocked || strings.Contains(rec.Body.String(), "TOP-SECRET") || strings.Contains(rec.Body.String(), "crypt:") ||
		!strings.Contains(rec.Body.String(), `"code":"encryption_locked"`) {
		t.Fatalf("locked read: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest(http.MethodPut, putNotePath("new.md"), strings.NewReader("x"))
	w := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusLocked {
		t.Fatalf("locked write: %d %s", w.Code, w.Body)
	}

	if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"wrong password!"}`); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "wrong password") {
		t.Fatalf("wrong pw: %d %s", rec.Code, rec.Body)
	}
	if !encState(t, srv).Locked {
		t.Fatal("wrong password unlocked the notebook")
	}
	if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("unlock: %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, srv, notePath("a.md"), nil); rec.Code != http.StatusOK {
		t.Fatalf("read after unlock: %d", rec.Code)
	}
	// Unlock of a plain notebook, and bad bodies.
	if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json: %d", rec.Code)
	}
}

func TestEncryption_unlockPlainNotebookConflicts(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`); rec.Code != http.StatusConflict {
		t.Fatalf("%d", rec.Code)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/lock", ``); rec.Code != http.StatusConflict {
		t.Fatalf("lock plain: %d", rec.Code)
	}
}

func TestEncryption_estimateAndDisable(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET", "b.md": "beta"})
	enableEnc(t, srv)

	var est notebooks.Estimate
	decodeJSON(t, get(t, srv, "/n/work/encryption/estimate", nil), &est)
	if est.NoteFiles != 2 || est.NotesBytes != int64(len("alpha TOP-SECRET")+len("beta")) || est.EstimatedSeconds < 1 {
		t.Fatalf("%+v", est)
	}

	for name, body := range map[string]string{
		"no confirm":     `{"password":"` + encPW + `"}`,
		"bad json":       `{`,
		"empty password": `{"confirm":true}`,
	} {
		if rec := postJSON(t, srv, "/n/work/encryption/disable", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := postJSON(t, srv, "/n/work/encryption/disable", `{"password":"wrong password!","confirm":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong pw: %d", rec.Code)
	}
	if !encState(t, srv).Enabled {
		t.Fatal("wrong password disabled encryption")
	}
	if rec := postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`); rec.Code != http.StatusAccepted {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body)
	}
	st := waitJob(t, srv)
	if st.Enabled || st.Job.State != "done" || st.Job.Direction != "decrypt" {
		t.Fatalf("%+v job %+v", st, st.Job)
	}
	if raw := rawNote(t, srv, "a.md"); string(raw) != "alpha TOP-SECRET" {
		t.Fatalf("not decrypted: %q", raw)
	}
	nb, _ := srv.reg.Get("work")
	if nb.Manifest.Encrypted() {
		t.Fatal("manifest still encrypted")
	}
	if rec := get(t, srv, notePath("a.md"), nil); rec.Code != http.StatusOK {
		t.Fatalf("read after disable: %d", rec.Code)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`); rec.Code != http.StatusConflict {
		t.Fatalf("disable plain: %d", rec.Code)
	}
}

func TestEncryption_writesBlockedWhileConverting(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	srv.enc.markRunning("work")
	t.Cleanup(func() { srv.enc.clear("work") })

	req := httptest.NewRequest(http.MethodPut, putNotePath("a.md"), strings.NewReader("y"))
	w := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusLocked || w.Header().Get("Retry-After") == "" {
		t.Fatalf("write during conversion: %d %v", w.Code, w.Header())
	}
	// bearer-API route is guarded too (same path rule).
	req = httptest.NewRequest(http.MethodPut, "/api/v1/n/work/note?path=a.md", strings.NewReader("y"))
	w = httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusLocked {
		t.Fatalf("api write during conversion: %d", w.Code)
	}
	// Reads and other notebooks are unaffected; encryption endpoints stay reachable.
	if rec := get(t, srv, notePath("a.md"), nil); rec.Code != http.StatusOK {
		t.Fatalf("read during conversion: %d", rec.Code)
	}
	if rec := get(t, srv, "/n/work/encryption", nil); rec.Code != http.StatusOK {
		t.Fatalf("status during conversion: %d", rec.Code)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`); rec.Code != http.StatusConflict {
		t.Fatalf("concurrent enable: %d", rec.Code)
	}
}

func TestEncryption_resumeAfterRestart(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})

	// Simulate a crash mid-encryption: manifest says pending, key is gone.
	p, _ := fastKDF()
	k, p, _ := crypt.Setup([]byte(encPW), p)
	k.Zero()
	e := notebooks.NewEncryption(p)
	e.Pending = notebooks.PendingEncrypt
	if _, err := srv.reg.SetEncryption("work", e); err != nil {
		t.Fatal(err)
	}
	st := encState(t, srv)
	if !st.Enabled || !st.Locked || st.Pending != "encrypt" {
		t.Fatalf("%+v", st)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/resume", `{"password":"wrong password!"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("resume wrong pw: %d", rec.Code)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/resume", `{"password":"`+encPW+`"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	st = waitJob(t, srv)
	if st.Pending != "" || st.Job.State != "done" {
		t.Fatalf("%+v job %+v", st, st.Job)
	}
	if raw := rawNote(t, srv, "a.md"); !crypt.IsEncrypted(raw) {
		t.Fatal("resume did not finish encrypting")
	}
	if rec := postJSON(t, srv, "/n/work/encryption/resume", `{"password":"`+encPW+`"}`); rec.Code != http.StatusConflict {
		t.Fatalf("resume with nothing pending: %d", rec.Code)
	}
}

func TestEncryption_failedJobIsReportedAndRetryable(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha", "b.md": "beta"})
	nb, _ := srv.reg.Get("work")
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not apply to root")
	}
	// An unreadable file makes conversion fail part-way.
	bad := filepath.Join(nb.Layout.Vault(), "b.md")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	st := waitJob(t, srv)
	if st.Job == nil || st.Job.State != "failed" || st.Job.Error == "" {
		t.Fatalf("%+v", st.Job)
	}
	if strings.Contains(st.Job.Error, nb.Layout.Root()) {
		t.Fatalf("error leaks absolute path: %s", st.Job.Error)
	}
	if st.Pending != "encrypt" || !st.Enabled {
		t.Fatalf("failed run must stay pending: %+v", st)
	}
	// Fix the problem and retry.
	if err := os.Chmod(bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/resume", `{"password":"`+encPW+`"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
	if st := waitJob(t, srv); st.Job.State != "done" || st.Pending != "" {
		t.Fatalf("%+v %+v", st, st.Job)
	}
}

type syncBuf struct {
	bytes.Buffer
}

func TestEncryption_loggingAndRedaction(t *testing.T) {
	var buf syncBuf
	reg := notesFixture(t, map[string]string{"a.md": "x"})
	cfg := config.Config{DataDir: t.TempDir(), ListenAddr: ":0", LogLevel: "debug", AuthMode: config.AuthNone}
	srv := New(cfg, slog.New(slog.NewJSONHandler(io.Writer(&encLogWriter{w: &buf}), &slog.HandlerOptions{Level: slog.LevelDebug})), reg)
	stopBackgroundOnCleanup(t, srv)
	srv.encParams = fastKDF
	nb, _ := reg.Get("work")
	t.Cleanup(func() {
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})

	enableEnc(t, srv)
	postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"wrong password!"}`)
	postJSON(t, srv, "/n/work/encryption/lock", ``)

	encLogMu.Lock()
	out := buf.String()
	encLogMu.Unlock()
	for _, want := range []string{"encryption enable started", "encryption conversion finished", "encryption unlock rejected", "notebook locked"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
	for _, secret := range []string{encPW, "wrong password!"} {
		if strings.Contains(out, secret) {
			t.Errorf("log leaks secret %q", secret)
		}
	}
}

var encLogMu sync.Mutex

type encLogWriter struct{ w io.Writer }

func (l *encLogWriter) Write(p []byte) (int, error) {
	encLogMu.Lock()
	defer encLogMu.Unlock()
	return l.w.Write(p)
}

func TestEncryption_lockedNotebookBlocksEveryWriteRouteAndSearch(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	enableEnc(t, srv)
	postJSON(t, srv, "/n/work/encryption/lock", ``)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/n/work/note?path=a.md"},
		{http.MethodDelete, "/n/work/note?path=a.md"},
		{http.MethodPost, "/n/work/resources/gc"},
		{http.MethodDelete, "/n/work/resources/" + strings.Repeat("a", 64)},
		{http.MethodPost, "/n/work/resources"},
		{http.MethodPut, "/api/v1/n/work/note?path=a.md"},
		{http.MethodPost, "/n/work/trash/purge?all=1"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("x"))
		w := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(w, req)
		if w.Code != http.StatusLocked {
			t.Errorf("%s %s while locked: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	// Search must not answer from the index while locked.
	if rec := get(t, srv, "/n/work/search?q=alpha", nil); rec.Code != http.StatusLocked || strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatalf("search while locked: %d %s", rec.Code, rec.Body)
	}
	// The unlock endpoint itself stays reachable.
	if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("unlock: %d", rec.Code)
	}
}

func TestEncryption_diffRefusedForEncryptedNotebook(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	h := strings.Repeat("a", 40)
	rec := get(t, srv, "/n/work/note/diff?path=a.md&from="+h+"&to="+h, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestEncryption_unlockThrottle(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	for i := 0; i < maxUnlockFailures; i++ {
		if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"wrong password!"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("throttle: %d %v", rec.Code, rec.Header())
	}
	// The window slides: a minute later the right password works again.
	now := time.Now()
	srv.enc.now = func() time.Time { return now.Add(2 * unlockWindow) }
	if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("after window: %d %s", rec.Code, rec.Body)
	}
}

// The limit must hold for requests in flight together: each one checks the
// count before any of them has recorded its failure otherwise.
func TestEncryption_unlockThrottleHoldsUnderConcurrency(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	const n = 40
	var wg sync.WaitGroup
	var mu sync.Mutex
	wrong := 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"wrong password!"}`); rec.Code == http.StatusForbidden {
				mu.Lock()
				wrong++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wrong > maxUnlockFailures {
		t.Fatalf("%d passwords were tried, limit is %d", wrong, maxUnlockFailures)
	}
}

func TestPublicConvertError(t *testing.T) {
	ce := func(err error) error { return &notebooks.ConvertError{Path: "vault/a.md", Err: err} }
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ce(crypt.ErrDecrypt), "stopped at vault/a.md: authentication failed (file is corrupt or was changed)"},
		{ce(crypt.ErrLocked), "stopped at vault/a.md: notebook is locked"},
		{ce(os.ErrNotExist), "stopped at vault/a.md: file is missing"},
		{ce(&os.PathError{Op: "open", Path: "/secret/abs/path", Err: os.ErrPermission}), "stopped at vault/a.md: i/o error"},
		{context.Canceled, "interrupted by shutdown; resume to continue"},
		{io.ErrUnexpectedEOF, "i/o error"},
	} {
		got := publicConvertError(tc.err)
		if got != tc.want || strings.Contains(got, "/secret") {
			t.Errorf("%v: got %q want %q", tc.err, got, tc.want)
		}
	}
}

func TestNotebookRoute(t *testing.T) {
	for p, want := range map[string][3]string{
		"/n/work/note":            {"work", "note", "1"},
		"/n/work/encryption/lock": {"work", "encryption/lock", "1"},
		"/api/v1/n/work/note":     {"work", "note", "1"},
		"/hooks/work/x":           {"work", "x", "1"},
		"/n/work":                 {"work", "", "1"},
		"/healthz":                {"", "", ""},
		"/api/v1/notebooks":       {"", "", ""},
		"/n/":                     {"", "", ""},
	} {
		slug, rest, ok := notebookRoute(p)
		got := [3]string{slug, rest, map[bool]string{true: "1"}[ok]}
		if got != want {
			t.Errorf("%s: got %v want %v", p, got, want)
		}
	}
}

func TestEncryption_shutdownInterruptsAndResumes(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	srv.encCancel() // as Shutdown does
	rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d", rec.Code)
	}
	srv.encWG.Wait()
	st := encState(t, srv)
	if st.Job.State != "failed" || !strings.Contains(st.Job.Error, "resume") || st.Pending != "encrypt" {
		t.Fatalf("%+v %+v", st, st.Job)
	}
}

func TestEncryption_attachmentsEndToEnd(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	nb, _ := srv.reg.Get("work")

	// An attachment uploaded before encryption is converted by enable.
	before := []byte("BEFORE-ATTACHMENT-SECRET")
	rec := postResource(t, srv, "work", "before.txt", "text/plain", before)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var up struct{ Sha string }
	decodeJSON(t, rec, &up)
	blob := filepath.Join(nb.Layout.Resources(), up.Sha[:2], up.Sha)
	if raw, _ := os.ReadFile(blob); !bytes.Equal(raw, before) {
		t.Fatal("precondition: blob should start as plaintext")
	}

	enableEnc(t, srv)
	if raw, _ := os.ReadFile(blob); !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("ATTACHMENT-SECRET")) {
		t.Fatal("existing attachment not encrypted by enable")
	}
	if rec := get(t, srv, "/n/work/resources/"+up.Sha, nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), before) {
		t.Fatalf("download decrypts: %d %q", rec.Code, rec.Body.Bytes())
	}

	// A new upload while encrypted lands as ciphertext; sha is of plaintext.
	after := bytes.Repeat([]byte("AFTER-ATTACHMENT-SECRET "), 9000) // multi-chunk
	rec = postResource(t, srv, "work", "after.txt", "text/plain", after)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload 2: %d %s", rec.Code, rec.Body)
	}
	var up2 struct {
		Sha  string
		Size int64
	}
	decodeJSON(t, rec, &up2)
	if up2.Size != int64(len(after)) {
		t.Fatalf("size must be plaintext size: %d", up2.Size)
	}
	if raw, _ := os.ReadFile(filepath.Join(nb.Layout.Resources(), up2.Sha[:2], up2.Sha)); !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("AFTER-ATTACHMENT")) {
		t.Fatal("new attachment stored as plaintext")
	}
	if rec := get(t, srv, "/n/work/resources/"+up2.Sha, nil); !bytes.Equal(rec.Body.Bytes(), after) {
		t.Fatal("new attachment round trip mismatch")
	}

	// Locked: neither download nor upload.
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	if rec := get(t, srv, "/n/work/resources/"+up2.Sha, nil); rec.Code == http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte("AFTER-ATTACHMENT")) {
		t.Fatalf("locked download: %d", rec.Code)
	}
	if rec := postResource(t, srv, "work", "c.txt", "text/plain", []byte("zzz")); rec.Code != http.StatusLocked {
		t.Fatalf("locked upload: %d", rec.Code)
	}

	// Decrypt everything back.
	postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`)
	postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`)
	waitJob(t, srv)
	if raw, _ := os.ReadFile(blob); !bytes.Equal(raw, before) {
		t.Fatal("attachment not restored to plaintext")
	}
}

// An unlocked encrypted notebook's plaintext must not stay in the browser's
// Cache Storage (#324): every read carries the offline deny header; a plain
// notebook's reads do not.
func TestEncryption_readsDenyOfflineCache(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "# a\n"})
	get := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec
	}
	for _, target := range []string{"/n/work/note?path=a.md", "/n/work/tree"} {
		if rec := get(target); rec.Code != http.StatusOK || rec.Header().Get("X-Noteroot-Offline-Cache") != "" {
			t.Fatalf("plain %s: %d, header %q", target, rec.Code, rec.Header().Get("X-Noteroot-Offline-Cache"))
		}
	}
	enableEnc(t, srv)
	for _, target := range []string{"/n/work/note?path=a.md", "/n/work/raw?path=a.md", "/n/work/tree", "/n/work/resources", "/n/work/tags", "/n/work/search?q=a"} {
		if rec := get(target); rec.Header().Get("X-Noteroot-Offline-Cache") != "deny" {
			t.Fatalf("encrypted %s: %d, header %q; want deny", target, rec.Code, rec.Header().Get("X-Noteroot-Offline-Cache"))
		}
	}
}
