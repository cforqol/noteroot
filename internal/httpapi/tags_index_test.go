package httpapi

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"noteroot/internal/config"
)

func tagsOf(t *testing.T, srv *Server) map[string][]string {
	t.Helper()
	rec := get(t, srv, "/n/work/tags", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Tags map[string][]string `json:"tags"`
	}
	decodeJSON(t, rec, &resp)
	return resp.Tags
}

func TestListTags_seesWritesImmediately(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "---\ntags: [one]\n---\nx"}))
	if got := tagsOf(t, srv); !reflect.DeepEqual(got, map[string][]string{"one": {"a.md"}}) {
		t.Fatalf("initial tags = %v", got)
	}
	rec := put(t, srv, putNotePath("b.md"), []byte("---\ntags: [two]\n---\nhi\n"),
		map[string]string{"If-None-Match": "*", "Content-Type": "text/markdown"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("put status = %d: %s", rec.Code, rec.Body)
	}
	want := map[string][]string{"one": {"a.md"}, "two": {"b.md"}}
	if got := tagsOf(t, srv); !reflect.DeepEqual(got, want) {
		t.Fatalf("tags after write = %v, want %v", got, want)
	}
}

func TestListTags_skipsDotDirsAndNonNotes(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{
		"a.md":         "---\ntags: [one]\n---\nx",
		".hidden/b.md": "---\ntags: [secret]\n---\nx",
		"notes.txt":    "---\ntags: [txt]\n---\nx",
	}))
	if got := tagsOf(t, srv); !reflect.DeepEqual(got, map[string][]string{"one": {"a.md"}}) {
		t.Fatalf("tags = %v", got)
	}
}

func TestListTags_lockedNotebookStaysEmpty(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "---\ntags: [one]\n---\nx"})
	enableEnc(t, srv)
	if got := tagsOf(t, srv); !reflect.DeepEqual(got, map[string][]string{"one": {"a.md"}}) {
		t.Fatalf("unlocked tags = %v", got)
	}
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	if got := tagsOf(t, srv); len(got) != 0 {
		t.Fatalf("locked notebook leaked tags: %v", got)
	}
}

func TestListTags_indexFailureIs500(t *testing.T) {
	reg := notesFixture(t, map[string]string{"a.md": "x"})
	srv := newTestServer(t, config.AuthNone, reg)
	nb, _ := reg.Get("work")
	h, _ := srv.idxc.open(context.Background(), nb)
	_ = h.Index().Close()
	if rec := get(t, srv, "/n/work/tags", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 on a broken index", rec.Code)
	}
}
