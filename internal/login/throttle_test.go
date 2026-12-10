package login

import (
	"fmt"
	"testing"
	"time"
)

func newTestThrottle() (*Throttle, *fakeClock) {
	c := &fakeClock{t: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
	th := NewThrottle(5, 30, time.Minute)
	th.now = c.now
	return th, c
}

func TestThrottle_perKeyLimit(t *testing.T) {
	th, _ := newTestThrottle()
	for i := 0; i < 5; i++ {
		if ok, _ := th.Allow("1.2.3.4"); !ok {
			t.Fatalf("blocked after %d failures", i)
		}
		th.Fail("1.2.3.4")
	}
	ok, retry := th.Allow("1.2.3.4")
	if ok || retry <= 0 || retry > time.Minute {
		t.Fatalf("Allow after 5 failures = %v, %v", ok, retry)
	}
	if ok, _ := th.Allow("5.6.7.8"); !ok {
		t.Fatal("another client was blocked by someone else's failures")
	}
}

func TestThrottle_windowSlides(t *testing.T) {
	th, c := newTestThrottle()
	for i := 0; i < 5; i++ {
		th.Fail("a")
		c.advance(10 * time.Second)
	}
	// Oldest failure is 50s old, so 10s remain.
	ok, retry := th.Allow("a")
	if ok || retry < 9*time.Second || retry > 11*time.Second {
		t.Fatalf("Allow = %v, %v; want blocked for ~10s", ok, retry)
	}
	c.advance(11 * time.Second)
	if ok, _ := th.Allow("a"); !ok {
		t.Fatal("still blocked after the oldest failure left the window")
	}
}

func TestThrottle_successClearsTheKeyOnly(t *testing.T) {
	th, _ := newTestThrottle()
	for i := 0; i < 4; i++ {
		th.Fail("a")
		th.Fail("b")
	}
	th.Succeed("a")
	th.Fail("a")
	if ok, _ := th.Allow("a"); !ok {
		t.Fatal("success did not reset the per-key count")
	}
	th.Fail("b")
	if ok, _ := th.Allow("b"); ok {
		t.Fatal("b should be blocked (5 failures)")
	}
}

func TestThrottle_globalLimitCoversManyClients(t *testing.T) {
	th, _ := newTestThrottle()
	for i := 0; i < 30; i++ {
		th.Fail(fmt.Sprintf("10.0.0.%d", i)) // one failure each: no key trips
	}
	ok, retry := th.Allow("192.0.2.1")
	if ok || retry <= 0 {
		t.Fatalf("a fresh client got through a distributed guess: %v, %v", ok, retry)
	}
}

func TestThrottle_successDoesNotClearTheGlobalCount(t *testing.T) {
	th, _ := newTestThrottle()
	for i := 0; i < 30; i++ {
		th.Fail(fmt.Sprintf("10.0.0.%d", i))
	}
	th.Succeed("10.0.0.1")
	if ok, _ := th.Allow("x"); ok {
		t.Fatal("one success reset the global limit")
	}
}

func TestThrottle_forgetsIdleKeys(t *testing.T) {
	th, c := newTestThrottle()
	th.Fail("a")
	th.Fail("b")
	c.advance(2 * time.Minute)
	th.Fail("c")
	if n := th.Keys(); n != 1 {
		t.Fatalf("Keys() = %d, want only the live one", n)
	}
}
