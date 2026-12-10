package httpapi

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/notebooks"
)

func newTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// stoppedServers holds the servers stopBackground already ended.
var stoppedServers sync.Map

// stopBackground ends the work a server left running after New (the start
// probe, index builds, encryption jobs, the git ship timers), so nothing it
// logs lands in a later test's buffer and nothing calls a fake S3 that is
// closing. The package loggers are process-wide (New installs them), so a
// goroutine left behind by one test writes into the log of whichever server
// was built last (#289). Run it as a cleanup registered after the fake S3's
// own, or by a server built after the fake: cleanups run last-in first-out.
func stopBackground(srv *Server) {
	if _, dup := stoppedServers.LoadOrStore(srv, true); dup {
		return
	}
	srv.encCancel()
	srv.encWG.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.waitStartProbe(ctx)
	srv.stopGitShip(ctx)
}

// stopBackgroundOnCleanup registers stopBackground for the end of the test.
func stopBackgroundOnCleanup(t testing.TB, srv *Server) *Server {
	t.Cleanup(func() { stopBackground(srv) })
	return srv
}

func newTestServer(t testing.TB, authMode config.AuthMode, reg *notebooks.Registry) *Server {
	t.Helper()
	if reg == nil {
		var problems []error
		reg, problems = notebooks.Open(t.TempDir())
		if len(problems) != 0 {
			t.Fatalf("notebooks.Open problems: %v", problems)
		}
	}
	cfg := config.Config{
		DataDir:    filepath.Join(t.TempDir(), "data"),
		ListenAddr: ":0",
		LogLevel:   "info",
		AuthMode:   authMode,
	}
	return stopBackgroundOnCleanup(t, New(cfg, newTestLogger(), reg))
}
