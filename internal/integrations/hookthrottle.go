package integrations

import (
	"sync"
	"time"
)

const (
	// HookFailuresPerMinute is how many bad-signature answers one client
	// may collect on one hook per HookFailureWindow before it is refused.
	HookFailuresPerMinute = 10
	// HookFailureWindow is the sliding window of the failure throttle.
	HookFailureWindow = time.Minute
	// maxThrottleKeys bounds the throttle's memory: with more distinct
	// (client, hook) keys than this in a window an arbitrary entry is
	// dropped to make room.
	maxThrottleKeys = 4096
)

// failureThrottle counts bad-signature answers per key (a client address
// and a hook) in a sliding window. Successful deliveries are never
// recorded, so a legitimate sender is not slowed by someone else's
// guesses unless they share the key.
type failureThrottle struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    func() time.Time
	fails  map[string][]time.Time
}

func newFailureThrottle(limit int, window time.Duration) *failureThrottle {
	return &failureThrottle{limit: limit, window: window, now: time.Now, fails: map[string][]time.Time{}}
}

func (t *failureThrottle) prune(ts []time.Time, now time.Time) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= t.window {
		i++
	}
	return ts[i:]
}

// allow reports whether key may attempt a delivery now; when it may not,
// retry is how long until its oldest failure leaves the window.
func (t *failureThrottle) allow(key string) (bool, time.Duration) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	ts := t.prune(t.fails[key], now)
	if len(ts) == 0 {
		delete(t.fails, key)
		return true, 0
	}
	t.fails[key] = ts
	if len(ts) < t.limit {
		return true, 0
	}
	d := t.window - now.Sub(ts[0])
	if d < time.Second {
		d = time.Second
	}
	return false, d
}

// fail records one bad-signature answer for key.
func (t *failureThrottle) fail(key string) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.fails[key]; !ok && len(t.fails) >= maxThrottleKeys {
		for k, ts := range t.fails {
			if len(t.prune(ts, now)) == 0 {
				delete(t.fails, k)
			}
		}
		for k := range t.fails {
			if len(t.fails) < maxThrottleKeys {
				break
			}
			delete(t.fails, k)
		}
	}
	t.fails[key] = append(t.prune(t.fails[key], now), now)
}

// keys is the number of keys with failures held.
func (t *failureThrottle) keys() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.fails)
}

// HookAllow reports whether a client may POST to a hook now, before any
// signature work. key combines the client address and the hook.
func (m *Manager) HookAllow(key string) (bool, time.Duration) { return m.hookFails.allow(key) }

// HookFail records a bad-signature answer for key.
func (m *Manager) HookFail(key string) { m.hookFails.fail(key) }
