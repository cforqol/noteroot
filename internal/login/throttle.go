package login

import (
	"sync"
	"time"
)

// Throttle limits failed sign-ins (ADR 0005): perKey failures within the
// window block that client (an IP), and global failures within the window
// block everyone, which caps a guess spread over many addresses. It
// counts failures only, in a sliding window; a success clears that
// client's count but never the global one. The global limit means the
// owner can be locked out for at most one window by an attacker; that is
// the price of not having per-account lockout.
type Throttle struct {
	mu     sync.Mutex
	perKey int
	global int
	window time.Duration
	now    func() time.Time
	fails  map[string][]time.Time
	all    []time.Time
}

// NewThrottle returns a throttle allowing perKey failures per client and
// global failures overall within window.
func NewThrottle(perKey, global int, window time.Duration) *Throttle {
	return &Throttle{perKey: perKey, global: global, window: window, now: time.Now, fails: map[string][]time.Time{}}
}

// prune drops timestamps that have left the window.
func (t *Throttle) prune(ts []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= t.window {
		i++
	}
	return ts[i:]
}

// wait is how long until the oldest failure leaves the window.
func (t *Throttle) wait(ts []time.Time, now time.Time) time.Duration {
	d := t.window - now.Sub(ts[0])
	if d < time.Second {
		return time.Second
	}
	return d
}

// Allow reports whether key may attempt a sign-in now. When it may not,
// retry says how long to wait.
func (t *Throttle) Allow(key string) (ok bool, retry time.Duration) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.all = t.prune(t.all, now)
	if len(t.all) >= t.global {
		return false, t.wait(t.all, now)
	}
	ts := t.prune(t.fails[key], now)
	if len(ts) == 0 {
		delete(t.fails, key)
	} else {
		t.fails[key] = ts
	}
	if len(ts) >= t.perKey {
		return false, t.wait(ts, now)
	}
	return true, 0
}

// Fail records a failed attempt by key.
func (t *Throttle) Fail(key string) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, ts := range t.fails {
		if ts = t.prune(ts, now); len(ts) == 0 {
			delete(t.fails, k)
		} else {
			t.fails[k] = ts
		}
	}
	t.fails[key] = append(t.fails[key], now)
	t.all = append(t.prune(t.all, now), now)
}

// Succeed clears key's failures. The global count is left alone.
func (t *Throttle) Succeed(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.fails, key)
}

// Keys is the number of clients with failures in the window.
func (t *Throttle) Keys() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.fails)
}
