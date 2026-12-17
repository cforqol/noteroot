package httpapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/vault"
)

type amember struct{ name, body string }

func zipOf(t *testing.T, ms []amember) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, m := range ms {
		w, err := zw.Create(m.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(m.body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarOf(t *testing.T, ms []amember, gzipped bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.Writer = &buf
	var gw *gzip.Writer
	if gzipped {
		gw = gzip.NewWriter(&buf)
		w = gw
	}
	tw := tar.NewWriter(w)
	for _, m := range ms {
		if err := tw.WriteHeader(&tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(m.body))
	}
	_ = tw.Close()
	if gw != nil {
		_ = gw.Close()
	}
	return buf.Bytes()
}

func postArchive(t *testing.T, srv *Server, query string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/n/work/import/archive"+query, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func archiveServer(t *testing.T, quota int64) (*Server, *vault.Vault) {
	t.Helper()
	cfg := config.Config{AuthMode: config.AuthNone, QuotaBytes: quota, GCInterval: "999h"}
	srv := New(cfg, newTestLogger(), resourceFixture(t))
	stopBackgroundOnCleanup(t, srv)
	nb, _ := srv.reg.Get("work")
	return srv, vault.Open(nb.Layout.Vault())
}

type archiveResp struct {
	DryRun bool   `json:"dryRun"`
	Format string `json:"format"`
	Notes  []struct {
		Source      string   `json:"source"`
		Path        string   `json:"path"`
		Status      string   `json:"status"`
		Message     string   `json:"message"`
		Attachments int      `json:"attachments"`
		SkippedRefs []string `json:"skippedRefs"`
	} `json:"notes"`
	Summary struct {
		Notes, Attachments, SkippedRefs, Errors int
	} `json:"summary"`
}

func readNote(t *testing.T, v *vault.Vault, p string) string {
	t.Helper()
	b, err := v.Read(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

var richArchive = []amember{
	{"Export/Hello.md", "# Hello\n\n![pic](Bilder-xyz/pic.png)\n\n[spec](Bilder-xyz/spec.pdf)\n![gone](missing/nope.png)\n![web](https://example.com/x.png)\n"},
	{"Export/Bilder-xyz/pic.png", "PNGDATA"},
	{"Export/Bilder-xyz/spec.pdf", "%PDF-fake"},
	{"Export/Sub/Todo list.txt", "milk\n![again](../Bilder-xyz/pic.png)\n"},
}

func TestImportArchive_zipNotesAttachmentsAndBrokenLinks(t *testing.T) {
	srv, v := archiveServer(t, 0)
	rec := postArchive(t, srv, "?dest=Imported&name=export.zip", zipOf(t, richArchive))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Format != "zip" || resp.Summary.Notes != 2 || resp.Summary.Attachments != 3 || resp.Summary.SkippedRefs != 1 || resp.Summary.Errors != 0 {
		t.Fatalf("summary = %+v format=%s", resp.Summary, resp.Format)
	}

	hello := readNote(t, v, "Imported/Export/Hello.md")
	if strings.Contains(hello, "Bilder-xyz/pic.png") || strings.Contains(hello, "spec.pdf") {
		t.Fatalf("links not rewritten:\n%s", hello)
	}
	if !strings.Contains(hello, "![gone](missing/nope.png)") || !strings.Contains(hello, "![web](https://example.com/x.png)") {
		t.Fatalf("broken/remote link must stay untouched:\n%s", hello)
	}
	if !strings.Contains(hello, "# Hello") {
		t.Fatalf("body lost:\n%s", hello)
	}
	// The rewritten link must really serve the attachment.
	i := strings.Index(hello, "/n/work/resources/")
	sha := hello[i+len("/n/work/resources/") : i+len("/n/work/resources/")+64]
	res := get(t, srv, "/n/work/resources/"+sha, nil)
	if res.Code != http.StatusOK || res.Body.String() != "PNGDATA" {
		t.Fatalf("resource = %d %q", res.Code, res.Body.String())
	}

	todo := readNote(t, v, "Imported/Export/Sub/Todo list.md")
	if !strings.Contains(todo, "# Todo list\n\nmilk\n") || !strings.Contains(todo, "/n/work/resources/"+sha) {
		t.Fatalf("non-markdown note wrong (same attachment must dedupe to one sha):\n%s", todo)
	}
	if !strings.HasPrefix(hello, "---\nid:") && !strings.Contains(hello, "id:") {
		t.Fatalf("note identity was not minted:\n%s", hello)
	}
	for _, n := range resp.Notes {
		if n.Source == "Export/Hello.md" && (n.Attachments != 2 || len(n.SkippedRefs) != 1 || n.SkippedRefs[0] != "missing/nope.png") {
			t.Fatalf("hello result = %+v", n)
		}
	}
}

func TestImportArchive_allFormats(t *testing.T) {
	ms := []amember{
		{"Notes/hello.md", "# Hello\n\n![pic](res/pic.png)\n"},
		{"Notes/res/pic.png", "PNGDATA"},
	}
	cases := map[string][]byte{
		"zip":    zipOf(t, ms),
		"tar":    tarOf(t, ms, false),
		"tar.gz": tarOf(t, ms, true),
	}
	for format, data := range cases {
		t.Run(format, func(t *testing.T) {
			srv, v := archiveServer(t, 0)
			rec := postArchive(t, srv, "", data)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			var resp archiveResp
			decodeJSON(t, rec, &resp)
			if resp.Format != format || resp.Summary.Notes != 1 || resp.Summary.Attachments != 1 {
				t.Fatalf("resp = %+v", resp)
			}
			if got := readNote(t, v, "Notes/hello.md"); !strings.Contains(got, "/n/work/resources/") {
				t.Fatalf("link not rewritten:\n%s", got)
			}
		})
	}
}

func TestImportArchive_multipart(t *testing.T) {
	srv, v := archiveServer(t, 0)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "notes.zip")
	_, _ = fw.Write(zipOf(t, []amember{{"n1.md", "# A"}}))
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/n/work/import/archive", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(readNote(t, v, "n1.md"), "# A") {
		t.Fatal("note missing")
	}

	req = httptest.NewRequest(http.MethodPost, "/n/work/import/archive", strings.NewReader("x"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=zz")
	rec = httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad multipart status = %d", rec.Code)
	}
}

func TestImportArchive_dryRunWritesNothing(t *testing.T) {
	srv, v := archiveServer(t, 0)
	rec := postArchive(t, srv, "?dry_run=true", zipOf(t, richArchive))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if !resp.DryRun || resp.Summary.Notes != 2 || resp.Summary.Attachments != 3 || resp.Summary.SkippedRefs != 1 {
		t.Fatalf("resp = %+v", resp)
	}
	if _, err := v.Read("Export/Hello.md"); err == nil {
		t.Fatal("dry run wrote a note")
	}
	list := get(t, srv, "/n/work/resources", nil)
	if strings.Contains(list.Body.String(), "pic.png") {
		t.Fatalf("dry run uploaded an attachment: %s", list.Body)
	}
}

func TestImportArchive_neverOverwritesExistingNotes(t *testing.T) {
	srv, v := archiveServer(t, 0)
	ms := []amember{{"n1.md", "# one"}, {"n1.txt", "two"}}
	for i := 0; i < 2; i++ {
		if rec := postArchive(t, srv, "", zipOf(t, ms)); rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
	}
	for _, p := range []string{"n1.md", "n1 (2).md", "n1 (3).md", "n1 (4).md"} {
		if _, err := v.Read(p); err != nil {
			t.Errorf("%s missing: %v", p, err)
		}
	}
}

func TestImportArchive_rejections(t *testing.T) {
	srv, v := archiveServer(t, 0)
	good := zipOf(t, []amember{{"n1.md", "# A"}})
	cases := []struct {
		name  string
		query string
		body  []byte
		want  int
	}{
		{"traversal", "", zipOf(t, []amember{{"ok.md", "# ok"}, {"../evil.md", "x"}}), http.StatusBadRequest},
		{"absolute", "", tarOf(t, []amember{{"/etc/evil.md", "x"}}, true), http.StatusBadRequest},
		{"corrupt", "", good[:len(good)-8], http.StatusBadRequest},
		{"unsupported", "", []byte("%PDF-1.4 hello"), http.StatusUnsupportedMediaType},
		{"empty body", "", nil, http.StatusUnsupportedMediaType},
		{"no notes", "", zipOf(t, []amember{{"pic.png", "x"}}), http.StatusBadRequest},
		{"no files", "", zipOf(t, nil), http.StatusBadRequest},
		{"bad dest", "?dest=../escape", good, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := postArchive(t, srv, c.query, c.body)
			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, c.want, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), `"error"`) {
				t.Fatalf("no error message: %s", rec.Body)
			}
		})
	}
	for _, p := range []string{"ok.md", "evil.md", "../evil.md", "n1.md", "pic.png"} {
		if _, err := v.Read(p); err == nil {
			t.Errorf("%s was written by a rejected import", p)
		}
	}
}

func TestImportArchive_unknownNotebook(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	req := httptest.NewRequest(http.MethodPost, "/n/nope/import/archive", bytes.NewReader(nil))
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestImportArchive_quotaExceededSkipsLinkKeepsNote(t *testing.T) {
	srv, v := archiveServer(t, 4) // 4-byte notebook quota
	rec := postArchive(t, srv, "", zipOf(t, []amember{
		{"n1.md", "# A\n![pic](pic.png)\n"},
		{"pic.png", "0123456789"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.Notes != 1 || resp.Summary.Attachments != 0 || resp.Summary.SkippedRefs != 1 {
		t.Fatalf("summary = %+v", resp.Summary)
	}
	if !strings.Contains(readNote(t, v, "n1.md"), "![pic](pic.png)") {
		t.Fatal("original reference must be left untouched")
	}
}

func TestImportArchive_logsEventsWithoutContent(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec := postArchive(t, srv, "", zipOf(t, []amember{{"n1.md", "SECRET-BODY ![x](gone.png)"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	out := string(lockedBytes(&buf))
	for _, want := range []string{"import archive: start", "import archive: extracted", "import archive: link skipped", "import archive: note written", "import archive: done", `"notebook":"work"`} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SECRET-BODY") {
		t.Fatalf("note content leaked into logs:\n%s", out)
	}

	resetCapturedLog(&buf)
	postArchive(t, srv, "", zipOf(t, []amember{{"../x.md", "x"}}))
	if o := string(lockedBytes(&buf)); !strings.Contains(o, "import archive: rejected") || !strings.Contains(o, `"level":"WARN"`) {
		t.Fatalf("rejection not logged at WARN:\n%s", o)
	}
}

// RAR and 7z are disabled for now: they are refused like any unknown type.
func TestImportArchive_rarAnd7zDisabled(t *testing.T) {
	sevenZ, err := os.ReadFile("../archiveimport/testdata/sample.7z")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"7z": sevenZ, "rar": []byte("Rar!\x1a\x07\x01\x00rest")} {
		t.Run(name, func(t *testing.T) {
			srv, _ := archiveServer(t, 0)
			rec := postArchive(t, srv, "", data)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
		})
	}
}
