package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/index"
	"noteroot/internal/vault"
)

// A comment sits in DIR/_comments, outside a note-level lock, so the lock of
// the note that links to it is carried over through the index backlinks
// (#363). Comments are not offered on locked notes at all; this is the
// server's second line for a comment that exists anyway (moved, imported,
// written before the lock).

const cmtSecretQuote = "SECRETQUOTEWORD"

func lockedNoteFiles() map[string]string {
	return map[string]string{
		"a/secret.md":                 "---\ntitle: S\n---\nsee [[" + cmtA + "|" + cmtSecretQuote + "]]\n",
		"a/_comments/" + cmtA + ".md": cmtNote(cmtA, cmtSecretQuote),
		"a/open.md":                   "---\ntitle: O\n---\nsee [[" + cmtB + "|plain]]\n",
		"a/_comments/" + cmtB + ".md": cmtNote(cmtB, "plain"),
		"a/_comments/" + cmtC + ".md": cmtNote(cmtC, "orphaned"),
	}
}

func (c *lockClient) commentPaths() []string {
	c.t.Helper()
	rec := c.do(http.MethodGet, "/n/work/comments", "", nil)
	if rec.Code != http.StatusOK {
		c.t.Fatalf("comments %d: %s", rec.Code, rec.Body)
	}
	var out commentsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		c.t.Fatal(err)
	}
	return cmtPaths(out.Comments)
}

func (c *lockClient) has(paths []string, id string) bool {
	for _, p := range paths {
		if strings.HasSuffix(p, id+".md") {
			return true
		}
	}
	return false
}

func (c *lockClient) readAll(path string) (note, raw int) {
	q := url.QueryEscape(path)
	return c.do(http.MethodGet, "/n/work/note?path="+q, "", nil).Code, c.do(http.MethodGet, "/n/work/raw?path="+q, "", nil).Code
}

func (c *lockClient) searchHas(q, want string) bool {
	rec := c.do(http.MethodGet, "/n/work/search?q="+url.QueryEscape(q), "", nil)
	if rec.Code != http.StatusOK {
		c.t.Fatalf("search %d", rec.Code)
	}
	return strings.Contains(rec.Body.String(), want)
}

func TestCommentLock_aNoteLevelLockHidesItsCommentEverywhere(t *testing.T) {
	c := newLockClient(t, lockedNoteFiles())
	cp := "a/_comments/" + cmtA + ".md"
	if n, r := c.readAll(cp); n != http.StatusOK || r != http.StatusOK || !c.searchHas("secret text", cmtA) {
		t.Fatalf("before the lock: note %d raw %d", n, r)
	}
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	if got := c.commentPaths(); c.has(got, cmtA) || !c.has(got, cmtB) || !c.has(got, cmtC) {
		t.Fatalf("list under a note lock = %v", got)
	}
	n, r := c.readAll(cp)
	if n != http.StatusNotFound || r != http.StatusNotFound {
		t.Fatalf("locked comment read: note %d raw %d, want 404 like a missing note", n, r)
	}
	missing, _ := c.readAll("a/_comments/NOSUCH.md")
	if missing != n {
		t.Fatalf("a hidden comment must look like a missing one: %d vs %d", n, missing)
	}
	if c.searchHas("secret text", cmtA) || c.searchHas(cmtSecretQuote, cmtA) {
		t.Fatal("search finds the comment of a locked note")
	}
	// the unrelated comments still work
	if n, r := c.readAll("a/_comments/" + cmtB + ".md"); n != http.StatusOK || r != http.StatusOK {
		t.Fatalf("unlocked comment: %d %d", n, r)
	}
	if !c.searchHas("secret text", cmtB) {
		t.Fatal("search lost an unlocked comment")
	}
	if n, _ := c.readAll("a/_comments/" + cmtC + ".md"); n != http.StatusOK {
		t.Fatalf("an orphan comment is not hidden: %d", n)
	}
}

