package objstore

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// Defaults for HealthConfig (ADR 0007, failure behaviour).
const (
	DefaultFailAfter    = 3
	DefaultRecoverAfter = 2
	DefaultBackoffBase  = 5 * time.Second
	DefaultBackoffMax   = 5 * time.Minute
)

// HealthConfig tunes the read-only switch. Zero fields take the defaults.
type HealthConfig struct {
	// FailAfter is how many failed calls in a row put the store read-only.
	FailAfter int
	// RecoverAfter is how many successful calls in a row bring it back.
	RecoverAfter int
	// BackoffBase and BackoffMax bound the wait between probes while
	// read-only: it doubles after each failed probe.
	BackoffBase, BackoffMax time.Duration
}

// Health is the read-only switch of a store (#231): it flips to read-only
// after FailAfter consecutive failures and back only after RecoverAfter
// consecutive successes, so a flapping store does not flap the app. Every
// call through WithHealth reports here; while read-only a background probe
// reports too, at an exponentially backed off pace.
type Health struct {
	cfg      HealthConfig
	now      func() time.Time
	onChange func(readOnly bool)

	mu       sync.Mutex
	readOnly bool
	since    time.Time
	fails    int
	oks      int
	backoff  time.Duration
	probeAt  time.Time
}

// NewHealth returns a writable Health. now defaults to time.Now; onChange (may
// be nil) is called on every flip, without the lock held.
func NewHealth(cfg HealthConfig, now func() time.Time, onChange func(readOnly bool)) *Health {
	if cfg.FailAfter <= 0 {
		cfg.FailAfter = DefaultFailAfter
	}
	if cfg.RecoverAfter <= 0 {
		cfg.RecoverAfter = DefaultRecoverAfter
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = DefaultBackoffBase
	}
	if cfg.BackoffMax < cfg.BackoffBase {
		cfg.BackoffMax = max(DefaultBackoffMax, cfg.BackoffBase)
	}
	if now == nil {
		now = time.Now
	}
	return &Health{cfg: cfg, now: now, onChange: onChange}
}

// failure reports whether err says the store itself is not working. A
// missing key or a refused conditional write is a healthy answer; a caller's
// own cancellation or deadline says nothing about the store.
func failure(err error) (isFailure, counts bool) {
	switch {
	case err == nil:
		return false, true
	case errors.Is(err, ErrUnavailable), errors.Is(err, ErrTimeout), errors.Is(err, ErrAccessDenied):
		return true, true
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false, false
	default:
		return false, true // not found, exists, bad key: the store answered
	}
}

// Report records the outcome of one call to the store (or of a probe).
func (h *Health) Report(err error) {
	bad, counts := failure(err)
	if !counts {
		return
	}
	h.mu.Lock()
	flipped := false
	now := h.now()
	if bad {
		h.oks = 0
		h.fails++
		if !h.readOnly && h.fails >= h.cfg.FailAfter {
			h.readOnly, h.since, flipped = true, now, true
			h.backoff = h.cfg.BackoffBase
		} else if h.readOnly && !now.Before(h.probeAt) {
			// The probe was due: this failure is a failed probe. Failing
			// calls before that (cold reads) neither back off nor postpone it.
			h.backoff = min(h.backoff*2, h.cfg.BackoffMax)
			h.probeAt = now.Add(h.backoff)
		}
		if flipped {
			h.probeAt = now.Add(h.backoff)
		}
	} else {
		h.fails = 0
		if h.readOnly {
			h.oks++
			if h.oks >= h.cfg.RecoverAfter {
				h.readOnly, h.since, h.oks, flipped = false, time.Time{}, 0, true
			} else {
				h.probeAt = now.Add(h.cfg.BackoffBase)
			}
		}
	}
	ro, cb := h.readOnly, h.onChange
	h.mu.Unlock()
	if flipped && cb != nil {
		cb(ro)
	}
}

// ReadOnly reports whether writes are refused, and since when.
func (h *Health) ReadOnly() (bool, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readOnly, h.since
}

// ProbeDue reports whether a read-only store should be probed now.
func (h *Health) ProbeDue() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readOnly && !h.now().Before(h.probeAt)
}

// NextProbe is when the next probe is due (zero while writable).
func (h *Health) NextProbe() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.readOnly {
		return time.Time{}
	}
	return h.probeAt
}

// healthStore reports the outcome of every call to h.
type healthStore struct {
	Store
	h *Health
}

// WithHealth wraps st so every call reports its outcome to h. Errors pass
// through unchanged. The wrapper does not offer ConditionalPutter: run the
// store start check on the bare store.
func WithHealth(st Store, h *Health) Store { return healthStore{Store: st, h: h} }

func (s healthStore) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	err := s.Store.Put(ctx, key, r, size)
	s.h.Report(err)
	return err
}

func (s healthStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := s.Store.Get(ctx, key)
	s.h.Report(err)
	return rc, err
}

func (s healthStore) Head(ctx context.Context, key string) (Info, error) {
	info, err := s.Store.Head(ctx, key)
	s.h.Report(err)
	return info, err
}

func (s healthStore) Delete(ctx context.Context, key string) error {
	err := s.Store.Delete(ctx, key)
	s.h.Report(err)
	return err
}

func (s healthStore) List(ctx context.Context, prefix, token string, limit int) (Page, error) {
	pg, err := s.Store.List(ctx, prefix, token, limit)
	s.h.Report(err)
	return pg, err
}
