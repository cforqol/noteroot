package httpapi

import (
	"context"
	"net/http"
	"sync"
	"time"

	"noteroot/internal/objstore"
)

// storageProbeTimeout bounds one capability probe; the server never waits for
// it at start.
const storageProbeTimeout = 20 * time.Second

// probeStore keeps the last capability probe of the configured S3 store
// (#236). The result holds capability names and classified reasons only,
// never an endpoint, a bucket, a key or transport error text.
type probeStore struct {
	mu  sync.Mutex
	res *objstore.Result
	// run serializes probes: a second click or request waits for the one
	// running instead of adding traffic.
	run sync.Mutex
	// started is closed when the start probe ends (nil without S3), so the
	// first use of the store sees its result.
	started chan struct{}
}

func (p *probeStore) get() (objstore.Result, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.res == nil {
		return objstore.Result{}, false
	}
	return *p.res, true
}

func (p *probeStore) set(r objstore.Result) {
	p.mu.Lock()
	p.res = &r
	p.mu.Unlock()
}

// runStorageProbe probes the configured store, records the result and logs
// it: INFO when every capability passes, WARN for a missing one or a store
// that cannot be reached. It reports false, and does nothing, when S3 is not
// configured. The probe removes its own objects.
func (s *Server) runStorageProbe(ctx context.Context) (objstore.Result, bool) {
	if !s.cfg.S3Enabled() {
		return objstore.Result{}, false
	}
	s.probe.run.Lock()
	defer s.probe.run.Unlock()
	addressing := "virtual-host"
	if s.cfg.S3PathStyle {
		addressing = "path"
	}
	st, err := s.openOffsiteStore()
	if err != nil {
		res := objstore.Result{Addressing: addressing, ProbedAt: time.Now().UTC(), Caps: map[objstore.Capability]objstore.CapResult{}}
		for _, c := range objstore.AllCapabilities {
			res.Caps[c] = objstore.CapResult{Reason: "unavailable"}
		}
		s.probe.set(res)
		s.log.Warn("storage capability probe: the store could not be opened", "result", res.String())
		return res, true
	}
	res := objstore.Probe(ctx, st, objstore.ProbeOptions{Addressing: addressing, Timeout: storageProbeTimeout})
	if ctx.Err() != nil {
		// Cancelled (the client left, the server is stopping): the result
		// is partial and must not replace a good one.
		s.log.Debug("storage capability probe cancelled; nothing recorded")
		if prev, ok := s.probe.get(); ok {
			return prev, true
		}
		return res, true
	}
	s.probe.set(res)
	failed := false
	for _, c := range objstore.AllCapabilities {
		if !res.Has(c) {
			failed = true
		}
	}
	if failed {
		s.log.Warn("storage capability probe: a capability is missing, the features that need it stay off", "result", res.String())
	} else {
		s.log.Info("storage capability probe passed", "result", res.String())
	}
	return res, true
}

// startStorageProbe probes in the background at start so a slow or dead
// endpoint never delays the server; without S3 nothing runs.
func (s *Server) startStorageProbe() {
	if !s.cfg.S3Enabled() {
		return
	}
	s.probe.started = make(chan struct{})
	s.encWG.Add(1)
	go func() {
		defer s.encWG.Done()
		defer close(s.probe.started)
		s.runStorageProbe(s.encCtx)
	}()
}

// waitStartProbe lets the first use of the store see the start probe's
// result (the marker is created conditionally only after it passed). It
// waits at most until the probe ends or ctx is done; the probe is bounded.
func (s *Server) waitStartProbe(ctx context.Context) {
	if s.probe.started == nil {
		return
	}
	select {
	case <-s.probe.started:
	case <-ctx.Done():
	}
}

// capabilityOK reports whether the last probe saw c pass. Before any probe,
// or when it failed, nothing counts as supported.
func (s *Server) capabilityOK(c objstore.Capability) bool {
	res, ok := s.probe.get()
	return ok && res.Has(c)
}

// requireCapability gates a feature on a probed capability: nil when the
// probe passed it, else an objstore.ErrCapability naming the feature that
// stays off and why.
func (s *Server) requireCapability(c objstore.Capability, feature string) error {
	res, ok := s.probe.get()
	if !ok {
		return objstore.Result{}.Require(c, feature)
	}
	return res.Require(c, feature)
}

// reprobeS3 handles POST /api/v1/integrations/s3/probe: probe again now (after
// the owner fixed the endpoint or the backend), record and return the result.
//
// Response (200):
//
//	{"ok": true, "probe": {"addressing": "path", "probedAt": "...", "caps": {"put": {"ok": true}, ...}}}
//
// ok is true when every capability passed; without S3 it is false and there
// is no probe.
func (s *Server) reprobeS3(w http.ResponseWriter, r *http.Request) {
	res, ran := s.runStorageProbe(r.Context())
	if !ran {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "S3 not configured"})
		return
	}
	all := true
	for _, c := range objstore.AllCapabilities {
		all = all && res.Has(c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": all, "probe": res})
}
