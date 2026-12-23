package httpapi

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/resources"
)

// webmAudio is the smallest body that passes the audio magic check.
func webmAudio(n int) []byte {
	return append([]byte{0x1A, 0x45, 0xDF, 0xA3}, bytes.Repeat([]byte{'v'}, n)...)
}

// journalRows counts every upload_journal row of the "work" notebook.
func journalRows(t *testing.T, srv *Server) int {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	_, journal, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	rows, err := journal.List("", 1000)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func hasBlob(t *testing.T, srv *Server, sha string) bool {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	store, _, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	return store.Has(sha)
}

func TestAudioUpload_directAcceptsRealRecording(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	body := webmAudio(300)
	rec := postResource(t, srv, "work", "voice-2026-12-22-1403.webm", "audio/webm", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	get := doReq(t, srv, http.MethodGet, "/n/work/resources/"+shaOf(body), "", nil)
	if get.Code != http.StatusOK || get.Header().Get("Content-Type") != "audio/webm" {
		t.Fatalf("serve = %d %q", get.Code, get.Header().Get("Content-Type"))
	}
	if get.Header().Get("X-Content-Type-Options") != "nosniff" || get.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Errorf("hardening headers missing: %v", get.Header())
	}
	if get.Header().Get("Content-Disposition") != "" {
		t.Errorf("allowlisted audio must be inline, got %q", get.Header().Get("Content-Disposition"))
	}
}

func TestAudioUpload_directRejectsMismatches415(t *testing.T) {
	html := []byte("<!doctype html><html><body>not audio</body></html>")
	cases := []struct {
		name, file, mime string
		body             []byte
	}{
		{"html named webm", "x.webm", "audio/webm", html},
		{"video EBML declared ogg", "x.ogg", "audio/ogg", webmAudio(100)},
		{"unlisted audio type", "x.bin", "audio/x-foo", webmAudio(100)},
		{"empty audio body", "x.webm", "audio/webm", []byte{}},
		{"generic type sniffed to mp3 by extension", "x.mp3", "application/octet-stream", []byte("not mp3 bytes at all, really")},
	}
	for _, c := range cases {
		srv := newTestServer(t, config.AuthNone, resourceFixture(t))
		rec := postResource(t, srv, "work", c.file, c.mime, c.body)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s: status = %d, want 415 (%s)", c.name, rec.Code, rec.Body)
		}
		if n := journalRows(t, srv); n != 0 {
			t.Errorf("%s: %d journal rows left behind", c.name, n)
		}
		if hasBlob(t, srv, shaOf(c.body)) {
			t.Errorf("%s: blob stored", c.name)
		}
	}
}

func TestAudioUpload_multipartMismatch415(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	body := []byte("<html>pretending</html>")
	rec := postMultipart(t, srv, "work", "file", "x.ogg", body)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want 415: %s", rec.Code, rec.Body)
	}
	if hasBlob(t, srv, shaOf(body)) || journalRows(t, srv) != 0 {
		t.Error("rejected upload left state behind")
	}
	// A real ogg through the same path is accepted.
	ok := postMultipart(t, srv, "work", "file", "x.ogg", append([]byte("OggS"), make([]byte, 40)...))
	if ok.Code != http.StatusCreated {
		t.Fatalf("real ogg status = %d: %s", ok.Code, ok.Body)
	}
}

func TestAudioUpload_nonAudioTypesUnchanged(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	for _, c := range []struct{ file, mime string }{{"a.txt", "text/plain"}, {"a.mp4", "video/mp4"}} {
		if rec := postResource(t, srv, "work", c.file, c.mime, []byte("whatever")); rec.Code != http.StatusCreated {
			t.Errorf("%s: status = %d", c.mime, rec.Code)
		}
	}
}

func TestAudioUpload_chunkedCompleteChecksMagic(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	begin := func(body []byte, mime string) string {
		rec := beginUploadReq(t, srv, "work", fmt.Sprintf(`{"filename":"v.webm","size":%d,"mime":%q}`, len(body), mime))
		if rec.Code != http.StatusCreated {
			t.Fatalf("begin = %d: %s", rec.Code, rec.Body)
		}
		var resp map[string]any
		decodeJSON(t, rec, &resp)
		return resp["id"].(string)
	}

	bad := []byte("<html>not audio, just text in a chunked upload</html>")
	id := begin(bad, "audio/webm")
	mustAppend(t, srv, id, 0, bad)
	rec := completeUploadReq(t, srv, "work", id, shaHex(bad))
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("complete = %d, want 415: %s", rec.Code, rec.Body)
	}
	if hasBlob(t, srv, shaHex(bad)) {
		t.Error("blob stored after rejected complete")
	}
	if e, err := uploadJournalEntry(t, srv, id); err == nil && e.State == resources.StatePending {
		t.Errorf("entry still pending: %+v", e)
	}

	good := webmAudio(200)
	id = begin(good, "audio/webm;codecs=opus")
	mustAppend(t, srv, id, 0, good)
	if rec := completeUploadReq(t, srv, "work", id, shaHex(good)); rec.Code != http.StatusCreated {
		t.Fatalf("good complete = %d: %s", rec.Code, rec.Body)
	}
}