func TestCommentLock_unlockedSessionSeesItAgainAndRelockHidesIt(t *testing.T) {
	c := newLockClient(t, lockedNoteFiles())
	cp := "a/_comments/" + cmtA + ".md"
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.unlock("a/secret.md", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("unlock = %d", rec.Code)
	}
	if n, r := c.readAll(cp); n != http.StatusOK || r != http.StatusOK {
		t.Fatalf("unlocked-by-session read: %d %d", n, r)
	}
	if !c.has(c.commentPaths(), cmtA) || !c.searchHas(cmtSecretQuote, cmtA) {
		t.Fatal("an unlocked session must see the comment in list and search")
	}
	if rec := c.do(http.MethodPost, "/n/work/contentlock/lock", `{"path":"a/secret.md","kind":"note"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("relock = %d", rec.Code)
	}
	if n, _ := c.readAll(cp); n != http.StatusNotFound || c.has(c.commentPaths(), cmtA) {
		t.Fatalf("after relock the comment must be hidden again: %d", n)
	}
}

func TestCommentLock_aFolderLockOnTheLinkingNoteHidesAMovedComment(t *testing.T) {
	c := newLockClient(t, map[string]string{
		"vault/n.md":                     "x [[" + cmtA + "|" + cmtSecretQuote + "]]\n",
		"free/_comments/" + cmtA + ".md": cmtNote(cmtA, cmtSecretQuote),
	})
	if rec := c.setLock("vault", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if got := c.commentPaths(); len(got) != 0 {
		t.Fatalf("list = %v", got)
	}
	if n, r := c.readAll("free/_comments/" + cmtA + ".md"); n != http.StatusNotFound || r != http.StatusNotFound {
		t.Fatalf("read %d %d", n, r)
	}
	if c.searchHas(cmtSecretQuote, cmtA) {
		t.Fatal("search leaks a comment linked from a locked folder")
	}
}

func TestCommentLock_oneLockedLinkerIsEnoughToHideAComment(t *testing.T) {
	c := newLockClient(t, map[string]string{
		"locked.md":                 "[[" + cmtA + "|q]]\n",
		"free.md":                   "[[" + cmtA + "|q]]\n",
		"_comments/" + cmtA + ".md": cmtNote(cmtA, "q"),
	})
	if rec := c.setLock("locked.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if got := c.commentPaths(); len(got) != 0 {
		t.Fatalf("list = %v", got)
	}
}

func TestCommentLock_guardsFailClosedWithLocksAndStayQuietWithout(t *testing.T) {
	c := newLockClient(t, lockedNoteFiles())
	cp := "a/_comments/" + cmtA + ".md"
	// no lock in the notebook: a broken index must not block the read
	c.srv.idxc.update = func(context.Context, *index.Index, *vault.Vault) error { return errors.New("down") }
	if n, _ := c.readAll(cp); n != http.StatusOK {
		t.Fatalf("no locks, broken index: %d", n)
	}
	// with a lock present a refresh that fails hides every comment
	if rec := c.setLock("a/open.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	for _, id := range []string{cmtA, cmtB} {
		if n, _ := c.readAll("a/_comments/" + id + ".md"); n != http.StatusNotFound {
			t.Fatalf("locked notebook, broken refresh: %d", n)
		}
	}
}

func TestCommentLock_aNoteThatIsNotACommentIsNotChecked(t *testing.T) {
	c := newLockClient(t, lockedNoteFiles())
	if rec := c.setLock("a/open.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if n, _ := c.readAll("a/secret.md"); n != http.StatusOK {
		t.Fatalf("plain note: %d", n)
	}
	if !c.srv.commentGuard(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), "nope", nil, "a/_comments/x.md") {
		t.Fatal("an unknown notebook is left to the other guards")
	}
}

func TestCommentLock_anIndexThatWillNotOpenHidesTheCommentOfALockedNote(t *testing.T) {
	c := newLockClient(t, lockedNoteFiles())
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	nb, _ := c.srv.reg.Get("work")
	c.srv.idxc.drop("work")
	db := nb.Layout.IndexDB()
	if err := os.RemoveAll(db); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(db, 0o700); err != nil {
		t.Fatal(err)
	}
	if n, r := c.readAll("a/_comments/" + cmtA + ".md"); n != http.StatusNotFound || r != http.StatusNotFound {
		t.Fatalf("index unavailable must fail closed: %d %d", n, r)
	}
}

func TestCommentLock_anUnreadableIndexHidesAComment(t *testing.T) {
	x, _, err := index.Open(context.Background(), filepath.Join(t.TempDir(), "i.db"), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	if !commentHidden(context.Background(), nil, nil, x, "a/_comments/"+cmtA+".md") {
		t.Fatal("a failed backlink read must hide the comment")
	}
	if commentHidden(context.Background(), nil, nil, x, "a/plain.md") {
		t.Fatal("a plain note is never hidden by this rule")
	}
}

func TestCommentLock_exportLeavesOutACommentAnotherLockedNoteLinksTo(t *testing.T) {
	c := newLockClient(t, map[string]string{
		"free.md":                   "[[" + cmtA + "|q]]\n",
		"locked.md":                 "[[" + cmtA + "|q]]\n",
		"_comments/" + cmtA + ".md": cmtNote(cmtA, cmtSecretQuote),
	})
	if code, a := exportNote(t, c.srv, "free.md"); code != http.StatusOK || len(tarMembers(t, a)) != 2 {
		t.Fatalf("before the lock: %d %v", code, sortedKeys(tarMembers(t, a)))
	}
	if rec := c.setLock("locked.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	code, a := exportNote(t, c.srv, "free.md")
	if code != http.StatusOK {
		t.Fatalf("export = %d", code)
	}
	if got := sortedKeys(tarMembers(t, a)); len(got) != 1 || got[0] != "free.md" {
		t.Fatalf("members = %v", got)
	}
}
