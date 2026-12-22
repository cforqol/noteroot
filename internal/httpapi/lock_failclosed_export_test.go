package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"noteroot/internal/vault"
)

// breakLockState removes the state database and blocks its path, so the next
// open of the lock state fails.
func breakLockState(t *testing.T, c *lockClient) {
	t.Helper()
	for _, f := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(bypassNb(c).Layout.StateDB() + f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	blockStateDB(t, bypassNb(c))
}

// SEC-20.1: the comment listing opens the lock state on its own. When that
// second open fails after the guard let the note through, no comment note is
// exported.
func TestLinkedCommentPaths_failsClosedWhenTheLockStateBreaksAfterTheGuard(t *testing.T) {
	c := newCanonClient(t, cmtArchiveFiles())
	nb := bypassNb(c)
	v := vault.Open(nb.Layout.Vault())
	req := func() *http.Request {
		return httptest.NewRequest(http.MethodGet, "/n/work/note/export/archive?path=a/n.md", nil)
	}
	var warm []string
	for i := 0; i < 200 && len(warm) == 0; i++ { // the index may still be building
		warm = c.srv.linkedCommentPaths(req(), nb, v, "a/n.md")
	}
	if len(warm) != 2 {
		t.Fatalf("warm-up comments = %v, want 2", warm)
	}
	breakLockState(t, c)
	if got := c.srv.linkedCommentPaths(req(), nb, v, "a/n.md"); len(got) != 0 {
		t.Fatalf("comments with an unreadable lock state = %v, want none", got)
	}
}

// SEC-20.2: the note import reads the lock state a second time to filter the
// staged notes. An unreadable state there is a refusal, not a nil-pointer
// panic, and no entry is marked as written.
func TestImportableNotes_unreadableLockStateRefusesWithoutPanic(t *testing.T) {
	c := newBypassClient(t)
	breakLockState(t, c)
	staged := []*stagedNote{{path: "top.md", result: 0}}
	results := make([]importEntry, 1)
	r := httptest.NewRequest(http.MethodPost, "/n/work/note/import", nil)
	notes, ok := c.srv.importableNotes(r, "work", staged, results)
	if ok || len(notes) != 0 {
		t.Fatalf("importableNotes = %v, %v, want none and false", notes, ok)
	}
}

// SEC-20.3: a trashed comment is looked up on the lock state's own context, so
// a cancelled request does not hide it when nothing is locked.
func TestTrashedCommentHidden_ignoresACancelledRequestContext(t *testing.T) {
	c := newCanonClient(t, cmtArchiveFiles())
	r := httptest.NewRequest(http.MethodGet, "/trash", nil).WithContext(cancelledCtx())
	if c.srv.trashedCommentHidden(r, bypassNb(c), "a/_comments/"+cmtA+".md") {
		t.Fatal("a comment with no lock is hidden on a cancelled request")
	}
}

// With a readable state the staged notes pass and a locked one is an error
// entry.
func TestImportableNotes_keepsOpenNotesAndMarksLockedOnes(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c) // note lock on a/secret.md
	staged := []*stagedNote{{path: "a/secret.md", result: 0}, {path: "top.md", result: 1}}
	results := make([]importEntry, 2)
	r := httptest.NewRequest(http.MethodPost, "/n/work/note/import", nil)
	notes, ok := c.srv.importableNotes(r, "work", staged, results)
	if !ok || len(notes) != 1 || notes[0].path != "top.md" {
		t.Fatalf("importableNotes = %v, %v", notes, ok)
	}
	if results[0].Status != "error" || results[0].Message != importLockedMessage || results[1].Status != "" {
		t.Fatalf("results = %+v", results)
	}
}