func TestAudioUpload_presignConfirmChecksMagic(t *testing.T) {
	f := newS3Fake(t)
	reg := resourceFixture(t)
	srv := newS3Server(t, reg, f, nil)

	run := func(content []byte) (confirmCode int, sha string) {
		sha = sha256HexOf(content)
		rec := s3Presign(t, srv, sha, int64(len(content)), "v.webm", "audio/webm")
		if rec.Code != http.StatusOK {
			t.Fatalf("presign = %d: %s", rec.Code, rec.Body)
		}
		var p map[string]any
		decodeJSON(t, rec, &p)
		putRaw(t, p["uploadURL"].(string), content, "audio/webm")
		return s3Confirm(t, srv, p["entryID"].(string), sha).Code, sha
	}

	bad := []byte("<html>direct to S3 and not audio at all</html>")
	code, sha := run(bad)
	if code != http.StatusUnsupportedMediaType {
		t.Fatalf("confirm bad = %d, want 415", code)
	}
	if f.has(sha) {
		t.Error("rejected object left in the bucket")
	}
	if c := journalCounts(t, reg); c[resources.StateCommitted] != 0 {
		t.Errorf("journal committed rows after reject: %v", c)
	}

	if code, _ := run(webmAudio(120)); code != http.StatusOK {
		t.Fatalf("confirm good = %d, want 200", code)
	}
}

// A hostile client cannot use confirm to delete somebody else's blob by
// pairing an audio entry with the sha of an existing committed object.
func TestAudioUpload_confirmNeverDeletesCommittedBlob(t *testing.T) {
	f := newS3Fake(t)
	reg := resourceFixture(t)
	srv := newS3Server(t, reg, f, nil)

	img := []byte("\x89PNG\r\n\x1a\nreal committed image")
	sha := sha256HexOf(img)
	rec := s3Presign(t, srv, sha, int64(len(img)), "a.png", "image/png")
	var p map[string]any
	decodeJSON(t, rec, &p)
	putRaw(t, p["uploadURL"].(string), img, "image/png")
	if c := s3Confirm(t, srv, p["entryID"].(string), sha).Code; c != http.StatusOK {
		t.Fatalf("confirm image = %d", c)
	}

	// Second entry: audio mime, same sha. Dedup answers "exists" at
	// presign, so a hostile client begins an entry another way: a direct
	// journal row via a raw chunked begin.
	begin := beginUploadReq(t, srv, "work", `{"filename":"v.webm","size":10,"mime":"audio/webm"}`)
	var b map[string]any
	decodeJSON(t, begin, &b)
	if c := s3Confirm(t, srv, b["id"].(string), sha).Code; c != http.StatusUnsupportedMediaType {
		t.Fatalf("confirm mismatched = %d, want 415", c)
	}
	if !f.has(sha) {
		t.Fatal("committed blob was deleted")
	}
}

func TestAudioServe_unlistedAudioIsDownloadAndNotEmbedded(t *testing.T) {
	// Legacy blob: stored under a type the allowlist does not know.
	if got := string(embedMedia([]byte(`<a href="/n/work/resources/`+strings.Repeat("d", 64)+`">x</a>`), "work",
		map[string]string{strings.Repeat("d", 64): "audio/x-foo"})); strings.Contains(got, "<audio") {
		t.Errorf("unlisted audio embedded: %s", got)
	}
	if got := string(embedMedia([]byte(`<a href="/n/work/resources/`+strings.Repeat("e", 64)+`">x</a>`), "work",
		map[string]string{strings.Repeat("e", 64): "audio/x-m4a"})); !strings.Contains(got, "<audio") {
		t.Errorf("allowlisted alias not embedded: %s", got)
	}
}

func TestAudioServe_legacyOddTypeServedAsAttachment(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb, _ := srv.reg.Get("work")
	store, journal, cleanup, err := srv.openResources(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	body := []byte("legacy odd audio")
	sha, size, _, err := store.Put(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := journal.Begin("old.bin", size, "audio/x-custom-codec")
	if err := journal.Commit(id, sha); err != nil {
		t.Fatal(err)
	}
	rec := doReq(t, srv, http.MethodGet, "/n/work/resources/"+sha, "", nil)
	if rec.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("odd audio served inline: %v", rec.Header())
	}
}

func TestAudioUpload_encryptedNotebookStoresAndServes(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	body := webmAudio(500)
	rec := postResource(t, srv, "work", "v.webm", "audio/webm", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload to encrypted notebook = %d: %s", rec.Code, rec.Body)
	}
	if bad := postResource(t, srv, "work", "x.webm", "audio/webm", []byte("<html>")); bad.Code != http.StatusUnsupportedMediaType {
		t.Errorf("mismatch in encrypted notebook = %d, want 415", bad.Code)
	}
	get := doReq(t, srv, http.MethodGet, "/n/work/resources/"+shaOf(body), "", nil)
	if get.Code != http.StatusOK || !bytes.Equal(get.Body.Bytes(), body) {
		t.Errorf("serve decrypted = %d", get.Code)
	}
}

func TestAudioUpload_concurrentSameRecordingDedups(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	body := webmAudio(2000)
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = postResource(t, srv, "work", "v.webm", "audio/webm", body).Code
		}()
	}
	wg.Wait()
	for i, c := range codes {
		if c != http.StatusCreated {
			t.Errorf("upload %d = %d", i, c)
		}
	}
	if !hasBlob(t, srv, shaOf(body)) {
		t.Error("blob missing")
	}
}

func TestPermissionsPolicyHeader(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	want := "microphone=(self), camera=(), geolocation=()"
	for _, target := range []string{"/", "/n/work/tree", "/nope-not-found"} {
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if got := rec.Header().Get("Permissions-Policy"); got != want {
			t.Errorf("%s: Permissions-Policy = %q, want %q", target, got, want)
		}
	}
}
