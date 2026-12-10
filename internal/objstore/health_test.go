package objstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestHealth(t *testing.T) (*Health, *fakeClock, *[]bool) {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	var flips []bool
	h := NewHealth(HealthConfig{FailAfter: 3, RecoverAfter: 2, BackoffBase: 5 * time.Second, BackoffMax: 40 * time.Second},
		clk.now, func(readOnly bool) { flips = append(flips, readOnly) })
	return h, clk, &flips
}

func TestHealth_startsHealthy(t *testing.T) {
	h, _, _ := newTestHealth(t)
	if ro, _ := h.ReadOnly(); ro {
		t.Fatal("a new Health must be writable")
	}
}

func TestHealth_flipsOnlyAfterConsecutiveFailures(t *testing.T) {
	h, _, flips := newTestHealth(t)
	h.Report(ErrUnavailable)
	h.Report(ErrTimeout)
	h.Report(nil) // a success resets the run
	h.Report(ErrUnavailable)
	h.Report(ErrUnavailable)
	if ro, _ := h.ReadOnly(); ro {
		t.Fatal("two failures in a row after a success must not flip")
	}
	h.Report(ErrAccessDenied)
	ro, since := h.ReadOnly()
	if !ro || since.IsZero() {
		t.Fatalf("three in a row must flip: ro=%v since=%v", ro, since)
	}
	if len(*flips) != 1 || !(*flips)[0] {
		t.Fatalf("flips = %v, want one transition to read-only", *flips)
	}
}

func TestHealth_ignoresCallerCancelAndNotFound(t *testing.T) {
	h, _, _ := newTestHealth(t)
	for i := 0; i < 10; i++ {
		h.Report(context.Canceled)
		h.Report(context.DeadlineExceeded) // the caller's own deadline is not the store's fault
	}
	if ro, _ := h.ReadOnly(); ro {
		t.Fatal("caller cancellations must not count")
	}
	// A missing key or a refused conditional write is a healthy answer.
	h.Report(ErrUnavailable)
	h.Report(ErrUnavailable)
	h.Report(ErrNotFound)
	h.Report(ErrUnavailable)
	if ro, _ := h.ReadOnly(); ro {
		t.Fatal("not found is a success and resets the run")
	}
}

func readOnlyHealth(t *testing.T) (*Health, *fakeClock, *[]bool) {
	h, clk, flips := newTestHealth(t)
	for i := 0; i < 3; i++ {
		h.Report(ErrUnavailable)
	}
	if ro, _ := h.ReadOnly(); !ro {
		t.Fatal("setup: not read-only")
	}
	return h, clk, flips
}

func TestHealth_recoversOnlyAfterConsecutiveSuccesses(t *testing.T) {
	h, _, flips := readOnlyHealth(t)
	h.Report(nil)
	if ro, _ := h.ReadOnly(); !ro {
		t.Fatal("one success must not recover")
	}
	h.Report(ErrTimeout) // breaks the run
	h.Report(nil)
	if ro, _ := h.ReadOnly(); !ro {
		t.Fatal("a failure resets the success run")
	}
	h.Report(nil)
	if ro, _ := h.ReadOnly(); ro {
		t.Fatal("two successes in a row must recover")
	}
	if len(*flips) != 2 || (*flips)[1] {
		t.Fatalf("flips = %v, want read-only then writable", *flips)
	}
}

func TestHealth_probeBackoffDoublesToTheCapAndResets(t *testing.T) {
	h, clk, _ := readOnlyHealth(t)
	if h.ProbeDue() {
		t.Fatal("not due right after the flip")
	}
	clk.advance(5 * time.Second)
	if !h.ProbeDue() {
		t.Fatal("due after the base backoff")
	}
	waits := []time.Duration{}
	for i := 0; i < 5; i++ {
		before := clk.now()
		h.Report(ErrUnavailable) // a failed probe
		waits = append(waits, h.NextProbe().Sub(before))
		clk.t = h.NextProbe()
	}
	want := []time.Duration{10, 20, 40, 40, 40}
	for i, w := range want {
		if waits[i] != w*time.Second {
			t.Fatalf("backoff %d = %v, want %v (all %v)", i, waits[i], w*time.Second, waits)
		}
	}
	// A success keeps probing soon, so recovery does not wait a long backoff.
	h.Report(nil)
	if got := h.NextProbe().Sub(clk.now()); got != 5*time.Second {
		t.Fatalf("after a success the next probe is in %v, want the base 5s", got)
	}
}

