package httpapi

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"noteroot/internal/config"
)

const secretPath = "/srv/secret-data/notebooks/work/upload.part"

// failingBody yields data[:n], then fails the way a file read does: with
// an error whose text is a server path.
type failingBody struct {
	data []byte
	n    int
	off  int
}

func (f *failingBody) Read(p []byte) (int, error) {
	if f.off >= f.n {
		return 0, &fs.PathError{Op: "read", Path: secretPath, Err: errors.New("input/output error")}
	}
	c := copy(p, f.data[f.off:f.n])
	f.off += c
	return c, nil
}

func randomString(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func failingPost(target string, archive []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPost, target, io.NopCloser(&failingBody{data: archive, n: len(archive) / 2}))
	req.Header.Set("Content-Type", "application/gzip")
	return req
}

// #136 item 1: a failed read of an uploaded archive says "read failed",
// never the error's own text, which for a file-backed reader is a path.
// The detail goes to the log under the request's id.
func TestImport_readErrorsDoNotEchoServerPaths(t *testing.T) {
	big := randomString(t, 200_000)
	sha := strings.Repeat("c", 64)
	for _, tc := range []struct {
		name, target string
		files        map[string]string
	}{
		{"notebook import", "/n/work/import", map[string]string{"big.md": big}},
		{"note archive import", "/n/work/note/import", map[string]string{"big.md": big}},
		{"resource blob (dry run)", "/n/work/import?dry_run=true", map[string]string{
			"resources.json":   `[{"sha":"` + sha + `","filename":"x.bin","mime":"application/octet-stream"}]`,
			"resources/" + sha: big,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "# A"}))
			buf := captureServerLog(srv)
			rec := httptest.NewRecorder()
			srv.http.Handler.ServeHTTP(rec, failingPost(tc.target, buildTarGzOrdered(t, orderedKeys(tc.files), tc.files)))

			if !strings.Contains(rec.Body.String(), "read failed") {
				t.Fatalf("no read failure reported (status %d): %s", rec.Code, rec.Body)
			}
			assertNoLeak(t, "response", rec.Body.String(), secretPath, "secret-data", "input/output")
			var logged bool
			for _, l := range logLines(t, buf, "import: archive read failed") {
				logged = true
				if l["level"] != "WARN" || l["request_id"] != rec.Header().Get("X-Request-Id") ||
					!strings.Contains(l["err"].(string), secretPath) || l["notebook"] != "work" {
					t.Errorf("log line = %v", l)
				}
			}
			if !logged {
				t.Errorf("the detail never reached the log: %s", buf)
			}
		})
	}
}

func orderedKeys(m map[string]string) []string {
	// resources.json first so the blob's manifest entry is known.
	var out []string
	if _, ok := m["resources.json"]; ok {
		out = append(out, "resources.json")
	}
	for k := range m {
		if k != "resources.json" {
			out = append(out, k)
		}
	}
	return out
}

func TestImportJob_chunkReadErrorDoesNotEchoServerPaths(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "# A"}))
	buf := captureServerLog(srv)
	var job struct {
		ID string `json:"id"`
	}
	decodeJSON(t, createImportJobReq(t, srv, "work"), &job)

	req := httptest.NewRequest(http.MethodPatch, "/n/work/import/jobs/"+job.ID,
		io.NopCloser(&failingBody{data: bytes.Repeat([]byte("x"), 10), n: 5}))
	req.Header.Set("X-Noteroot-Offset", "0")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError || strings.TrimSpace(rec.Body.String()) != `{"error":"read failed"}` {
		t.Errorf("status %d body %s", rec.Code, rec.Body)
	}
	assertNoLeak(t, "response", rec.Body.String(), secretPath, "secret-data")
	line := lastLineWithMsg(t, buf, "read failed")
	if line["level"] != "ERROR" || line["request_id"] != rec.Header().Get("X-Request-Id") ||
		!strings.Contains(line["err"].(string), secretPath) {
		t.Errorf("log line = %v", line)
	}
}

func lastLineWithMsg(t *testing.T, buf *bytes.Buffer, msg string) map[string]any {
	t.Helper()
	lines := logLines(t, buf, msg)
	if len(lines) == 0 {
		t.Fatalf("no %q line: %s", msg, buf)
	}
	return lines[len(lines)-1]
}

func TestArchiveFault_keepsFormatTextAndPublicCause(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	r := httptest.NewRequest(http.MethodPost, "/n/work/import", nil)
	if got := srv.archiveFault(r, "not a gzip archive", io.ErrUnexpectedEOF); got != "not a gzip archive: unexpected EOF" {
		t.Errorf("format error = %q", got)
	}
	enospc := &fs.PathError{Op: "write", Path: secretPath, Err: syscall.ENOSPC}
	if got := srv.archiveFault(r, "read failed", enospc); got != "read failed: no space left on device" {
		t.Errorf("enospc = %q", got)
	}
}
