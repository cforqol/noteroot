package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveNote_withTheOptInTheStoreFollowsTheRename(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "old.md", "# old")
	rr := httpDo(t, srv, http.MethodPatch, "/n/work/note", `{"from":"old.md","to":"dir/new.md"}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/dir/new.md") || hasKeySuffix(f.Keys(), "/work/vault/old.md") {
		t.Fatalf("keys %v", f.Keys())
	}
}

func TestMoveNote_aStoreThatIsDownAnswers503AndTheNoteStaysPut(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "old.md", "# old")
	f.Close()
	rr := httpDo(t, srv, http.MethodPatch, "/n/work/note", `{"from":"old.md","to":"new.md"}`, nil)
	if rr.Code != http.StatusServiceUnavailable || strings.Contains(rr.Body.String(), f.URL) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	nb, _ := srv.reg.Get("work")
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "old.md")); err != nil {
		t.Fatal("the note moved")
	}
}

func TestMoveFolder_withTheOptInTheStoreFollowsTheRename(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "d/a.md", "# a")
	putNoteReq(t, srv, "d/s/b.md", "# b")
	rr := httpDo(t, srv, http.MethodPatch, "/n/work/folder", `{"from":"d","to":"e"}`, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/e/a.md") || !hasKeySuffix(f.Keys(), "/work/vault/e/s/b.md") || hasKeySuffix(f.Keys(), "/work/vault/d/a.md") {
		t.Fatalf("keys %v", f.Keys())
	}
}

func TestMoveFolder_aStoreThatIsDownAnswers503AndTheFolderStaysPut(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "d/a.md", "# a")
	f.Close()
	rr := httpDo(t, srv, http.MethodPatch, "/n/work/folder", `{"from":"d","to":"e"}`, nil)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	nb, _ := srv.reg.Get("work")
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "d", "a.md")); err != nil {
		t.Fatal("the folder moved")
	}
}