func TestHealth_probeIsNeverDueWhenWritable(t *testing.T) {
	h, clk, _ := newTestHealth(t)
	clk.advance(time.Hour)
	if h.ProbeDue() {
		t.Fatal("a healthy store is not probed")
	}
}

func TestNewHealth_zeroConfigGetsDefaults(t *testing.T) {
	h := NewHealth(HealthConfig{}, nil, nil)
	for i := 0; i < DefaultFailAfter; i++ {
		h.Report(ErrUnavailable)
	}
	if ro, _ := h.ReadOnly(); !ro {
		t.Fatalf("defaults must flip after %d failures", DefaultFailAfter)
	}
}

// --- the decorator ---

type scriptedStore struct {
	Store
	err error
}

func (s scriptedStore) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	return s.err
}
func (s scriptedStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if s.err != nil {
		return nil, s.err
	}
	return io.NopCloser(bytes.NewReader([]byte("x"))), nil
}
func (s scriptedStore) Head(ctx context.Context, key string) (Info, error) { return Info{}, s.err }
func (s scriptedStore) Delete(ctx context.Context, key string) error       { return s.err }
func (s scriptedStore) List(ctx context.Context, prefix, token string, limit int) (Page, error) {
	return Page{}, s.err
}

func TestWithHealth_everyCallReportsItsOutcome(t *testing.T) {
	h, _, _ := newTestHealth(t)
	st := WithHealth(scriptedStore{err: ErrUnavailable}, h)
	ctx := context.Background()
	calls := []func() error{
		func() error { return st.Put(ctx, "a", bytes.NewReader(nil), 0) },
		func() error { _, err := st.Get(ctx, "a"); return err },
		func() error { _, err := st.Head(ctx, "a"); return err },
		func() error { return st.Delete(ctx, "a") },
		func() error { _, err := st.List(ctx, "", "", 1); return err },
	}
	for i, call := range calls {
		if err := call(); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("call %d err = %v: the store's error must pass through unchanged", i, err)
		}
	}
	if ro, _ := h.ReadOnly(); !ro {
		t.Fatal("five failed calls must flip the health")
	}
}

func TestWithHealth_successesPassThroughAndCount(t *testing.T) {
	h, _, _ := newTestHealth(t)
	h.Report(ErrUnavailable)
	h.Report(ErrUnavailable)
	st := WithHealth(scriptedStore{}, h)
	rc, err := st.Get(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	h.Report(ErrUnavailable) // would be the third, but the success reset the run
	if ro, _ := h.ReadOnly(); ro {
		t.Fatal("a successful call must reset the failure run")
	}
}

func TestHealth_failingCallsBeforeAProbeIsDueDoNotPostponeIt(t *testing.T) {
	h, clk, _ := readOnlyHealth(t)
	first := h.NextProbe()
	for i := 0; i < 6; i++ { // cold reads failing while read-only, probe not due yet
		h.Report(ErrUnavailable)
	}
	if got := h.NextProbe(); !got.Equal(first) {
		t.Fatalf("next probe moved from %v to %v by calls that are not probes", first, got)
	}
	clk.advance(5 * time.Second) // now due
	h.Report(ErrUnavailable)     // a failed probe: backs off once
	if got := h.NextProbe().Sub(clk.now()); got != 10*time.Second {
		t.Fatalf("after one failed probe the wait is %v, want 10s", got)
	}
}
