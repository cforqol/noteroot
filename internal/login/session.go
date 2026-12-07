package login

import (
	"crypto/sha256"
	"sync"
	"time"

	"noteroot/internal/lock"
)

// Store holds the login sessions in memory (ADR 0005). A session is an
// opaque random token handed to the browser; the store keeps only its
// SHA-256, so a memory dump or a log line cannot be replayed as a
// cookie. A restart drops every session, which is the only
// "log out everywhere" switch and is deliberate.
type Store struct {
	mu       sync.Mutex
	sessions map[[32]byte]session
	idle     time.Duration
	max      time.Duration
	now      func() time.Time
}

type session struct {
	created  time.Time
	lastSeen time.Time
}

// NewStore returns a store whose sessions expire after idle without use,
// or max after creation, whichever comes first.
func NewStore(idle, max time.Duration) *Store {
	return &Store{sessions: map[[32]byte]session{}, idle: idle, max: max, now: time.Now}
}

// MaxAge is the absolute session lifetime, for the cookie's expiry.
func (s *Store) MaxAge() time.Duration { return s.max }

// Len is the number of live sessions (expired ones are dropped lazily).
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func digest(token string) [32]byte { return sha256.Sum256([]byte(token)) }

// expired reports whether sess is past either limit at t.
func (s *Store) expired(sess session, t time.Time) bool {
	return t.Sub(sess.lastSeen) > s.idle || t.Sub(sess.created) > s.max
}

// Create starts a session and returns its token. It also drops expired
// sessions, so the map cannot grow without bound.
func (s *Store) Create() (string, error) {
	tok, err := lock.NewToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, sess := range s.sessions {
		if s.expired(sess, now) {
			delete(s.sessions, k)
		}
	}
	s.sessions[digest(tok)] = session{created: now, lastSeen: now}
	return tok, nil
}

// Valid reports whether token names a live session and, if so, slides its
// idle timeout. An expired session is removed.
func (s *Store) Valid(token string) bool {
	if token == "" {
		return false
	}
	k := digest(token)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[k]
	if !ok {
		return false
	}
	if s.expired(sess, now) {
		delete(s.sessions, k)
		return false
	}
	sess.lastSeen = now
	s.sessions[k] = sess
	return true
}

// Revoke ends the session named by token; an unknown token is ignored.
func (s *Store) Revoke(token string) {
	k := digest(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, k)
}
