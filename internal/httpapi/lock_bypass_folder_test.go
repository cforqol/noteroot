package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

// SEC-15: a folder move, delete, rename, trash restore and trash delete that
// covers a lock the session has not opened is refused with 423, whichever way
// the folder is spelled; so is moving into a folder with such a lock.

type folderScenario struct {
	name     string
	lock     bypassLock
	operand  string // the folder the operation is aimed at
	trashed  string // a note put in the trash before the lock is set
	covering bool   // the lock covers the trashed note's place
}

func folderScenarios() []folderScenario {
	return []folderScenario{
		{"note lock inside", bypassLocks[0], "a", "a/open.md", false},
		{"folder lock inside", bypassLock{"folder", "f/inner", "folder", "f/inner/deep.md", ""}, "f", "f/secret.md", false},
		{"folder lock on the folder", bypassLocks[1], "f", "f/secret.md", true},
		{"deep note lock", bypassLock{"note", "f/inner/deep.md", "note", "f/inner/deep.md", ""}, "f", "f/secret.md", false},
		{"notebook lock", bypassLocks[2], "a", "a/open.md", true},
	}
}

func (c *lockClient) trashNote(rel string) string {
	c.t.Helper()
	var note struct{ Sha string }
	if rec := c.do(http.MethodGet, "/n/work/note?path="+url.QueryEscape(rel), "", nil); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &note) != nil {
		c.t.Fatalf("read %s = %d", rel, rec.Code)
	}
	if rec := c.do(http.MethodDelete, "/n/work/note?path="+url.QueryEscape(rel), "", hdrWith(map[string]string{"If-Match": `"` + note.Sha + `"`})); rec.Code != http.StatusOK {
		c.t.Fatalf("trash %s = %d %s", rel, rec.Code, rec.Body)
	}
	rec := c.do(http.MethodGet, "/n/work/trash", "", nil)
	var out struct {
		Entries []struct{ Name, OrigPath string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		c.t.Fatal(err)
	}
	for _, e := range out.Entries {
		if e.OrigPath == rel {
			return e.Name
		}
	}
	c.t.Fatalf("%s is not in the trash: %s", rel, rec.Body)
	return ""
}

func TestLockBypass_folderOperationsRefuseClosedLocksUnderOrInTheTarget(t *testing.T) {
	for _, sc := range folderScenarios() {
		t.Run(sc.name, func(t *testing.T) {
			c := newBypassClient(t)
			name := c.trashNote(sc.trashed)
			sc.lock.set(t, c)
			for _, sp := range spellingsOfDir(sc.operand) {
				q := url.QueryEscape(sp)
				ops := map[string]struct {
					method, target, body string
				}{
					"move-from":      {http.MethodPatch, "/n/work/folder", `{"from":` + jsonStr(sp) + `,"to":"zz"}`},
					"move-into-it":   {http.MethodPatch, "/n/work/folder", `{"from":"g","to":` + jsonStr(sp) + `}`},
					"delete":         {http.MethodDelete, "/n/work/folder?path=" + q, ""},
					"restore-folder": {http.MethodPost, "/n/work/trash/restore-folder?path=" + q, ""},
					"restore-all":    {http.MethodPost, "/n/work/trash/restore-folder?all=1", ""},
					"trash-delete":   {http.MethodDelete, "/n/work/trash/folder?path=" + q, ""},
				}
				for op, r := range ops {
					rec := c.do(r.method, r.target, r.body, csrfHdr)
					if rec.Code != http.StatusLocked {
						t.Errorf("%s %q = %d %.100s, want 423", op, sp, rec.Code, rec.Body)
					}
				}
			}
			c.assertUntouchedExcept(sc.trashed, "zz", "a/moved", "f/moved")
			if _, ok := c.trashEntry(name); !ok {
				t.Errorf("the trashed note %s left the trash", sc.trashed)
			}
			if sc.covering {
				if rec := c.do(http.MethodPost, "/n/work/trash/restore?name="+url.QueryEscape(name), "", csrfHdr); rec.Code != http.StatusLocked {
					t.Errorf("single restore into a locked place = %d, want 423", rec.Code)
				}
			}
		})
	}
}

