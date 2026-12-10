package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenResourcesFailureIsLoggedWithNotebook(t *testing.T) {
	srv := newGlobalQuotaServer(t, 0, 5000)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(lockedWriter{&buf}, nil))
	nb, _ := srv.reg.Get("beta")
	blockStateDB(t, nb)

	if _, _, _, err := srv.openResources(context.Background(), nb); err == nil {
		t.Fatal("expected failure")
	}
	out := string(lockedBytes(&buf))
	for _, want := range []string{`"level":"ERROR"`, `"notebook":"beta"`, "open resources failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}
}

func TestFailExportJobLogsMarkerWriteFailure(t *testing.T) {
	srv := newTestServer(t, "none", nil)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(lockedWriter{&buf}, nil))
	missing := filepath.Join(t.TempDir(), "does", "not", "exist")
	srv.failExportJob(missing, errors.New("build broke"))
	out := string(lockedBytes(&buf))
	if !strings.Contains(out, "export job failed") || !strings.Contains(out, "could not record export error") {
		t.Errorf("expected both the job failure and the marker-write failure, got: %s", out)
	}
}

func TestFailExportJobHappyPathWritesMarker(t *testing.T) {
	srv := newTestServer(t, "none", nil)
	dir := t.TempDir()
	srv.failExportJob(dir, errors.New("build broke"))
	b, err := os.ReadFile(filepath.Join(dir, exportErrorName))
	// The marker is served to the client: it names the failure, not its cause.
	if err != nil || string(b) != "export failed" {
		t.Errorf("marker = %q, %v", b, err)
	}
}

func TestStreamedExportFailureIsLogged(t *testing.T) {
	srv := newTestServer(t, "none", nil)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(lockedWriter{&buf}, nil))
	srv.logExportResult("work", errors.New("tar: broken pipe"))
	srv.logExportResult("work", nil)
	out := string(lockedBytes(&buf))
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"notebook":"work"`) || !strings.Contains(out, "broken pipe") {
		t.Errorf("log = %s", out)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("client went away") }

// The HTML export streams a zip after the headers are out, so a failure
// while finishing it cannot change the status; it must still be logged.
func TestCloseExportZipLogsFailure(t *testing.T) {
	srv := newTestServer(t, "none", nil)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(lockedWriter{&buf}, nil))

	zw := zip.NewWriter(failingWriter{})
	srv.closeExportZip(zw, "work")
	out := string(lockedBytes(&buf))
	for _, want := range []string{`"level":"WARN"`, `"notebook":"work"`, "export: zip not finished"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}

	resetCapturedLog(&buf)
	srv.closeExportZip(zip.NewWriter(io.Discard), "work")
	if out := lockedBytes(&buf); len(out) != 0 {
		t.Errorf("a clean close logged: %s", out)
	}
}
