package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/git"
	"noteroot/internal/notebooks"
)

// Round 2 of #363: the comment lock carry-over (commentGuard, commentHidden)
// must hold on every route that returns the content or the title of a comment
// note, not only on note, raw, list and search.

const (
	cmtD = "01ARZ3NDEKTSV4RRFFQ69G5FAV0D" // tagged, near-duplicate body
	cmtE = "01ARZ3NDEKTSV4RRFFQ69G5FAV0E" // holds a blob sha and an archived bookmark
)

var readersSha = strings.Repeat("ab", 32)

func readersFiles() map[string]string {
	e := "---\nid: " + cmtE + "\ntitle: \"Comment: E\"\ntype: comment\n---\n\nsee " + readersSha +
		" and https://bk.example/p ([archived](https://arch.example/p))\n"
	d := "---\nid: " + cmtD + "\ntitle: \"Comment: D\"\ntype: comment\ntags: [ctag]\n---\n" + dupBody(1, 150)
	return map[string]string{
		"a/secret.md":                 "---\ntitle: S\n---\nsee [[" + cmtA + "|" + cmtSecretQuote + "]] [[" + cmtD + "|d]] [[" + cmtE + "|e]]\n",
		"a/free.md":                   "---\ntitle: F\n---\nsee [[" + cmtA + "|shared]]\n",
		"a/dup.md":                    "---\ntitle: Dup\n---\n" + dupBody(1, 150, 10),
		"a/open.md":                   "---\ntitle: O\n---\nsee [[" + cmtB + "|plain]]\n",
		"a/_comments/" + cmtA + ".md": cmtNote(cmtA, cmtSecretQuote),
		"a/_comments/" + cmtB + ".md": cmtNote(cmtB, "plain"),
		"a/_comments/" + cmtD + ".md": d,
		"a/_comments/" + cmtE + ".md": e,
	}
}

func (c *lockClient) lockSecret() {
	c.t.Helper()
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		c.t.Fatalf("set lock = %d", rec.Code)
	}
}

