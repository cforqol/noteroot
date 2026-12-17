package integrations

import (
	"strconv"
	"testing"
	"time"
)

func TestHook_replaySetExpiresAndIsBounded(t *testing.T) {
	h := newHook(InboundConfig{}, "work", nil, nil)
	base := time.Unix(1_700_000_000, 0)
	h.now = func() time.Time { return base }
	ts := strconv.FormatInt(base.Unix(), 10)

	if !h.admitTimestamped(ts, "sig-a") {
		t.Fatal("first admit refused")
	}
	if h.admitTimestamped(ts, "sig-a") {
		t.Error("replay admitted")
	}
	// Once the window has passed, the timestamp itself is stale, and
	// the entry is pruned.
	h.now = func() time.Time { return base.Add(TimestampWindow + 2*time.Second) }
	if h.admitTimestamped(ts, "sig-a") {
		t.Error("stale timestamp admitted")
	}
	h.admitTimestamped(strconv.FormatInt(base.Add(TimestampWindow).Unix(), 10), "sig-b")
	h.replayM.Lock()
	_, kept := h.seen["sig-a"]
	h.replayM.Unlock()
	if kept {
		t.Error("expired entry not pruned")
	}

	// Bounded: a full set of live entries refuses more.
	h.now = func() time.Time { return base }
	h.seen = map[string]time.Time{}
	for i := 0; i < maxSeenSignatures; i++ {
		if !h.admitTimestamped(ts, "s"+strconv.Itoa(i)) {
			t.Fatalf("admit %d refused", i)
		}
	}
	if h.admitTimestamped(ts, "overflow") {
		t.Error("set grew past its bound")
	}
}

func TestFailureThrottle_windowAndBound(t *testing.T) {
	th := newFailureThrottle(3, time.Minute)
	now := time.Unix(1_700_000_000, 0)
	th.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if ok, _ := th.allow("k"); !ok {
			t.Fatalf("blocked early at %d", i)
		}
		th.fail("k")
	}
	if ok, retry := th.allow("k"); ok || retry < time.Second {
		t.Errorf("allow = %v, %v", ok, retry)
	}
	if ok, _ := th.allow("other"); !ok {
		t.Error("other key blocked")
	}
	now = now.Add(time.Minute)
	if ok, _ := th.allow("k"); !ok {
		t.Error("still blocked after the window")
	}
	for i := 0; i < maxThrottleKeys*2; i++ {
		th.fail("key" + strconv.Itoa(i))
	}
	if n := th.keys(); n > maxThrottleKeys {
		t.Errorf("keys = %d, want <= %d", n, maxThrottleKeys)
	}
}
