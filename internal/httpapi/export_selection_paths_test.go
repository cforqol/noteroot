package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/config"
)

// uploadSHA uploads body as filename and returns its sha.
func uploadSHA(t *testing.T, srv *Server, filename, mime string, body []byte) string {
	t.Helper()
	up := postResource(t, srv, "work", filename, mime, body)
	if up.Code != http.StatusCreated {
		t.Fatalf("upload %s = %d %s", filename, up.Code, up.Body.String())
	}
	var out struct {
		SHA string `json:"sha"`
	}
	decodeJSON(t, up, &out)
	return out.SHA
}

func putNote(t *testing.T, srv *Server, path, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, notePath(path), strings.NewReader(body))
	req.Header.Set("Content-Type", "text/markdown")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated && rec.Code != http.StatusNoContent {
		t.Fatalf("put %s = %d %s", path, rec.Code, rec.Body.String())
	}
}

// #190: every attachment sits in the zip at exactly the path its note
// links to, so the links resolve after extraction.
func TestExportSelection_resourcePathsMatchNoteLinks(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x", "d/b.md": "x"}))
	png := []byte("\x89PNG\r\n\x1a\nA")
	pdf := []byte("%PDF-1.4 B")
	shaPNG := uploadSHA(t, srv, "my%20pic.png", "image/png", png)
	shaPDF := uploadSHA(t, srv, "spec.pdf", "application/pdf", pdf)

	a := "# A\n![p](/n/work/resources/" + shaPNG + ")\n"
	b := "# B\n![p](/n/work/resources/" + shaPNG + "?w=10)\n[s](../assets/my%20docs/" + shaPDF + ")\n"
	putNote(t, srv, "a.md", a)
	putNote(t, srv, "d/b.md", b)

	rec := exportSelectionReq(t, srv, "work", []string{"a.md", "d"}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	m := zipMembers(t, rec.Body.Bytes())
	if !bytes.Equal(m["n/work/resources/"+shaPNG], png) {
		t.Errorf("png not at the note's link path: %v", keys(m))
	}
	if !bytes.Equal(m["assets/my docs/"+shaPDF], pdf) {
		t.Errorf("relative link must resolve against the note's folder: %v", keys(m))
	}
	if !strings.Contains(string(m["a.md"]), "![p](/n/work/resources/"+shaPNG+")") ||
		!strings.Contains(string(m["d/b.md"]), "](../assets/my%20docs/"+shaPDF+")") {
		t.Errorf("note links must be exported untouched: %q %q", m["a.md"], m["d/b.md"])
	}
	if _, ok := m["resources/"+shaPNG]; ok {
		t.Errorf("legacy resources/<sha> entry must not be written: %v", keys(m))
	}
	var metas []resourceMeta
	if err := json.Unmarshal(m["resources.json"], &metas); err != nil || len(metas) != 2 {
		t.Fatalf("manifest = %s (%v)", m["resources.json"], err)
	}
}

func TestExportSelection_traversalLinkIsNeverWritten(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"d/b.md": "x"}))
	sha := uploadSHA(t, srv, "p.png", "image/png", []byte("\x89PNG\r\n\x1a\nZ"))
	putNote(t, srv, "d/b.md", "![x](../../evil/"+sha+")\n")

	var logs bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := exportSelectionReq(t, srv, "work", []string{"d"}, true)
	for name := range zipMembers(t, rec.Body.Bytes()) {
		if strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
			t.Errorf("unsafe zip entry %q", name)
		}
	}
	if !strings.Contains(logs.String(), "selection export: resource path rejected") {
		t.Errorf("rejection must be logged:\n%s", logs.String())
	}
}

func TestExportSelection_logsLifecycle(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	sha := uploadSHA(t, srv, "p.png", "image/png", []byte("\x89PNG\r\n\x1a\nQ"))
	putNote(t, srv, "a.md", "![x](/n/work/resources/"+sha+")\n")
	var logs bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	exportSelectionReq(t, srv, "work", []string{"a.md"}, true)
	out := logs.String()
	for _, want := range []string{"selection export: start", "selection export: resource added", "selection export: done", `"request_id"`, `"resources":1`} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
}

func TestExportSelection_unknownHexAndNoteCollisionAreSkipped(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	sha := uploadSHA(t, srv, "p.png", "image/png", []byte("\x89PNG\r\n\x1a\nC"))
	// A resource link whose path is also a note in the export must not
	// overwrite that note; a 64-hex run that is no stored blob is ignored.
	putNote(t, srv, sha+".md", "# the note that owns the path\n")
	putNote(t, srv, "a.md", "![x]("+sha+".md) and "+strings.Repeat("e", 64)+"\n")
	var logs bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := exportSelectionReq(t, srv, "work", []string{"a.md", sha + ".md"}, true)
	m := zipMembers(t, rec.Body.Bytes())
	if !strings.Contains(string(m[sha+".md"]), "the note that owns the path") {
		t.Fatalf("note was overwritten: %q", m[sha+".md"])
	}
	if !strings.Contains(logs.String(), "selection export: resource path collides with a note") {
		t.Errorf("collision must be logged:\n%s", logs.String())
	}
}
