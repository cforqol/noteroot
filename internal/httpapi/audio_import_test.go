package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// #94 QA-1.2: URL fetch and archive import apply the same audio allowlist
// and magic-number check as the upload paths.

const webmMagic = "\x1a\x45\xdf\xa3 body"

func fetchAudio(t *testing.T, ctype, path, body string) int {
	t.Helper()
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ctype)
		_, _ = w.Write([]byte(body))
	}))
	defer remote.Close()
	return postFetch(t, fetchTestServer(t), "work", remote.URL+path).Code
}

func TestFetchResource_audioMustMatchItsType(t *testing.T) {
	if c := fetchAudio(t, "audio/webm", "/v.webm", webmMagic); c != http.StatusCreated {
		t.Fatalf("real webm = %d, want 201", c)
	}
	if c := fetchAudio(t, "audio/webm", "/v.webm", "plain text pretending to be audio"); c != http.StatusUnsupportedMediaType {
		t.Fatalf("fake webm = %d, want 415", c)
	}
	if c := fetchAudio(t, "audio/x-aiff", "/v.aiff", "FORM....AIFF"); c != http.StatusUnsupportedMediaType {
		t.Fatalf("unlisted audio = %d, want 415", c)
	}
	if c := fetchAudio(t, "audio/webm", "/v.webm", ""); c != http.StatusUnsupportedMediaType && c != http.StatusBadRequest {
		t.Fatalf("empty audio = %d, want 4xx", c)
	}
}

func TestImportArchive_audioMustMatchItsType(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{
		{"N.md", "[ok](good.webm) [bad](fake.mp3) [old](old.aiff)"},
		{"good.webm", webmMagic},
		{"fake.mp3", "plain text pretending to be audio"},
		{"old.aiff", "FORM....AIFF"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if _, ok := committedByName(t, srv, "work", "good.webm"); !ok {
		t.Fatal("real webm was not imported")
	}
	for _, n := range []string{"fake.mp3", "old.aiff"} {
		if _, ok := committedByName(t, srv, "work", n); ok {
			t.Fatalf("%s was imported", n)
		}
	}
}

func TestImportArchive_dryRunAlsoChecksAudio(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	rec := postArchive(t, srv, "?name=a.zip&dry_run=true", zipOf(t, []amember{
		{"N.md", "[bad](fake.mp3)"},
		{"fake.mp3", strings.Repeat("x", 40)},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	var resp archiveResp
	decodeJSON(t, rec, &resp)
	if resp.Summary.SkippedRefs != 1 {
		t.Fatalf("dry run did not flag the fake audio: %+v", resp.Summary)
	}
}
