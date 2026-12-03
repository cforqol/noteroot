package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenResourcesFailureIsLoggedWithNotebook(t *testing.T) {
	srv := newGlobalQuotaServer(t, 0, 5000)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(&buf, nil))
	nb, _ := srv.reg.Get("beta")
	blockStateDB(t, nb)

	if _, _, _, err := srv.openResources(context.Background(), nb); err == nil {
		t.Fatal("expected failure")
	}
	out := buf.String()
	for _, want := range []string{`"level":"ERROR"`, `"notebook":"beta"`, "open resources failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}
}

func TestFailExportJobLogsMarkerWriteFailure(t *testing.T) {
	srv := newTestServer(t, "none", nil)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(&buf, nil))
	missing := filepath.Join(t.TempDir(), "does", "not", "exist")
	srv.failExportJob(missing, errors.New("build broke"))
	out := buf.String()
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
	srv.log = slog.New(slog.NewJSONHandler(&buf, nil))
	srv.logExportResult("work", errors.New("tar: broken pipe"))
	srv.logExportResult("work", nil)
	out := buf.String()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, `"notebook":"work"`) || !strings.Contains(out, "broken pipe") {
		t.Errorf("log = %s", out)
	}
}
