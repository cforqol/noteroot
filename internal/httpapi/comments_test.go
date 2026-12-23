package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

const (
	cmtA = "01ARZ3NDEKTSV4RRFFQ69G5FAV01"
	cmtB = "01ARZ3NDEKTSV4RRFFQ69G5FAV02"
	cmtC = "01ARZ3NDEKTSV4RRFFQ69G5FAV03"
)

func cmtNote(id, quote string) string {
	return "---\nid: " + id + "\ntitle: \"Comment: " + quote + "\"\ntype: comment\nquote: " + quote + "\n---\n\nsecret text of " + id + "\n"
}

func cmtFiles() map[string]string {
	return map[string]string{
		"a/n.md":                      "---\ntitle: N\n---\nsee [[" + cmtA + "|quoted]]\n",
		"a/_comments/" + cmtA + ".md": cmtNote(cmtA, "quoted"),
		"a/_comments/" + cmtB + ".md": cmtNote(cmtB, "dangling"),
		"_comments/" + cmtC + ".md":   cmtNote(cmtC, "root"),
		"b/plain.md":                  "no comments here\n",
	}
}

type commentsAnswer struct {
	Comments []index.Comment `json:"comments"`
}

func getComments(t *testing.T, srv *Server, query string) (*commentsAnswer, int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec := get(t, srv, "/n/work/comments"+query, nil)
		if rec.Code == http.StatusAccepted && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		var out commentsAnswer
		if rec.Code == http.StatusOK {
			decodeJSON(t, rec, &out)
		}
		return &out, rec.Code
	}
}

func cmtPaths(cs []index.Comment) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Path)
	}
	return out
}

func TestComments_listsCommentsWithLinkingNotesAndOrphans(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtFiles()))
	out, code := getComments(t, srv, "")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want := []index.Comment{
		{Path: "_comments/" + cmtC + ".md", ID: cmtC, Title: "Comment: root", LinkedFrom: []string{}, Orphan: true},
		{Path: "a/_comments/" + cmtA + ".md", ID: cmtA, Title: "Comment: quoted", LinkedFrom: []string{"a/n.md"}},
		{Path: "a/_comments/" + cmtB + ".md", ID: cmtB, Title: "Comment: dangling", LinkedFrom: []string{}, Orphan: true},
	}
	if !reflect.DeepEqual(out.Comments, want) {
		t.Fatalf("comments =\n%+v\nwant\n%+v", out.Comments, want)
	}
}

func TestComments_bodyTextIsNotInTheList(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtFiles()))
	rec := get(t, srv, "/n/work/comments", nil)
	if strings.Contains(rec.Body.String(), "secret text") {
		t.Fatalf("list carries comment bodies: %s", rec.Body)
	}
}

func TestComments_noCommentsIsAnEmptyArray(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x\n"}))
	rec := get(t, srv, "/n/work/comments", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"comments":[]}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestComments_limitCutsTheListAndIsValidated(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtFiles()))
	if out, code := getComments(t, srv, "?limit=2"); code != http.StatusOK || len(out.Comments) != 2 {
		t.Fatalf("limit 2: %d %+v", code, out)
	}
	for _, q := range []string{"?limit=0", "?limit=501", "?limit=x", "?limit=-1"} {
		if rec := get(t, srv, "/n/work/comments"+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, rec.Code)
		}
	}
}

func TestComments_followsNewNotesAfterTheFirstListing(t *testing.T) {
	reg := notesFixture(t, cmtFiles())
	srv := newTestServer(t, config.AuthNone, reg)
	if out, _ := getComments(t, srv, ""); len(out.Comments) != 3 {
		t.Fatalf("before: %d", len(out.Comments))
	}
	nb, _ := reg.Get("work")
	p := filepath.Join(nb.Layout.Vault(), "b", "_comments", "01ARZ3NDEKTSV4RRFFQ69G5FAV04.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(cmtNote("01ARZ3NDEKTSV4RRFFQ69G5FAV04", "late")), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, _ := getComments(t, srv, "")
		if len(out.Comments) == 4 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the new comment never showed: %v", cmtPaths(out.Comments))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestComments_neverWritesToTheVault(t *testing.T) {
	reg := notesFixture(t, cmtFiles())
	srv := newTestServer(t, config.AuthNone, reg)
	nb, _ := reg.Get("work")
	before := rawVaultSnapshot(t, nb.Layout.Vault())
	getComments(t, srv, "")
	if after := rawVaultSnapshot(t, nb.Layout.Vault()); after != before {
		t.Fatalf("vault changed:\n%s\n%s", before, after)
	}
}

func TestComments_unknownNotebookAndMissingAuth(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtFiles()))
	if rec := get(t, srv, "/n/nope/comments", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown notebook: %d", rec.Code)
	}
	secured := newTestServer(t, config.AuthForward, notesFixture(t, cmtFiles()))
	if rec := get(t, secured, "/n/work/comments", nil); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Errorf("without credentials: %d", rec.Code)
	}
}

