package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/config"
)

func TestTransfer_stagingIsOwnerOnly(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	nb, _ := srv.reg.Get("work")

	var created map[string]any
	rec := createExportJobReq(t, srv, "work")
	decodeJSON(t, rec, &created)
	id := created["id"].(string)
	waitExportJobDone(t, srv, "work", id)
	dir := exportJobDir(nb, id)
	for path, want := range map[string]os.FileMode{
		dir:                                   0o700,
		filepath.Join(dir, exportArchiveName): 0o600,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", filepath.Base(path), got, want)
		}
	}

	imp := uploadInChunks(t, srv, "work", buildTarGz(t, map[string]string{"n.md": "x"}), 64)
	idir := importJobDir(nb, imp)
	for path, want := range map[string]os.FileMode{
		idir:                                0o700,
		filepath.Join(idir, importDataName): 0o600,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", filepath.Base(path), got, want)
		}
	}
}

// An encrypted notebook's export is plaintext on disk, so it must not
// outlive its first full download.
func TestExportJob_encryptedExportDeletedAfterDownload(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "secret"})
	enableEnc(t, srv)
	var created map[string]any
	decodeJSON(t, createExportJobReq(t, srv, "work"), &created)
	id := created["id"].(string)
	if info := waitExportJobDone(t, srv, "work", id); info.Status != "done" {
		t.Fatalf("job = %+v", info)
	}
	if dl := downloadExportJobReq(t, srv, "work", id, ""); dl.Code != http.StatusOK {
		t.Fatalf("download = %d", dl.Code)
	}
	if dl := downloadExportJobReq(t, srv, "work", id, ""); dl.Code != http.StatusNotFound {
		t.Errorf("second download = %d, want 404 (file removed)", dl.Code)
	}
}

func TestExportJob_plainExportSurvivesDownload(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	var created map[string]any
	decodeJSON(t, createExportJobReq(t, srv, "work"), &created)
	id := created["id"].(string)
	waitExportJobDone(t, srv, "work", id)
	for i := 0; i < 2; i++ {
		if dl := downloadExportJobReq(t, srv, "work", id, ""); dl.Code != http.StatusOK {
			t.Fatalf("download %d = %d", i, dl.Code)
		}
	}
}

// brokenWriter fails every write after limit bytes, like a client that
// dropped the connection mid-download.
type brokenWriter struct {
	http.ResponseWriter
	limit, n int
}

func (b *brokenWriter) Write(p []byte) (int, error) {
	if b.n+len(p) > b.limit {
		k := b.limit - b.n
		b.n = b.limit
		return k, errors.New("broken pipe")
	}
	b.n += len(p)
	return b.ResponseWriter.Write(p)
}

// An interrupted download of an encrypted notebook's export must leave the
// archive in place so it can be fetched again; only a full one deletes it.
func TestExportJob_encryptedExportSurvivesInterruptedDownload(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "secret"})
	enableEnc(t, srv)
	var created map[string]any
	decodeJSON(t, createExportJobReq(t, srv, "work"), &created)
	id := created["id"].(string)
	if info := waitExportJobDone(t, srv, "work", id); info.Status != "done" {
		t.Fatalf("job = %+v", info)
	}
	req := httptest.NewRequest(http.MethodGet, "/n/work/export/jobs/"+id+"/download", nil)
	srv.http.Handler.ServeHTTP(&brokenWriter{ResponseWriter: httptest.NewRecorder(), limit: 8}, req)
	if dl := downloadExportJobReq(t, srv, "work", id, ""); dl.Code != http.StatusOK {
		t.Fatalf("retry after interrupted download = %d, want 200", dl.Code)
	}
	if dl := downloadExportJobReq(t, srv, "work", id, ""); dl.Code != http.StatusNotFound {
		t.Errorf("after full download = %d, want 404", dl.Code)
	}
}

// A request cancelled before the handler finishes never deletes.
func TestExportJob_encryptedExportSurvivesCancelledRequest(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "secret"})
	enableEnc(t, srv)
	var created map[string]any
	decodeJSON(t, createExportJobReq(t, srv, "work"), &created)
	id := created["id"].(string)
	waitExportJobDone(t, srv, "work", id)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/n/work/export/jobs/"+id+"/download", nil).WithContext(ctx)
	srv.http.Handler.ServeHTTP(httptest.NewRecorder(), req)
	if dl := downloadExportJobReq(t, srv, "work", id, ""); dl.Code != http.StatusOK {
		t.Errorf("after cancelled request = %d, want 200", dl.Code)
	}
}
