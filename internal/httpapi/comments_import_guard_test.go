package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"noteroot/internal/index"
	"noteroot/internal/vault"
)

// Import of a single-note archive with comments (#363): the content lock,
// the caps and the file-name rule apply to every staged path.

type importAnswer struct {
	Entries []importEntry `json:"entries"`
}

func (c *lockClient) importArchive(archive []byte, query string) (int, []importEntry) {
	c.t.Helper()
	rec := c.do(http.MethodPost, "/n/work/note/import"+query, string(archive), map[string]string{"Content-Type": "application/gzip"})
	var out importAnswer
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			c.t.Fatal(err)
		}
	}
	return rec.Code, out.Entries
}

func entryFor(es []importEntry, path string) importEntry {
	for _, e := range es {
		if e.Path == path {
			return e
		}
	}
	return importEntry{Status: "absent"}
}

func TestImportNoteArchive_lockedDestinationIsRefusedForTheNoteAndItsComments(t *testing.T) {
	cp := "_comments/" + cmtA + ".md"
	for _, tc := range []struct {
		name, lockPath, kind string
		blocked              []string
	}{
		{"note lock", "n.md", "note", []string{"n.md"}},
		{"comments folder lock", "_comments", "folder", []string{cp}},
		{"notebook lock", "", "notebook", []string{"n.md", cp}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"n.md": "old [[" + cmtA + "|x]]\n", cp: cmtNote(cmtA, "old")}
			c := newLockClient(t, files)
			if rec := c.setLock(tc.lockPath, tc.kind, "pw12"); rec.Code != http.StatusOK {
				t.Fatalf("set lock = %d", rec.Code)
			}
			incoming := map[string]string{"n.md": "new [[" + cmtA + "|x]]\n", cp: cmtNote(cmtA, "new")}
			identical := map[string]string{"n.md": files["n.md"], cp: files[cp]}
			order := []string{"n.md", cp}
			for _, query := range []string{"?dry_run=true", ""} {
				_, diff := c.importArchive(buildNoteArchive(t, order, incoming), query)
				_, same := c.importArchive(buildNoteArchive(t, order, identical), query)
				for _, p := range tc.blocked {
					d, s := entryFor(diff, p), entryFor(same, p)
					if d.Status != "error" || s.Status != "error" || d.Message != s.Message || d.Message == "" {
						t.Fatalf("%s%s: blocked path must answer one error whether content differs: %+v vs %+v", p, query, d, s)
					}
				}
			}
			for p, want := range files {
				blocked := false
				for _, b := range tc.blocked {
					blocked = blocked || b == p
				}
				if !blocked {
					continue
				}
				// read it back with the lock opened: the old content stands
				if rec := c.unlock(tc.lockPath, "pw12"); rec.Code != http.StatusOK {
					t.Fatalf("unlock = %d", rec.Code)
				}
				if got := c.do(http.MethodGet, "/n/work/raw?path="+url.QueryEscape(p), "", nil); got.Body.String() != want {
					t.Errorf("%s was overwritten: %q", p, got.Body)
				}
			}
		})
	}
}