func TestComments_contentLockedCommentsAreOmittedUntilUnlocked(t *testing.T) {
	c := newLockClient(t, cmtFiles())
	list := func() (string, []string) {
		rec := c.do(http.MethodGet, "/n/work/comments", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		var out commentsAnswer
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return rec.Body.String(), cmtPaths(out.Comments)
	}
	if _, got := list(); len(got) != 3 {
		t.Fatalf("before lock: %v", got)
	}
	if rec := c.setLock("a", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d: %s", rec.Code, rec.Body)
	}
	raw, got := list()
	if !reflect.DeepEqual(got, []string{"_comments/" + cmtC + ".md"}) {
		t.Fatalf("locked folder leaks comments: %v", got)
	}
	if strings.Contains(raw, "quoted") || strings.Contains(raw, "a/n.md") {
		t.Errorf("locked names leak: %s", raw)
	}
	if rec := c.unlock("a", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("unlock = %d", rec.Code)
	}
	if _, got := list(); len(got) != 3 {
		t.Fatalf("after unlock: %v", got)
	}
}

func TestComments_aCommentOfALockedLinkingNoteIsHiddenAndTheNoteNotNamed(t *testing.T) {
	c := newLockClient(t, map[string]string{
		"locked/n.md":                    "[[" + cmtA + "|x]]\n",
		"free/_comments/" + cmtA + ".md": cmtNote(cmtA, "x"),
	})
	if rec := c.setLock("locked", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	rec := c.do(http.MethodGet, "/n/work/comments", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "locked/n.md") {
		t.Fatalf("the locked note is named: %s", rec.Body)
	}
	// a comment linked from a note behind a lock is hidden whole (#363): its
	// title carries the quoted text of the locked note
	var out commentsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Comments) != 0 {
		t.Fatalf("%v %+v", err, out)
	}
}

func TestComments_lockedEncryptedNotebookAnswers423AndLogsNoNames(t *testing.T) {
	srv := encServer(t, cmtFiles())
	enableEnc(t, srv)
	l, buf := captureLogger()
	srv.log = l
	if rec := postJSON(t, srv, "/n/work/encryption/lock", ""); rec.Code != http.StatusOK {
		t.Fatalf("lock: %d", rec.Code)
	}
	rec := get(t, srv, "/n/work/comments", nil)
	if rec.Code != http.StatusLocked {
		t.Fatalf("locked: %d %s", rec.Code, rec.Body)
	}
	out := string(lockedBytes(buf))
	if strings.Contains(out, "quoted") || strings.Contains(out, "_comments") {
		t.Errorf("log leaks names:\n%s", out)
	}
}

func TestComments_unlockedEncryptedNotebookListsComments(t *testing.T) {
	srv := encServer(t, cmtFiles())
	enableEnc(t, srv)
	out, code := getComments(t, srv, "")
	if code != http.StatusOK || len(out.Comments) != 3 {
		t.Fatalf("%d %+v", code, out)
	}
}

func TestComments_answers202WhileTheFirstBuildRuns(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtFiles()))
	srv.idxc.wait = 20 * time.Millisecond
	g := newBuildGate(2)
	srv.idxc.progressHook = g.hook
	rec := get(t, srv, "/n/work/comments", nil)
	if rec.Code != http.StatusAccepted || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("first: %d %v", rec.Code, rec.Header())
	}
	close(g.release)
	if _, code := getComments(t, srv, ""); code != http.StatusOK {
		t.Fatalf("after build: %d", code)
	}
}

func TestComments_refreshFailureIs500AndLeaksNoDetail(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtFiles()))
	srv.idxc.update = func(context.Context, *index.Index, *vault.Vault) error { return errors.New("disk on fire") }
	rec := get(t, srv, "/n/work/comments", nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "disk on fire") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestComments_unopenableIndexIs500(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtFiles()))
	nb, _ := srv.reg.Get("work")
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	nb.Layout = notebooks.NewLayout(file)
	if rec := get(t, srv, "/n/work/comments", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
