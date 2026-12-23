package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportArchive_sameAttachmentTwiceDedupes(t *testing.T) {
	srv, v := archiveServer(t, 0)
	body := zipOf(t, []amember{{"d.md", "![p](p.png)"}, {"p.png", "PNGDATA"}})
	for i := 0; i < 2; i++ {
		rec := postArchive(t, srv, "", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("run %d: status = %d: %s", i, rec.Code, rec.Body)
		}
	}
	first, second := readNote(t, v, "d.md"), readNote(t, v, "d (2).md")
	link := func(s string) string {
		i := strings.Index(s, "/n/work/resources/")
		return s[i : i+len("/n/work/resources/")+64]
	}
	if link(first) != link(second) {
		t.Fatalf("links differ: %s vs %s", link(first), link(second))
	}
}

func TestImportArchive_attachmentStoreUnavailableSkipsLink(t *testing.T) {
	srv, v := archiveServer(t, 0)
	nb, _ := srv.reg.Get("work")
	// a file where the attachment store's directory belongs: it cannot open, while
	// the lock state the import reads first still can
	if err := os.MkdirAll(filepath.Dir(nb.Layout.Resources()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nb.Layout.Resources(), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := postArchive(t, srv, "", zipOf(t, []amember{{"u.md", "![p](p.png)"}, {"p.png", "PNGDATA"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.Attachments != 0 || resp.Summary.SkippedRefs != 1 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	if got := readNote(t, v, "u.md"); !strings.Contains(got, "![p](p.png)") {
		t.Fatalf("reference should be untouched:\n%s", got)
	}
}
