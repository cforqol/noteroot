package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"noteroot/internal/config"
)

func TestSlinkUpload_oversizedBodyRefusedBeforeUpstream(t *testing.T) {
	var hits atomic.Int32
	sl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"url":"https://slink.example.com/f/x"}`))
	}))
	defer sl.Close()
	s := newServerWithInteg(t, nil, sl)
	w := integPostMultipart(t, s, "/api/v1/integrations/slink/upload", "big.bin", strings.Repeat("a", maxSlinkBody+(2<<20)))
	if w.Code != http.StatusBadRequest && w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload = %d, want 400/413", w.Code)
	}
	if hits.Load() != 0 {
		t.Error("oversized upload reached the upstream")
	}
}

func TestImport_bodyIsCapped(t *testing.T) {
	old := maxImportUpload
	maxImportUpload = 1 << 10
	t.Cleanup(func() { maxImportUpload = old })
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	for _, target := range []string{"/n/work/import", "/n/work/note/import"} {
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(bytes.Repeat([]byte{1}, 64<<10)))
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s oversized raw body = %d, want 4xx", target, rec.Code)
		}
	}
}

func manyEntryArchive(t *testing.T, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i := 0; i < n; i++ {
		_ = tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("n%d.txt", i), Mode: 0o644, Size: 1})
		_, _ = tw.Write([]byte("x"))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestNoteImport_entryAndSizeCaps(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	post := func() int {
		req := httptest.NewRequest(http.MethodPost, "/n/work/note/import?dry_run=true", bytes.NewReader(manyEntryArchive(t, 20)))
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		return rec.Code
	}
	oldN, oldB := maxNoteArchiveEntries, maxNoteArchiveBytes
	t.Cleanup(func() { maxNoteArchiveEntries, maxNoteArchiveBytes = oldN, oldB })

	maxNoteArchiveEntries = 10
	if got := post(); got != http.StatusRequestEntityTooLarge {
		t.Errorf("too many entries = %d, want 413", got)
	}
	maxNoteArchiveEntries, maxNoteArchiveBytes = oldN, 10
	if got := post(); got != http.StatusRequestEntityTooLarge {
		t.Errorf("too many bytes = %d, want 413", got)
	}
}
