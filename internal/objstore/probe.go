package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
)

// Capability is one thing a backend may or may not do.
type Capability string

// The portable subset (every backend must pass these) and the one optional
// capability. No feature relies on versioning or object lock at all.
const (
	CapPut               Capability = "put"
	CapGet               Capability = "get"
	CapHead              Capability = "head"
	CapDelete            Capability = "delete"
	CapListV2            Capability = "list-v2"
	CapConditionalWrites Capability = "conditional-writes"
)

// AllCapabilities lists every probed capability, in probe order.
var AllCapabilities = []Capability{CapPut, CapGet, CapHead, CapDelete, CapListV2, CapConditionalWrites}

// CapResult is the outcome for one capability. Reason is a short
// classification ("access denied", "unavailable", ...), never an error
// string from the transport, so it cannot carry a URL or credential.
type CapResult struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// Result is what Probe found.
type Result struct {
	// Addressing is the configured style ("path" or "virtual-host"), as
	// given in ProbeOptions. The probe's requests use it, so a wrong style
	// shows up as failed capabilities.
	Addressing string                   `json:"addressing,omitempty"`
	ProbedAt   time.Time                `json:"probedAt"`
	Caps       map[Capability]CapResult `json:"caps"`
}

// Has reports whether c was probed and passed.
func (r Result) Has(c Capability) bool { return r.Caps[c].OK }

// Require returns nil when c passed, else an ErrCapability naming the
// feature that stays off and why.
func (r Result) Require(c Capability, feature string) error {
	if r.Has(c) {
		return nil
	}
	why := r.Caps[c].Reason
	if why == "" {
		why = "not probed"
	}
	return fmt.Errorf("%w: %s is off because the storage backend does not support %s (%s)", ErrCapability, feature, c, why)
}

// String is a one-line summary safe for logs.
func (r Result) String() string {
	parts := make([]string, 0, len(r.Caps))
	for _, c := range AllCapabilities {
		cr, ok := r.Caps[c]
		switch {
		case !ok:
		case cr.OK:
			parts = append(parts, string(c)+"=ok")
		default:
			parts = append(parts, string(c)+"=FAIL("+cr.Reason+")")
		}
	}
	return "addressing=" + r.Addressing + " " + strings.Join(parts, " ")
}

// ProbeOptions tunes Probe.
type ProbeOptions struct {
	// Addressing is recorded in the result as given.
	Addressing string
	// Prefix is the key prefix for probe objects; default "probe".
	Prefix string
	// Timeout bounds the whole probe; default 30s.
	Timeout time.Duration
}

// Probe exercises s with a few tiny objects under a unique prefix and
// reports which capabilities work. It always removes what it wrote, even
// when ctx is cancelled midway, and never returns transport error text.
func Probe(ctx context.Context, s Store, o ProbeOptions) Result {
	if o.Prefix == "" {
		o.Prefix = "probe"
	}
	if o.Timeout <= 0 {
		o.Timeout = 30 * time.Second
	}
	res := Result{Addressing: o.Addressing, ProbedAt: time.Now().UTC(), Caps: map[Capability]CapResult{}}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	dir := o.Prefix + "/" + hex.EncodeToString(id) + "/"
	keyA, keyB := dir+"a", dir+"cond"

	pctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	defer func() {
		// Cleanup must survive a cancelled probe context.
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer ccancel()
		left := 0
		if err := s.Delete(cctx, keyA); err != nil {
			left++
		}
		if err := s.Delete(cctx, keyB); err != nil {
			left++
		}
		if left > 0 {
			// A user without delete rights leaves them; say so, so the owner
			// can remove the probe prefix by hand.
			slog.WarnContext(ctx, "objstore probe: test objects could not be removed", "up_to", left, "prefix", o.Prefix)
		}
	}()

	body := []byte("noteroot-probe")
	if err := s.Put(pctx, keyA, bytes.NewReader(body), int64(len(body))); err != nil {
		res.Caps[CapPut] = CapResult{Reason: reasonOf(err)}
		res.Caps[CapGet] = CapResult{Reason: "needs put"}
		res.Caps[CapHead] = CapResult{Reason: "needs put"}
	} else {
		res.Caps[CapPut] = CapResult{OK: true}
		res.Caps[CapGet] = probeGet(pctx, s, keyA, body)
		res.Caps[CapHead] = probeHead(pctx, s, keyA, int64(len(body)))
	}
	havePut := res.Caps[CapPut].OK
	res.Caps[CapListV2] = probeList(pctx, s, dir, keyA, havePut)
	res.Caps[CapConditionalWrites] = probeConditional(pctx, s, keyB, body, havePut)

	// Delete last, then check the object is gone.
	if err := s.Delete(pctx, keyA); err != nil {
		res.Caps[CapDelete] = CapResult{Reason: reasonOf(err)}
	} else if _, err := s.Head(pctx, keyA); havePut && !errors.Is(err, ErrNotFound) {
		res.Caps[CapDelete] = CapResult{Reason: "object still there"}
	} else {
		res.Caps[CapDelete] = CapResult{OK: true}
	}
	for _, c := range AllCapabilities {
		if cr := res.Caps[c]; !cr.OK {
			slog.WarnContext(ctx, "objstore probe: capability missing", "capability", string(c), "reason", cr.Reason)
		} else {
			slog.DebugContext(ctx, "objstore probe: capability ok", "capability", string(c))
		}
	}
	slog.InfoContext(ctx, "objstore probe finished", "result", res.String())
	return res
}

