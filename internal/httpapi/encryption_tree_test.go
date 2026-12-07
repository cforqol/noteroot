package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// A locked notebook lists nothing: the tree answers 423 encryption_locked,
// which is what makes the browser ask for the password.
func TestLockedEncryptedNotebookTreeAnswers423(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	enableEnc(t, srv)
	if rec := get(t, srv, "/n/work/tree", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "a.md") {
		t.Fatalf("unlocked tree = %d %s", rec.Code, rec.Body)
	}
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	rec := get(t, srv, "/n/work/tree", nil)
	if rec.Code != http.StatusLocked || !strings.Contains(rec.Body.String(), "encryption_locked") {
		t.Fatalf("locked tree = %d %s", rec.Code, rec.Body)
	}
}
