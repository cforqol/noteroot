package login

import (
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestStore(idle, max time.Duration) (*Store, *fakeClock) {
	c := &fakeClock{t: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}
	s := NewStore(idle, max)
	s.now = c.now
	return s, c
}

func TestStore_createValidateRevoke(t *testing.T) {
	s, _ := newTestStore(time.Hour, 24*time.Hour)
	tok, err := s.Create()
	if err != nil || len(tok) < 32 {
		t.Fatalf("Create() = %q, %v", tok, err)
	}
	if !s.Valid(tok) {
		t.Fatal("fresh session invalid")
	}
	if s.Valid("") || s.Valid("not-a-session") {
		t.Fatal("unknown token accepted")
	}
	s.Revoke(tok)
	if s.Valid(tok) {
		t.Fatal("revoked session still valid")
	}
	s.Revoke("never existed") // must not panic
}

func TestStore_tokensAreUniqueAndOnlyHashesAreKept(t *testing.T) {
	s, _ := newTestStore(time.Hour, time.Hour)
	a, _ := s.Create()
	b, _ := s.Create()
	if a == b {
		t.Fatal("duplicate tokens")
	}
	for k := range s.sessions {
		if strings.Contains(a, string(k[:])) || len(k) != 32 {
			t.Fatal("store key is not a fixed-size digest")
		}
	}
	if s.Len() != 2 {
		t.Fatalf("Len() = %d", s.Len())
	}
}

func TestStore_idleTimeoutSlides(t *testing.T) {
	s, c := newTestStore(time.Hour, 24*time.Hour)
	tok, _ := s.Create()
	c.advance(50 * time.Minute)
	if !s.Valid(tok) {
		t.Fatal("expired before the idle timeout")
	}
	c.advance(50 * time.Minute) // 100 min since creation, 50 since last use
	if !s.Valid(tok) {
		t.Fatal("use did not extend the idle timeout")
	}
	c.advance(61 * time.Minute)
	if s.Valid(tok) {
		t.Fatal("idle session did not expire")
	}
	if s.Len() != 0 {
		t.Fatal("expired session was kept")
	}
}

func TestStore_absoluteLifetimeCapsASlidingSession(t *testing.T) {
	s, c := newTestStore(time.Hour, 3*time.Hour)
	tok, _ := s.Create()
	for i := 0; i < 5; i++ { // keep it busy: never idle
		c.advance(40 * time.Minute)
		if i < 4 && !s.Valid(tok) {
			t.Fatalf("expired early at step %d", i)
		}
	}
	if s.Valid(tok) {
		t.Fatal("session outlived its absolute lifetime")
	}
}

func TestStore_createSweepsExpired(t *testing.T) {
	s, c := newTestStore(time.Minute, time.Hour)
	_, _ = s.Create()
	_, _ = s.Create()
	c.advance(2 * time.Minute)
	_, _ = s.Create()
	if s.Len() != 1 {
		t.Fatalf("Len() = %d, want only the new session", s.Len())
	}
}

func TestStore_Expiry(t *testing.T) {
	s, c := newTestStore(time.Hour, 3*time.Hour)
	if got := s.MaxAge(); got != 3*time.Hour {
		t.Fatalf("MaxAge() = %v", got)
	}
	_ = c
}