func probeGet(ctx context.Context, s Store, key string, want []byte) CapResult {
	rc, err := s.Get(ctx, key)
	if err != nil {
		return CapResult{Reason: reasonOf(err)}
	}
	got, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || !bytes.Equal(got, want) {
		return CapResult{Reason: "wrong content"}
	}
	return CapResult{OK: true}
}

func probeHead(ctx context.Context, s Store, key string, size int64) CapResult {
	info, err := s.Head(ctx, key)
	if err != nil {
		return CapResult{Reason: reasonOf(err)}
	}
	if info.Size != size {
		return CapResult{Reason: "wrong size"}
	}
	return CapResult{OK: true}
}

func probeList(ctx context.Context, s Store, dir, key string, havePut bool) CapResult {
	if !havePut {
		return CapResult{Reason: "needs put"}
	}
	pg, err := s.List(ctx, dir, "", 10)
	if err != nil {
		return CapResult{Reason: reasonOf(err)}
	}
	for _, it := range pg.Items {
		if it.Key == key {
			return CapResult{OK: true}
		}
	}
	return CapResult{Reason: "listing does not show a new object"}
}

// probeConditional needs the second conditional write to be refused: a
// backend that ignores the header overwrites silently and must not pass.
func probeConditional(ctx context.Context, s Store, key string, body []byte, havePut bool) CapResult {
	cp, ok := s.(ConditionalPutter)
	if !ok {
		return CapResult{Reason: "not implemented by this store"}
	}
	if !havePut {
		return CapResult{Reason: "needs put"}
	}
	if err := cp.PutIfAbsent(ctx, key, bytes.NewReader(body), int64(len(body))); err != nil {
		return CapResult{Reason: reasonOf(err)}
	}
	err := cp.PutIfAbsent(ctx, key, bytes.NewReader(body), int64(len(body)))
	switch {
	case errors.Is(err, ErrExists):
		return CapResult{OK: true}
	case err == nil:
		return CapResult{Reason: "backend ignores the condition and overwrites"}
	default:
		return CapResult{Reason: reasonOf(err)}
	}
}

// reasonOf classifies err without ever using its text.
func reasonOf(err error) string {
	switch {
	case errors.Is(err, ErrAccessDenied):
		return "access denied"
	case errors.Is(err, ErrNotFound):
		return "not found"
	case errors.Is(err, ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, ErrUnsupported):
		return "not supported"
	case errors.Is(err, ErrExists):
		return "already exists"
	case errors.Is(err, ErrUnavailable):
		return "unavailable"
	default:
		return "unexpected response"
	}
}
