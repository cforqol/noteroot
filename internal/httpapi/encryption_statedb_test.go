package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"noteroot/internal/state"
)

const stateMarker = "q4-layoffs-plan"

// stateDBBytes is everything state.db (with its WAL) holds on disk.
func stateDBBytes(t *testing.T, srv *Server) []byte {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	p := nb.Layout.StateDB()
	if db, _, err := state.OpenFor(context.Background(), p, nb.Layout.Vault()); err == nil {
		_, _ = db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		_ = db.Close()
	}
	var all []byte
	for _, f := range []string{p, p + "-wal"} {
		if b, err := os.ReadFile(f); err == nil {
			all = append(all, b...)
		}
	}
	return all
}

// #212: enabling encryption seals the names state.db holds, content locks
// keep working throughout, and decrypting restores them.
func TestEncryptionSealsStateDBNames(t *testing.T) {
	c := &lockClient{t: t, srv: encServer(t, map[string]string{
		stateMarker + "/plan.md": "---\nid: 01ARZ3NDEKTSV4RRFFQ69G5FA1\n---\nbody\n",
		"open.md":                "x\n",
	})}
	srv := c.srv
	if rec := c.setLock(stateMarker+"/", "folder", "pw1234"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d: %s", rec.Code, rec.Body)
	}
	if rec := postResource(t, srv, "work", stateMarker+".pdf", "application/pdf", []byte("%PDF")); rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body)
	}
	if !bytes.Contains(stateDBBytes(t, srv), []byte(stateMarker)) {
		t.Fatal("precondition: a plain notebook's state.db names things")
	}

	enableEnc(t, srv)

	if bytes.Contains(stateDBBytes(t, srv), []byte(stateMarker)) {
		t.Fatal("state.db still names a folder or file after enabling encryption")
	}
	// The content lock still applies, and still opens with its password.
	if rec := c.note(stateMarker + "/plan.md"); rec.Code != http.StatusLocked {
		t.Fatalf("locked folder note = %d, want 423", rec.Code)
	}
	if rec := c.unlock(stateMarker+"/", "pw1234"); rec.Code != http.StatusOK {
		t.Fatalf("unlock = %d: %s", rec.Code, rec.Body)
	}
	if rec := c.note(stateMarker + "/plan.md"); rec.Code != http.StatusOK {
		t.Fatalf("unlocked note = %d: %s", rec.Code, rec.Body)
	}
	// New rows are sealed as they are written.
	if rec := postResource(t, srv, "work", stateMarker+"-2.pdf", "application/pdf", []byte("%PDF2")); rec.Code != http.StatusCreated {
		t.Fatalf("upload after enable = %d: %s", rec.Code, rec.Body)
	}
	if rec := c.do(http.MethodPut, "/n/work/note?path="+url.QueryEscape(stateMarker+"/new.md"), "# n\n", nil); rec.Code >= 300 {
		t.Fatalf("write after enable = %d: %s", rec.Code, rec.Body)
	}
	if bytes.Contains(stateDBBytes(t, srv), []byte(stateMarker)) {
		t.Fatal("a row written after enabling is not sealed")
	}

	// Locking the notebook answers 423, not a server error.
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	rec := c.do(http.MethodGet, "/n/work/contentlock", "", nil)
	if rec.Code >= 500 {
		t.Fatalf("content lock status of a locked notebook = %d: %s", rec.Code, rec.Body)
	}

	// Decrypt: names come back, the lock is still the same lock.
	postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`)
	postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`)
	if st := waitJob(t, srv); st.Job == nil || st.Job.State != "done" {
		t.Fatalf("disable: %+v", st.Job)
	}
	if strings.Contains(string(stateDBBytes(t, srv)), "nrn1:") {
		t.Fatal("sealed names left in state.db after decrypt")
	}
	c.cookie = ""
	if rec := c.note(stateMarker + "/plan.md"); rec.Code != http.StatusLocked {
		t.Fatalf("lock lost across decrypt: %d", rec.Code)
	}
	if rec := c.unlock(stateMarker+"/", "pw1234"); rec.Code != http.StatusOK {
		t.Fatalf("unlock after decrypt = %d", rec.Code)
	}
}