func TestImportNoteArchive_anUnlockedSessionMayImportOverALockedNote(t *testing.T) {
	c := newLockClient(t, map[string]string{"n.md": "old\n"})
	if rec := c.setLock("n.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.unlock("n.md", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	_, es := c.importArchive(buildNoteArchive(t, []string{"n.md"}, map[string]string{"n.md": "new\n"}), "")
	if got := entryFor(es, "n.md"); got.Status != "updated" {
		t.Fatalf("%+v", got)
	}
}

func TestImportNoteArchive_commentsAreCappedByCountAndBytes(t *testing.T) {
	oldN, oldB := maxArchiveComments, maxArchiveCommentBytes
	t.Cleanup(func() { maxArchiveComments, maxArchiveCommentBytes = oldN, oldB })
	files := map[string]string{
		"n.md":                      "x\n",
		"_comments/" + cmtA + ".md": cmtNote(cmtA, "a"),
		"_comments/" + cmtB + ".md": cmtNote(cmtB, "b"),
		"_comments/" + cmtC + ".md": cmtNote(cmtC, "c"),
	}
	order := []string{"n.md", "_comments/" + cmtA + ".md", "_comments/" + cmtB + ".md", "_comments/" + cmtC + ".md"}
	count := func(es []importEntry, status string) int {
		n := 0
		for _, e := range es {
			if e.Status == status {
				n++
			}
		}
		return n
	}

	maxArchiveComments = 2
	c := newLockClient(t, map[string]string{"keep.md": "k\n"})
	_, es := c.importArchive(buildNoteArchive(t, order, files), "")
	if count(es, "created") != 3 || count(es, "error") != 1 || entryFor(es, "_comments/"+cmtC+".md").Status != "error" {
		t.Fatalf("count cap: %+v", es)
	}
	if got := c.do(http.MethodGet, "/n/work/raw?path="+url.QueryEscape("_comments/"+cmtC+".md"), "", nil); got.Code != http.StatusNotFound {
		t.Fatalf("an extra comment must not be written: %d", got.Code)
	}

	maxArchiveComments = oldN
	maxArchiveCommentBytes = int64(len(files["_comments/"+cmtA+".md"])) + 10
	c = newLockClient(t, map[string]string{"keep.md": "k\n"})
	_, es = c.importArchive(buildNoteArchive(t, order, files), "?dry_run=true")
	if count(es, "created") != 2 || count(es, "error") != 2 {
		t.Fatalf("byte cap: %+v", es)
	}
}

func TestImportNoteArchive_aCommentFileNameMustEqualItsID(t *testing.T) {
	files := map[string]string{
		"n.md":                      "x\n",
		"_comments/" + cmtA + ".md": cmtNote(cmtA, "good"),
		"_comments/other.md":        cmtNote(cmtB, "liar"),
		"_comments/noid.md":         "no frontmatter\n",
	}
	order := []string{"n.md", "_comments/" + cmtA + ".md", "_comments/other.md", "_comments/noid.md"}
	c := newLockClient(t, map[string]string{"keep.md": "k\n"})
	_, es := c.importArchive(buildNoteArchive(t, order, files), "")
	if entryFor(es, "_comments/"+cmtA+".md").Status != "created" {
		t.Fatalf("%+v", es)
	}
	for _, p := range []string{"_comments/other.md", "_comments/noid.md"} {
		e := entryFor(es, p)
		if e.Status != "error" || !strings.Contains(e.Message, "id") {
			t.Fatalf("%s: %+v", p, e)
		}
		if got := c.do(http.MethodGet, "/n/work/raw?path="+url.QueryEscape(p), "", nil); got.Code != http.StatusNotFound {
			t.Errorf("%s written: %d", p, got.Code)
		}
	}
}

func TestCommentsPaths_logsCarryReasonCodesNotNotePaths(t *testing.T) {
	const marker = "secret/_comments/leaky-name.md"
	c := newLockClient(t, lockedNoteFiles())
	l, buf := captureLogger()
	c.srv.log = l
	boom := func(context.Context, *index.Index, *vault.Vault) error {
		return errors.New("read " + marker + ": boom")
	}

	c.srv.idxc.update = boom
	if rec := c.do(http.MethodGet, "/n/work/comments", "", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("list = %d", rec.Code)
	}
	if code, _ := exportNote(t, c.srv, "a/secret.md"); code != http.StatusOK {
		t.Fatalf("export = %d", code)
	}
	if rec := c.setLock("a/open.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodGet, "/n/work/note?path="+url.QueryEscape("a/_comments/"+cmtA+".md"), "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("guard = %d", rec.Code)
	}
	out := string(lockedBytes(buf))
	if !strings.Contains(out, "index_refresh") {
		t.Fatalf("no reason code logged:\n%s", out)
	}
	if strings.Contains(out, marker) || strings.Contains(out, "leaky-name") || strings.Contains(out, "boom") {
		t.Fatalf("a log line embeds an error text with a note path:\n%s", out)
	}
}
