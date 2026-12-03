package httpapi

import (
	"sync"
	"time"
)

const (
	// warnBurst is how many 4xx request lines one peer may log at Warn
	// per warnWindow before the rest drop to Debug.
	warnBurst  = 20
	warnWindow = time.Minute
	// maxLimiterPeers bounds the limiter's table. Peers past it share one
	// overflow bucket instead of growing it.
	maxLimiterPeers = 1024
	overflowPeer    = "*"
)

// warnLimiter keeps a client that earns a stream of 4xx answers (a
// scanner probing paths, a client in a retry loop) from filling the log
// and the recent-errors ring with Warn lines. It counts per connecting
// peer, the one address a client cannot forge.
type warnLimiter struct {
	mu     sync.Mutex
	now    func() time.Time
	limit  int
	window time.Duration
	peers  map[string]*peerWindow
}

type peerWindow struct {
	start time.Time
	n     int
}

func newWarnLimiter(now func() time.Time, limit int, window time.Duration) *warnLimiter {
	return &warnLimiter{now: now, limit: limit, window: window, peers: map[string]*peerWindow{}}
}

// admit counts one more Warn-level line from peer. ok says it fits in
// the window; firstDrop marks the first one turned away in it;
// suppressed is how many the peer's previous window swallowed, reported
// once, on the first line of the next.
func (l *warnLimiter) admit(peer string) (ok, firstDrop bool, suppressed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	w := l.peers[peer]
	if w == nil {
		// One slot stays free for the overflow bucket.
		if len(l.peers) >= maxLimiterPeers-1 {
			l.sweep(now)
		}
		if len(l.peers) >= maxLimiterPeers-1 {
			peer = overflowPeer
			w = l.peers[peer]
		}
		if w == nil {
			w = &peerWindow{start: now}
			l.peers[peer] = w
		}
	}
	if now.Sub(w.start) >= l.window {
		if w.n > l.limit {
			suppressed = w.n - l.limit
		}
		w.start, w.n = now, 0
	}
	w.n++
	return w.n <= l.limit, w.n == l.limit+1, suppressed
}

// sweep drops peers whose window has ended. A peer that was being
// limited loses its suppressed count with it, which only costs the
// "suppressed=N" hint.
func (l *warnLimiter) sweep(now time.Time) {
	for k, w := range l.peers {
		if now.Sub(w.start) >= l.window {
			delete(l.peers, k)
		}
	}
}

func (l *warnLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.peers)
}
