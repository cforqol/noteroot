package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type brokenUpload struct{}

func (brokenUpload) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestImportArchive_uploadReadFailure(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	req := httptest.NewRequest(http.MethodPost, "/n/work/import/archive", brokenUpload{})
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "upload failed") {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
}

func TestImportArchive_oversizedNoteIsThatNotesError(t *testing.T) {
	srv, v := archiveServer(t, 0)
	huge := "# huge\n" + strings.Repeat("x", 9<<20)
	rec := postArchive(t, srv, "", zipOf(t, []amember{{"big.md", huge}, {"small.md", "# small"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.Notes != 1 || resp.Summary.Errors != 1 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	if _, err := v.Read("big.md"); err == nil {
		t.Fatal("oversized note was written")
	}
	readNote(t, v, "small.md")
}

func TestImportArchive_oversizedEntryRejectsArchive(t *testing.T) {
	srv, v := archiveServer(t, 0)
	big := strings.Repeat("\x00", 51<<20) // over the 50 MiB attachment policy; compresses small
	rec := postArchive(t, srv, "", zipOf(t, []amember{{"ok.md", "# ok"}, {"big.bin", big}}))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if _, err := v.Read("ok.md"); err == nil {
		t.Fatal("rejected archive wrote a note")
	}
}

func TestImportArchive_attachmentRejectedByPolicyKeepsNote(t *testing.T) {
	srv, v := archiveServer(t, 0)
	rec := postArchive(t, srv, "", zipOf(t, []amember{{"p.md", "[x](empty.bin)"}, {"empty.bin", ""}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.Notes != 1 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	readNote(t, v, "p.md")
}
