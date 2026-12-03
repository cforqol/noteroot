package httpapi

import (
	"net/http"
	"testing"
)

func TestImportArchive_unrepresentablePathIsThatNotesError(t *testing.T) {
	srv, v := archiveServer(t, 0)
	rec := postArchive(t, srv, "", zipOf(t, []amember{{".git/hooks.md", "x"}, {"CON.md", "x"}, {"fine.md", "# fine"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.Notes != 1 || resp.Summary.Errors != 2 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	readNote(t, v, "fine.md")
}

func TestImportArchive_destinationThatIsAFileFailsPerNote(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	// "a.md" exists in the fixture as a note, so it cannot be a folder.
	rec := postArchive(t, srv, "?dest=a.md", zipOf(t, []amember{{"x.md", "# x"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.Notes != 0 || resp.Summary.Errors != 1 || resp.Notes[0].Message == "" {
		t.Fatalf("resp = %+v", resp)
	}
}
