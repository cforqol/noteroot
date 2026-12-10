package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/resources"
)

const pngMagic = "\x89PNG\r\n\x1a\n"

// committedByName returns the committed journal entry of notebook "work"
// whose filename is name, as the attachment manager lists it.
func committedByName(t *testing.T, srv *Server, slug, name string) (resources.JournalEntry, bool) {
	t.Helper()
	rec := get(t, srv, "/n/"+slug+"/resources?state=committed", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Resources []resources.JournalEntry `json:"resources"`
	}
	decodeJSON(t, rec, &out)
	for _, e := range out.Resources {
		if e.Filename == name {
			return e, true
		}
	}
	return resources.JournalEntry{}, false
}

func noteLinkSHA(t *testing.T, note, slug string) string {
	t.Helper()
	prefix := "/n/" + slug + "/resources/"
	i := strings.Index(note, prefix)
	if i < 0 {
		t.Fatalf("no rewritten link in:\n%s", note)
	}
	return note[i+len(prefix) : i+len(prefix)+64]
}

// #191: an archive written by noteroot's own zip export (extensionless
// blobs named by sha plus resources.json) keeps each attachment's
// original filename and MIME type on import.
func TestImportArchive_manifestRestoresFilenameAndMIME(t *testing.T) {
	srv, v := archiveServer(t, 0)
	sha := strings.Repeat("a", 64)
	sha2 := strings.Repeat("b", 64)
	manifest := `[{"sha":"` + sha + `","filename":"holiday photo.png","mime":"image/png","size":9},` +
		`{"sha":"` + sha2 + `","filename":"spec.pdf","mime":"application/pdf","size":8}]`
	zipData := zipOf(t, []amember{
		{"Trip.md", "# Trip\n![p](/n/old/resources/" + sha + ")\n[s](docs/" + sha2 + ")\n"},
		{"n/old/resources/" + sha, pngMagic + "x"},
		{"docs/" + sha2, "%PDF-1.4"},
		{"resources.json", manifest},
	})
	rec := postArchive(t, srv, "?name=trip.zip", zipData)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	note := readNote(t, v, "Trip.md")
	if strings.Contains(note, "/n/old/") || strings.Contains(note, "docs/"+sha2) {
		t.Fatalf("links not rewritten:\n%s", note)
	}
	e, ok := committedByName(t, srv, "work", "holiday photo.png")
	if !ok || e.MIME != "image/png" {
		t.Fatalf("png attachment = %+v found=%v", e, ok)
	}
	if e.SHA != noteLinkSHA(t, note, "work") {
		t.Fatalf("link points at %s, attachment is %s", noteLinkSHA(t, note, "work"), e.SHA)
	}
	if pdf, ok := committedByName(t, srv, "work", "spec.pdf"); !ok || pdf.MIME != "application/pdf" {
		t.Fatalf("pdf attachment = %+v found=%v", pdf, ok)
	}
	res := get(t, srv, "/n/work/resources/"+e.SHA, nil)
	if ct := res.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("served as %q", ct)
	}
}