func (c *lockClient) trashEntry(name string) (string, bool) {
	rec := c.do(http.MethodGet, "/n/work/trash", "", nil)
	if rec.Code == http.StatusLocked {
		return "", true // a notebook lock hides the trash list; the move was refused above
	}
	var out struct {
		Entries []struct{ Name, OrigPath string }
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	for _, e := range out.Entries {
		if e.Name == name {
			return e.OrigPath, true
		}
	}
	return "", false
}

// Moving a folder INTO a locked folder is a write into it; into a folder that only
// holds a note lock it is not (that lock covers the one note).
func TestLockBypass_moveIntoALockedFolder(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[1].set(t, c)
	if rec := c.do(http.MethodPatch, "/n/work/folder", `{"from":"g","to":"f/moved"}`, csrfHdr); rec.Code != http.StatusLocked {
		t.Fatalf("move into a locked folder = %d", rec.Code)
	}
	c.assertUntouched("f/moved")

	c = newBypassClient(t)
	bypassLocks[0].set(t, c)
	if rec := c.do(http.MethodPatch, "/n/work/folder", `{"from":"g","to":"a/moved"}`, csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("move beside a note lock = %d %s", rec.Code, rec.Body)
	}
}

// The refusal does not depend on what the request holds elsewhere: a session on
// another lock opens nothing here.
func TestLockBypass_folderMoveNeedsTheSessionOfEveryLockUnderIt(t *testing.T) {
	c := newBypassClient(t)
	if rec := c.setLock("a/secret.md", "note", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.setLock("f", "folder", "other1"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.unlock("f", "other1"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodPatch, "/n/work/folder", `{"from":"a","to":"b"}`, csrfHdr); rec.Code != http.StatusLocked {
		t.Fatalf("move with a session on another lock = %d, want 423", rec.Code)
	}
	if rec := c.unlock("a/secret.md", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	// every lock under the folder is open now: the user's own move goes through
	if rec := c.do(http.MethodPatch, "/n/work/folder", `{"from":"a","to":"b"}`, csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("move with every lock open = %d %s", rec.Code, rec.Body)
	}
}

// A closed lock elsewhere does not stop folder work that touches none of it.
func TestLockBypass_folderOperationsOutsideTheLocksStillWork(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	bypassLocks[1].set(t, c)
	if rec := c.do(http.MethodPatch, "/n/work/folder", `{"from":"g","to":"h"}`, csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("move = %d %s", rec.Code, rec.Body)
	}
	if rec := c.do(http.MethodDelete, "/n/work/folder?path=h", "", csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if rec := c.do(http.MethodPost, "/n/work/trash/restore-folder?path=h", "", csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body)
	}
	if rec := c.do(http.MethodDelete, "/n/work/trash/folder?path=h", "", csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("trash delete = %d %s", rec.Code, rec.Body)
	}
}

// A note restored from the trash into a locked folder is a write into it.
func TestLockBypass_singleRestoreIntoALockedFolderIsRefusedUntilUnlocked(t *testing.T) {
	c := newBypassClient(t)
	name := c.trashNote("a/open.md")
	if rec := c.setLock("a", "folder", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodPost, "/n/work/trash/restore?name="+url.QueryEscape(name), "", csrfHdr); rec.Code != http.StatusLocked {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body)
	}
	if _, ok := c.vaultFile("a/open.md"); ok {
		t.Error("the note was restored into the locked folder")
	}
	if rec := c.unlock("a", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodPost, "/n/work/trash/restore?name="+url.QueryEscape(name), "", csrfHdr); rec.Code != http.StatusOK {
		t.Fatalf("restore with the session = %d %s", rec.Code, rec.Body)
	}
}

// SEC-17: folder-prefs.
func TestLockBypass_folderPrefsPutChecksTheFolderLock(t *testing.T) {
	for _, l := range bypassLocks {
		t.Run(l.name, func(t *testing.T) {
			c := newBypassClient(t)
			l.set(t, c)
			targets := []string{"f", "f/inner"}
			if l.name == "note" {
				targets = []string{} // a note lock covers no folder
			}
			if l.name == "notebook" {
				targets = append(targets, "g", "a")
			}
			for _, p := range targets {
				for _, sp := range spellingsOfDir(p) {
					body := `{"path":` + jsonStr(sp) + `,"emoji":"X","color":"#aabbcc"}`
					if rec := c.do(http.MethodPut, "/n/work/folder-prefs", body, csrfHdr); rec.Code != http.StatusLocked {
						t.Errorf("PUT %q = %d %.100s, want 423", sp, rec.Code, rec.Body)
					}
				}
			}
			nb, _ := c.srv.reg.Get("work")
			if b, err := os.ReadFile(nb.Layout.FolderPrefs()); err == nil && strings.Contains(string(b), "aabbcc") {
				t.Errorf("a refused PUT was stored: %s", b)
			}
			if l.name != "notebook" {
				if rec := c.do(http.MethodPut, "/n/work/folder-prefs", `{"path":"g","emoji":"G"}`, csrfHdr); rec.Code != http.StatusOK {
					t.Errorf("an unlocked folder = %d", rec.Code)
				}
			}
		})
	}
}

// The prefs list names every folder: the ones inside a locked folder or a locked
// notebook stay out, the locked folder itself stays (the tree shows it too).
func TestLockBypass_folderPrefsListHidesWhatIsBehindALock(t *testing.T) {
	c := newBypassClient(t)
	for _, p := range []string{"f", "f/inner", "g"} {
		if rec := c.do(http.MethodPut, "/n/work/folder-prefs", `{"path":`+jsonStr(p)+`,"emoji":"E"}`, csrfHdr); rec.Code != http.StatusOK {
			t.Fatal(rec.Code, rec.Body)
		}
	}
	list := func() map[string]folderPref {
		var out struct{ Prefs map[string]folderPref }
		c.getJSON("/n/work/folder-prefs", nil, &out)
		return out.Prefs
	}
	if got := list(); len(got) != 3 {
		t.Fatalf("setup prefs = %v", got)
	}
	bypassLocks[1].set(t, c)
	got := list()
	if _, ok := got["f/inner"]; ok {
		t.Errorf("a folder behind the lock is listed: %v", got)
	}
	if _, ok := got["f"]; !ok {
		t.Errorf("the locked folder itself vanished: %v", got)
	}
	if _, ok := got["g"]; !ok {
		t.Errorf("an unlocked folder vanished: %v", got)
	}
	if rec := c.unlock("f", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if got := list(); len(got) != 3 {
		t.Errorf("an opened lock still hides prefs: %v", got)
	}
	bypassLocks[2].set(t, c)
	c.cookie = ""
	if got := list(); len(got) != 0 {
		t.Errorf("a notebook lock leaves prefs: %v", got)
	}
}