// commentHistory gives the fixture vault two commits that touch comment A and
// returns their hashes, newest first.
func commentHistory(t *testing.T, c *lockClient) (newer, older string) {
	t.Helper()
	dir := vaultWithHistory(t, c.srv)
	p := filepath.Join(dir, "a", "_comments", cmtA+".md")
	if err := os.WriteFile(p, []byte(cmtNote(cmtA, cmtSecretQuote)+"edited line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := git.CommitAll(context.Background(), dir, "c2"); err != nil {
		t.Fatal(err)
	}
	commits, _, err := git.LogFile(context.Background(), dir, "a/_comments/"+cmtA+".md", 10, "")
	if err != nil || len(commits) != 2 {
		t.Fatalf("log = %v %v", commits, err)
	}
	return commits[0].Hash, commits[1].Hash
}

func TestCommentLock_historyDiffAndSingleNoteExportsHideTheCommentOfALockedNote(t *testing.T) {
	c := newLockClient(t, readersFiles())
	newer, older := commentHistory(t, c)
	routes := func(id string) map[string]string {
		q := url.QueryEscape("a/_comments/" + id + ".md")
		return map[string]string{
			"history":        "/n/work/note/history?path=" + q,
			"diff":           "/n/work/note/diff?path=" + q + "&from=" + older + "&to=" + newer,
			"export html":    "/n/work/note/export?path=" + q,
			"export archive": "/n/work/note/export/archive?path=" + q,
		}
	}
	for name, target := range routes(cmtA) {
		if rec := c.do(http.MethodGet, target, "", nil); rec.Code != http.StatusOK {
			t.Fatalf("%s before the lock = %d %s", name, rec.Code, rec.Body)
		}
	}
	c.lockSecret()
	for name, target := range routes(cmtA) {
		rec := c.do(http.MethodGet, target, "", nil)
		if rec.Code != http.StatusNotFound || strings.Contains(plainText(rec.Body.Bytes()), cmtSecretQuote) {
			t.Errorf("%s after the lock = %d, want a bare 404", name, rec.Code)
		}
	}
	// a comment of an unlocked note is not over-hidden (the export routes have no git needs)
	if rec := c.do(http.MethodGet, routes(cmtB)["history"], "", nil); rec.Code != http.StatusOK {
		t.Errorf("history of an unrelated comment = %d", rec.Code)
	}
	if rec := c.do(http.MethodGet, routes(cmtB)["export archive"], "", nil); rec.Code != http.StatusOK {
		t.Errorf("export of an unrelated comment = %d", rec.Code)
	}
	// a session that opened the lock reads it again
	if rec := c.unlock("a/secret.md", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("unlock = %d", rec.Code)
	}
	for name, target := range routes(cmtA) {
		if rec := c.do(http.MethodGet, target, "", nil); rec.Code != http.StatusOK {
			t.Errorf("%s after unlock = %d", name, rec.Code)
		}
	}
}

func TestCommentLock_bulkExportsLeaveOutTheCommentOfALockedNote(t *testing.T) {
	c := newLockClient(t, readersFiles())
	cp := "a/_comments/" + cmtA + ".md"
	hp := strings.TrimSuffix(cp, ".md") + ".html"
	jobMembers := func() map[string][]byte {
		rec := c.do(http.MethodPost, "/n/work/export/jobs", "", nil)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("job = %d", rec.Code)
		}
		var created map[string]any
		decodeJSON(t, rec, &created)
		id, _ := created["id"].(string)
		waitExportJobDone(t, c.srv, "work", id)
		return tarMembers(t, c.do(http.MethodGet, "/n/work/export/jobs/"+id+"/download", "", nil).Body.Bytes())
	}
	members := map[string]func() map[string][]byte{
		"selection": func() map[string][]byte {
			return zipMembers(t, c.do(http.MethodGet, "/n/work/export/selection?path=a", "", nil).Body.Bytes())
		},
		"notebook tar": func() map[string][]byte {
			return tarMembers(t, c.do(http.MethodGet, "/n/work/export?include_history=false", "", nil).Body.Bytes())
		},
		"notebook html zip": func() map[string][]byte {
			return zipMembers(t, c.do(http.MethodGet, "/n/work/export/html", "", nil).Body.Bytes())
		},
		"export job": jobMembers,
	}
	has := func(m map[string][]byte) (comment, other bool) {
		for name := range m {
			if name == cp || name == hp {
				comment = true
			}
			if name == "a/free.md" || name == "a/free.html" {
				other = true
			}
		}
		return
	}
	for name, get := range members {
		if comment, other := has(get()); !comment || !other {
			t.Fatalf("%s before the lock: comment %v, note %v", name, comment, other)
		}
	}
	c.lockSecret()
	for name, get := range members {
		m := get()
		if comment, other := has(m); comment || !other {
			t.Errorf("%s after the lock: comment %v (want false), note %v (want true)", name, comment, other)
		}
		for member, body := range m {
			if strings.Contains(string(body), cmtSecretQuote) && !strings.HasPrefix(member, "a/secret") {
				t.Errorf("%s: %s carries the quote of the locked note's comment", name, member)
			}
		}
	}
}

func TestCommentLock_listingRoutesLeaveOutTheCommentOfALockedNote(t *testing.T) {
	c := newLockClient(t, readersFiles())
	cp := "a/_comments/" + cmtA + ".md"
	ep := "a/_comments/" + cmtE + ".md"
	dp := "a/_comments/" + cmtD + ".md"
	type probe struct{ target, want string }
	probes := map[string]probe{
		"note outgoing panel": {"/n/work/note?path=a/free.md", cp},
		"tags":                {"/n/work/tags", dp},
		"duplicates":          {"/n/work/duplicates", dp},
		"resource refs":       {"/n/work/resources/" + readersSha + "/refs", ep},
		"karakeep bookmarks":  {"/n/work/integrations/karakeep/bookmarks", ep},
	}
	get := func(target string) string {
		deadline := time.Now().Add(10 * time.Second)
		for {
			rec := c.do(http.MethodGet, target, "", nil)
			if rec.Code == http.StatusAccepted && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d %s", target, rec.Code, rec.Body)
			}
			return rec.Body.String()
		}
	}
	for name, p := range probes {
		if !strings.Contains(get(p.target), p.want) {
			t.Fatalf("%s before the lock does not show %s", name, p.want)
		}
	}
	c.lockSecret()
	for name, p := range probes {
		if body := get(p.target); strings.Contains(body, p.want) {
			t.Errorf("%s shows a hidden comment: %s", name, body)
		}
	}
	// the panel still shows what is not hidden
	if body := get("/n/work/note?path=a/open.md"); !strings.Contains(body, "a/_comments/"+cmtB+".md") {
		t.Errorf("outgoing panel lost an unrelated comment: %s", body)
	}
	// a ctag held only by hidden comments is gone, not shown empty
	if body := get("/n/work/tags"); strings.Contains(body, "ctag") {
		t.Errorf("tags keeps a tag of hidden comments: %s", body)
	}
}

