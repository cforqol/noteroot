package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"noteroot/internal/objstore"
)

// errStorageReadOnly refuses a note write while the object store has been
// failing (#231). It carries no store detail: the client gets a stable code
// and the banner says the rest.
var errStorageReadOnly = errors.New("storage is read-only")

const storageReadOnlyMsg = "the object store is not working; notes can still be read and saving is paused until it is back"

// storageProbeEvery is how often the probe loop looks at the clock; the
// health state decides whether a probe is actually due.
var storageProbeEvery = time.Second

// onStorageHealthChange logs a flip of the read-only switch. Only the new
// state is logged: never an endpoint, a bucket or a key.
func (s *Server) onStorageHealthChange(readOnly bool) {
	if readOnly {
		s.log.Warn("note storage is read-only: the object store keeps failing; notes can be read, writes are refused until it recovers")
		return
	}
	s.log.Warn("note storage is writable again: the object store recovered")
}

// storeFailed reports whether err is the object store itself failing (the
// classes the read-only switch counts), as opposed to a caller's cancellation
// or a bad path.
func storeFailed(err error) bool {
	return errors.Is(err, objstore.ErrUnavailable) || errors.Is(err, objstore.ErrTimeout) ||
		errors.Is(err, objstore.ErrAccessDenied)
}

// storageGate refuses a write fast, without a store call, while the notes
// store is read-only.
func (s *Server) storageGate() error {
	if ro, _ := s.storeHealth.ReadOnly(); ro {
		return errStorageReadOnly
	}
	return nil
}

// probeStorage checks a read-only notes store when its backoff has elapsed.
// The listing goes through the health wrapper, so its outcome counts like
// any call; a failure to even open the store counts too (remoteStore reports
// it). Without the opt-in it does nothing.
func (s *Server) probeStorage(ctx context.Context) {
	if !s.noteRemoteEnabled() || !s.storeHealth.ProbeDue() {
		return
	}
	st, _, err := s.remoteStore(ctx)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, objstore.DefaultWriteTimeout)
	defer cancel()
	_, _ = st.List(cctx, "", "", 1)
}

// storageProbeLoop runs until the server stops.
func (s *Server) storageProbeLoop(ctx context.Context) {
	tick := time.NewTicker(storageProbeEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.probeStorage(ctx)
		}
	}
}

// storageStatus handles GET /api/v1/storage/status: whether notes are in the
// object store and whether they are read-only now. It makes no store call, so
// the banner can poll it while the store is down.
//
// Response (200):
//
//	{"notes": {"enabled": true, "readOnly": true, "since": 1700000000, "nextProbe": 1700000005}}
//
// since and nextProbe are Unix seconds, 0 while writable.
func (s *Server) storageStatus(w http.ResponseWriter, r *http.Request) {
	ro, since := s.storeHealth.ReadOnly()
	enabled := s.noteRemoteEnabled()
	var sinceUnix, nextUnix int64
	if enabled && ro {
		sinceUnix, nextUnix = since.Unix(), s.storeHealth.NextProbe().Unix()
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": map[string]any{
		"enabled":   enabled,
		"readOnly":  enabled && ro,
		"since":     sinceUnix,
		"nextProbe": nextUnix,
	}})
}
