package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/index"
	"noteroot/internal/vault"
)

// Single-note archives carry the comment notes the note links to (#363), so
// a note exported and imported elsewhere keeps its comments.

func cmtArchiveFiles() map[string]string {
	return map[string]string{
		"a/n.md":                                      "---\nid: 01ARZ3NDEKTSV4RRFFQ69G5FAV10\ntitle: N\n---\nsee [[" + cmtA + "|first]] and [[" + cmtB + "|second]] and [[" + cmtA + "|first]] again\n",
		"a/other.md":                                  "---\ntitle: Other\n---\nlinks [[" + cmtC + "|third]]\n",
		"a/_comments/" + cmtA + ".md":                 cmtNote(cmtA, "first"),
		"a/_comments/" + cmtB + ".md":                 cmtNote(cmtB, "second"),
		"a/_comments/" + cmtC + ".md":                 cmtNote(cmtC, "third"),
		"a/_comments/01ARZ3NDEKTSV4RRFFQ69G5FAV09.md": cmtNote("01ARZ3NDEKTSV4RRFFQ69G5FAV09", "orphan"),
	}
}

func exportNote(t *testing.T, srv *Server, path string) (int, []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/n/work/note/export/archive?path="+url.QueryEscape(path), nil))
	return rec.Code, rec.Body.Bytes()
}

func importNote(t *testing.T, srv *Server, slug string, archive []byte, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/n/"+slug+"/note/import"+query, bytes.NewReader(archive))
	req.Header.Set("Content-Type", "application/gzip")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func sortedKeys(m map[string][]byte) []string {
	out := keys(m)
	sort.Strings(out)
	return out
}

func TestExportNoteArchive_includesTheCommentsTheNoteLinksTo(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtArchiveFiles()))
	code, archive := exportNote(t, srv, "a/n.md")
	if code != http.StatusOK {
		t.Fatalf("export = %d", code)
	}
	members := tarMembers(t, archive)
	want := []string{"a/_comments/" + cmtA + ".md", "a/_comments/" + cmtB + ".md", "a/n.md"}
	if got := sortedKeys(members); !reflect.DeepEqual(got, want) {
		t.Fatalf("members = %v, want %v", got, want)
	}
	disk := get(t, srv, "/n/work/raw?path="+url.QueryEscape("a/_comments/"+cmtA+".md"), nil).Body.Bytes()
	if !bytes.Equal(members["a/_comments/"+cmtA+".md"], disk) {
		t.Fatal("a comment is not exported byte for byte")
	}
}

func TestExportNoteArchive_aNoteWithoutCommentsIsUnchanged(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtArchiveFiles()))
	_, archive := exportNote(t, srv, "a/other.md")
	if got := sortedKeys(tarMembers(t, archive)); !reflect.DeepEqual(got, []string{"a/_comments/" + cmtC + ".md", "a/other.md"}) {
		t.Fatalf("members = %v", got)
	}
	srv2 := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"p.md": "plain\n"}))
	_, plain := exportNote(t, srv2, "p.md")
	if got := sortedKeys(tarMembers(t, plain)); !reflect.DeepEqual(got, []string{"p.md"}) {
		t.Fatalf("members = %v", got)
	}
}

func TestExportNoteArchive_aCommentBehindAContentLockIsLeftOut(t *testing.T) {
	c := newLockClient(t, map[string]string{
		"n.md":                             "[[" + cmtA + "|a]] [[" + cmtB + "|b]]\n",
		"_comments/" + cmtA + ".md":        cmtNote(cmtA, "open"),
		"locked/_comments/" + cmtB + ".md": cmtNote(cmtB, "closed"),
	})
	if rec := c.setLock("locked", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	rec := c.do(http.MethodGet, "/n/work/note/export/archive?path=n.md", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("export = %d", rec.Code)
	}
	got := sortedKeys(tarMembers(t, rec.Body.Bytes()))
	if !reflect.DeepEqual(got, []string{"_comments/" + cmtA + ".md", "n.md"}) {
		t.Fatalf("members = %v", got)
	}
	if strings.Contains(rec.Body.String(), "closed") {
		t.Fatal("locked comment text leaked")
	}
}

func TestExportNoteArchive_capsTheCommentsAndSurvivesIndexTrouble(t *testing.T) {
	old := maxArchiveComments
	t.Cleanup(func() { maxArchiveComments = old })
	maxArchiveComments = 1
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtArchiveFiles()))
	_, archive := exportNote(t, srv, "a/n.md")
	if got := sortedKeys(tarMembers(t, archive)); !reflect.DeepEqual(got, []string{"a/_comments/" + cmtA + ".md", "a/n.md"}) {
		t.Fatalf("capped members = %v", got)
	}

	maxArchiveComments = old
	srv.idxc.drop("work") // a refresh within the cache's TTL is skipped; start cold
	srv.idxc.update = func(context.Context, *index.Index, *vault.Vault) error { return errors.New("disk on fire") }
	code, archive := exportNote(t, srv, "a/n.md")
	if code != http.StatusOK {
		t.Fatalf("export with a broken index = %d", code)
	}
	if got := sortedKeys(tarMembers(t, archive)); !reflect.DeepEqual(got, []string{"a/n.md"}) {
		t.Fatalf("members without an index = %v", got)
	}
}