// Without a manifest or an extension the content decides the type.
func TestImportArchive_sniffsTypeFromContent(t *testing.T) {
	srv, v := archiveServer(t, 0)
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{
		{"N.md", "![x](blob1) ![y](blob2)"},
		{"blob1", pngMagic + "data"},
		{"blob2", "\x00\x01\x02\x03 opaque"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	_ = readNote(t, v, "N.md")
	if e, ok := committedByName(t, srv, "work", "blob1"); !ok || e.MIME != "image/png" {
		t.Fatalf("sniffed png = %+v found=%v", e, ok)
	}
	if e, ok := committedByName(t, srv, "work", "blob2"); !ok || e.MIME != "application/octet-stream" {
		t.Fatalf("unknown stays octet-stream = %+v found=%v", e, ok)
	}
}

// A plain archive from another app: the extension decides the type and
// the file's own name is kept.
func TestImportArchive_extensionTypesAndNames(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{
		{"N.md", "![a](img/Photo%20One.JPG) ![b](img/pic.png)"},
		{"img/Photo One.JPG", "\xff\xd8\xff\xe0jfif"},
		{"img/pic.png", pngMagic},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if e, ok := committedByName(t, srv, "work", "Photo One.JPG"); !ok || e.MIME != "image/jpeg" {
		t.Fatalf("jpg = %+v found=%v", e, ok)
	}
	if e, ok := committedByName(t, srv, "work", "pic.png"); !ok || e.MIME != "image/png" {
		t.Fatalf("png = %+v found=%v", e, ok)
	}
}

func TestImportArchive_logsAttachmentTypeAndFallbackWarning(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	var logs bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{
		{"N.md", "![a](p.png) ![b](opaque)"},
		{"p.png", pngMagic},
		{"opaque", "\x00\x01\x02"},
	}))
	out := logs.String()
	for _, want := range []string{
		"import archive: attachment stored", `"filename":"p.png"`, `"mime":"image/png"`,
		"import archive: attachment type unknown", `"level":"WARN"`, "import archive: link rewritten",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
}

// Export a zip with noteroot's own exporter and import it into another
// notebook: links resolve, filenames and types survive (#190 + #191).
func TestExportZipThenImport_roundTrip(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x", "d/b.md": "x"}))
	png := []byte(pngMagic + "round-trip")
	sha := uploadSHA(t, srv, "cat.png", "image/png", png)
	putNote(t, srv, "a.md", "# A\n![c](/n/work/resources/"+sha+")\n")
	putNote(t, srv, "d/b.md", "# B\n![c](/n/work/resources/"+sha+")\n")
	exp := exportSelectionReq(t, srv, "work", []string{"a.md", "d"}, true)
	if exp.Code != http.StatusOK {
		t.Fatalf("export = %d", exp.Code)
	}
	if c := notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"copy","name":"Copy"}`); c.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", c.Code, c.Body.String())
	}
	req := httptest.NewRequest(http.MethodPost, "/n/copy/import/archive?name=x.zip", bytes.NewReader(exp.Body.Bytes()))
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import = %d %s", rec.Code, rec.Body.String())
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.Notes != 2 || resp.Summary.Attachments != 2 || resp.Summary.SkippedRefs != 0 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	e, ok := committedByName(t, srv, "copy", "cat.png")
	if !ok || e.MIME != "image/png" {
		t.Fatalf("copy attachment = %+v found=%v", e, ok)
	}
	for _, p := range []string{"a.md", "d/b.md"} {
		raw := get(t, srv, "/n/copy/raw?path="+p, nil)
		if !strings.Contains(raw.Body.String(), "/n/copy/resources/"+e.SHA) {
			t.Errorf("%s link not rewritten to the new attachment:\n%s", p, raw.Body.String())
		}
	}
	if got := get(t, srv, "/n/copy/resources/"+e.SHA, nil); !bytes.Equal(got.Body.Bytes(), png) {
		t.Fatalf("attachment bytes differ")
	}
}

func TestImportArchive_malformedManifestIsIgnoredWithWarning(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	var logs bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{
		{"N.md", "![a](pic.png)"},
		{"pic.png", pngMagic},
		{"resources.json", "{not json"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if e, ok := committedByName(t, srv, "work", "pic.png"); !ok || e.MIME != "image/png" {
		t.Fatalf("attachment = %+v found=%v", e, ok)
	}
	if !strings.Contains(logs.String(), "import archive: manifest ignored") {
		t.Errorf("bad manifest must be logged:\n%s", logs.String())
	}
}

// A hostile manifest cannot smuggle an SVG type past the resource policy.
func TestImportArchive_manifestTypeStillPolicyChecked(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	sha := strings.Repeat("c", 64)
	manifest := `[{"sha":"` + sha + `","filename":"evil.svg","mime":"image/svg+xml"}]`
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{
		{"N.md", "![a](" + sha + ")"},
		{sha, "<svg/>"},
		{"resources.json", manifest},
	}))
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.SkippedRefs != 1 || resp.Summary.Attachments != 0 {
		t.Fatalf("svg attachment must be skipped: %+v", resp.Summary)
	}
}
