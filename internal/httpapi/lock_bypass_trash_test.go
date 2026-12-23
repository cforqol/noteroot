package httpapi

import (
	"net/http"
	"net/url"
	"testing"
)

// A trash entry is destroyed from the place it came from: deleting one, or
// emptying the whole trash, needs the locks of that place open, as restoring does.
func TestLockBypass_trashDeleteAndPurgeRespectTheLocksOfTheOriginalPlace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lock    bypassLock
		trashed string
		// lockFirst: a note lock needs the note to exist, so it is set, opened
		// to trash the note, and closed again
		lockFirst bool
	}{
		{"note lock", bypassLocks[0], "a/secret.md", true},
		{"folder lock", bypassLocks[1], "f/secret.md", false},
		{"deep folder lock", bypassLock{"folder", "f/inner", "folder", "f/inner/deep.md", ""}, "f/inner/deep.md", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newBypassClient(t)
			var name string
			if tc.lockFirst {
				tc.lock.set(t, c)
				if rec := c.unlock(tc.lock.path, bypassPW); rec.Code != http.StatusOK {
					t.Fatal(rec.Code)
				}
				name = c.trashNote(tc.trashed)
				c.cookie = "" // the session ends: the lock is closed again
			} else {
				name = c.trashNote(tc.trashed)
				tc.lock.set(t, c)
			}
			if rec := c.do(http.MethodDelete, "/n/work/trash?name="+url.QueryEscape(name), "", csrfHdr); rec.Code != http.StatusLocked {
				t.Errorf("delete of the entry of %s = %d %s, want 423", tc.trashed, rec.Code, rec.Body)
			}
			if rec := c.do(http.MethodPost, "/n/work/trash/purge?all=1", "", csrfHdr); rec.Code != http.StatusLocked {
				t.Errorf("empty the trash = %d %s, want 423", rec.Code, rec.Body)
			}
			if _, ok := c.trashEntry(name); !ok {
				t.Error("the entry is gone")
			}
			// with the lock open both work
			if rec := c.unlock(tc.lock.path, bypassPW); rec.Code != http.StatusOK {
				t.Fatal(rec.Code)
			}
			if rec := c.do(http.MethodDelete, "/n/work/trash?name="+url.QueryEscape(name), "", csrfHdr); rec.Code != http.StatusOK {
				t.Errorf("delete with the lock open = %d %s", rec.Code, rec.Body)
			}
		})
	}
}