func TestNoteArchiveRoundTrip_keepsCommentLinksAndNotesAndIds(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, cmtArchiveFiles()))
	_, archive := exportNote(t, srv, "a/n.md")
	if rec := notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"copy","name":"Copy"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}

	dry := importNote(t, srv, "copy", archive, "?dry_run=true")
	if dry.Code != http.StatusOK || strings.Count(dry.Body.String(), `"status":"created"`) != 3 {
		t.Fatalf("dry run = %d %s", dry.Code, dry.Body)
	}
	if got := get(t, srv, "/n/copy/raw?path=a/n.md", nil); got.Code != http.StatusNotFound {
		t.Fatalf("dry run wrote the note: %d", got.Code)
	}

	imp := importNote(t, srv, "copy", archive, "")
	if imp.Code != http.StatusOK || strings.Contains(imp.Body.String(), `"status":"error"`) || strings.Count(imp.Body.String(), `"status":"created"`) != 3 {
		t.Fatalf("import = %d %s", imp.Code, imp.Body)
	}
	for _, p := range []string{"a/n.md", "a/_comments/" + cmtA + ".md", "a/_comments/" + cmtB + ".md"} {
		src := get(t, srv, "/n/work/raw?path="+url.QueryEscape(p), nil).Body.Bytes()
		dst := get(t, srv, "/n/copy/raw?path="+url.QueryEscape(p), nil)
		if dst.Code != http.StatusOK || !bytes.Equal(dst.Body.Bytes(), src) {
			t.Errorf("%s did not survive: %d", p, dst.Code)
		}
	}
	if got := get(t, srv, "/n/copy/raw?path="+url.QueryEscape("a/_comments/"+cmtC+".md"), nil); got.Code != http.StatusNotFound {
		t.Errorf("a comment of another note came along: %d", got.Code)
	}

	// the links still resolve by id in the copy, and the text is untouched
	rec := get(t, srv, "/n/copy/note?path=a/n.md", nil)
	body := rec.Body.String()
	for _, id := range []string{cmtA, cmtB} {
		if !strings.Contains(body, "/n/copy/note?path=a%2F_comments%2F"+id+".md") {
			t.Errorf("link to %s is dead in the copy: %s", id, body)
		}
	}
	if strings.Contains(body, "wikilink dead") || !strings.Contains(body, `first\u003c/a`) {
		t.Errorf("rendered note = %s", body)
	}
	if again := importNote(t, srv, "copy", archive, ""); strings.Count(again.Body.String(), `"status":"skipped"`) != 3 {
		t.Errorf("a second import should skip every entry: %s", again.Body)
	}
}

// buildNoteArchive writes a .tar.gz with the given members in order.
func buildNoteArchive(t *testing.T, names []string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(files[n]))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(files[n]))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestImportNoteArchive_commentsAreAppliedBesideTheNote(t *testing.T) {
	files := map[string]string{
		"n.md":                      "see [[" + cmtA + "|x]]\n",
		"_comments/" + cmtA + ".md": cmtNote(cmtA, "x"),
	}
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"keep.md": "k\n"}))
	// the comment first: the note is still the main entry
	archive := buildNoteArchive(t, []string{"_comments/" + cmtA + ".md", "n.md"}, files)
	rec := importNote(t, srv, "work", archive, "")
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `"status":"created"`) != 2 {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	for p, want := range files {
		if got := get(t, srv, "/n/work/raw?path="+url.QueryEscape(p), nil); got.Code != http.StatusOK || got.Body.String() != want {
			t.Errorf("%s = %d %q", p, got.Code, got.Body)
		}
	}
}

func TestImportNoteArchive_onlyCommentsStillImportsThem(t *testing.T) {
	files := map[string]string{"_comments/" + cmtA + ".md": cmtNote(cmtA, "x"), "_comments/" + cmtB + ".md": cmtNote(cmtB, "y")}
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"keep.md": "k\n"}))
	rec := importNote(t, srv, "work", buildNoteArchive(t, []string{"_comments/" + cmtA + ".md", "_comments/" + cmtB + ".md"}, files), "")
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `"status":"created"`) != 2 {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
}

func TestImportNoteArchive_otherExtraNotesStillCountOnlyOnce(t *testing.T) {
	files := map[string]string{"one.md": "1\n", "two.md": "2\n"}
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"keep.md": "k\n"}))
	rec := importNote(t, srv, "work", buildNoteArchive(t, []string{"one.md", "two.md"}, files), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	if got := get(t, srv, "/n/work/raw?path=two.md", nil); got.Code != http.StatusOK {
		t.Errorf("the last note is the one imported: %d", got.Code)
	}
	if got := get(t, srv, "/n/work/raw?path=one.md", nil); got.Code != http.StatusNotFound {
		t.Errorf("an extra plain note must not be written: %d", got.Code)
	}
}