func TestCommentLock_trashedCommentIsHiddenWhileAnyLockIsClosed(t *testing.T) {
	c := newLockClient(t, readersFiles())
	cp := "a/_comments/" + cmtA + ".md"
	etag := c.do(http.MethodGet, "/n/work/raw?path="+url.QueryEscape(cp), "", nil).Header().Get("ETag")
	rec := c.do(http.MethodDelete, "/n/work/note?path="+url.QueryEscape(cp), "", map[string]string{"If-Match": etag})
	if rec.Code != http.StatusOK {
		t.Fatalf("trash the comment = %d %s", rec.Code, rec.Body)
	}
	name := trashName(t, c)
	target := "/n/work/trash/note?name=" + url.QueryEscape(name)
	if rec := c.do(http.MethodGet, target, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("preview without locks = %d", rec.Code)
	}
	c.lockSecret()
	if rec := c.do(http.MethodGet, target, "", nil); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), cmtSecretQuote) {
		t.Fatalf("preview under a closed lock = %d %s", rec.Code, rec.Body)
	}
	if rec := c.unlock("a/secret.md", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodGet, target, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("preview with every lock open = %d", rec.Code)
	}
}

func trashName(t *testing.T, c *lockClient) string {
	t.Helper()
	rec := c.do(http.MethodGet, "/n/work/trash", "", nil)
	var out struct {
		Entries []struct {
			Name string `json:"name"`
		} `json:"entries"`
	}
	decodeJSON(t, rec, &out)
	if len(out.Entries) != 1 {
		t.Fatalf("trash = %s", rec.Body)
	}
	return out.Entries[0].Name
}

func TestCommentLock_trashedNoteStaysBehindTheLockOfItsOldPlace(t *testing.T) {
	c := newLockClient(t, map[string]string{"f/n.md": "# n\nFOLDERSECRET\n", "o.md": "o\n"})
	if rec := c.setLock("f/", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.unlock("f/", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	etag := c.note("f/n.md").Header().Get("ETag")
	if rec := c.do(http.MethodDelete, "/n/work/note?path=f/n.md", "", map[string]string{"If-Match": etag}); rec.Code != http.StatusOK {
		t.Fatalf("trash = %d %s", rec.Code, rec.Body)
	}
	target := "/n/work/trash/note?name=" + url.QueryEscape(trashName(t, c))
	if rec := c.do(http.MethodGet, target, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("open session = %d", rec.Code)
	}
	if rec := c.do(http.MethodPost, "/n/work/contentlock/lock", `{"path":"f/","kind":"folder"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("relock = %d", rec.Code)
	}
	if rec := c.do(http.MethodGet, target, "", nil); rec.Code != http.StatusLocked || strings.Contains(rec.Body.String(), "FOLDERSECRET") {
		t.Fatalf("preview of a note from a locked folder = %d %s", rec.Code, rec.Body)
	}
}

func TestCommentLock_unreadableLockStateHidesTheCommentsInsteadOfShowingThem(t *testing.T) {
	c := newLockClient(t, readersFiles())
	nb, _ := c.srv.reg.Get("work")
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	nb.Layout = notebooks.NewLayout(file)

	req := func() *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) }
	rec := httptest.NewRecorder()
	if c.srv.commentGuard(rec, req(), "work", nil, "a/_comments/"+cmtA+".md") || rec.Code != http.StatusNotFound {
		t.Fatalf("a comment must be hidden when the lock state is unreadable: %d", rec.Code)
	}
	if !c.srv.commentGuard(httptest.NewRecorder(), req(), "work", nil, "a/plain.md") {
		t.Fatal("a plain note is left to lockGuard")
	}
	hidden, release := c.srv.commentHider(req(), nb, nil)
	defer release()
	if !hidden("a/_comments/x.md") || hidden("a/x.md") {
		t.Fatal("the closed hider must hide comment paths only")
	}
}
