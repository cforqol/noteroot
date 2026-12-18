package integrations

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"noteroot/internal/platform"
	"noteroot/internal/plugins"
)

// Hook is one live inbound webhook. Verification and the write both
// run in the caller's request (no queue): the sender is already
// blocked on its own HTTP round trip, and the write path is the same
// one plugins use — identity minting, index, git, audit, event bus —
// with hook attribution so the chain depth keeps climbing and the
// bus's limit terminates a careless echo.
type Hook struct {
	cfg   InboundConfig
	slug  string
	store plugins.NoteStore
	log   *slog.Logger

	mu     sync.Mutex
	secret string

	now     func() time.Time
	replayM sync.Mutex
	seen    map[string]time.Time // signature -> when it can no longer be replayed
}

const (
	// TimestampWindow is how far X-Noteroot-Timestamp may be from the
	// server clock, either way, and how long a signature is remembered.
	TimestampWindow = 5 * time.Minute
	// maxSeenSignatures bounds the replay set. When it is full of live
	// entries a new timestamped delivery is refused rather than
	// admitted unchecked.
	maxSeenSignatures = 4096
)

func newHook(cfg InboundConfig, slug string, store plugins.NoteStore, log *slog.Logger) *Hook {
	return &Hook{cfg: cfg, slug: slug, store: store, log: log, now: time.Now, seen: map[string]time.Time{}}
}

func (h *Hook) setSecret(s string) {
	h.mu.Lock()
	h.secret = s
	h.mu.Unlock()
}

func (h *Hook) getSecret() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.secret
}

// Handle verifies the signature over body and writes the note. sig is
// the X-Noteroot-Signature (or X-Hub-Signature-256) header value;
// depth is the X-Noteroot-Depth header (0 when absent — a fresh
// external sender starts a fresh chain).
func (h *Hook) Handle(ctx context.Context, body []byte, sig string, depth int) (string, error) {
	return h.HandleTimestamped(ctx, body, sig, "", depth)
}

// HandleTimestamped is Handle for a request that may carry
// X-Noteroot-Timestamp. With a non-empty timestamp the signature is over
// "<timestamp>.<body>", the timestamp must be within TimestampWindow of
// the server clock, and the same signature is refused a second time
// within that window. With none, the body-only signature is checked as
// before and there is no replay protection.
func (h *Hook) HandleTimestamped(ctx context.Context, body []byte, sig, timestamp string, depth int) (string, error) {
	secret := h.getSecret()
	if secret == "" {
		// Inert until a secret is set: report not-found so an
		// unconfigured endpoint stays indistinguishable from a
		// typo'd name.
		return "", ErrHookNotFound
	}
	if timestamp == "" {
		if !Verify(secret, body, sig) {
			return "", ErrBadSignature
		}
	} else {
		if !VerifyTimestamped(secret, timestamp, body, sig) {
			return "", ErrBadSignature
		}
		if err := h.admitTimestamped(timestamp, sig); err != nil {
			return "", err
		}
	}
	if depth >= platform.DefaultMaxDepth {
		// The write's event would land past the bus limit: this is
		// an echo loop that survived one hop too many. Reject the
		// content rather than let spam accumulate.
		return "", ErrDepthExceeded
	}

	existing := ""
	if h.cfg.Mode != "replace" {
		if cur, err := h.store.Read(ctx, h.cfg.Path); err == nil {
			existing = cur
		} else if !isNotFound(err) {
			return "", err
		}
	}
	content := string(body)
	if h.cfg.Mode != "replace" {
		var b strings.Builder
		b.WriteString(existing)
		if existing != "" {
			if !strings.HasSuffix(existing, "\n") {
				b.WriteString("\n")
			}
			b.WriteString("\n---\n\n")
		}
		b.WriteString("### ")
		b.WriteString(time.Now().UTC().Format(time.RFC3339))
		b.WriteString("\n\n")
		b.WriteString(string(body))
		content = b.String()
	}

	actor := "hook:" + h.cfg.Name
	err := h.store.Write(ctx, plugins.WriteRequest{
		Actor:   actor,
		Origin:  actor,
		Depth:   depth + 1,
		Path:    h.cfg.Path,
		Content: content,
	})
	if err != nil {
		return "", err
	}
	return h.cfg.Path, nil
}

// admitTimestamped applies the clock window and the replay set to a
// delivery whose signature already verified. An unparseable timestamp
// is ErrBadSignature (it counts toward the throttle); an out-of-window
// one is ErrStaleTimestamp; a repeat or a full set is ErrReplay.
func (h *Hook) admitTimestamped(timestamp, sig string) error {
	secs, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return ErrBadSignature
	}
	now := h.now()
	ts := time.Unix(secs, 0)
	if d := now.Sub(ts); d > TimestampWindow || d < -TimestampWindow {
		return ErrStaleTimestamp
	}
	h.replayM.Lock()
	defer h.replayM.Unlock()
	for k, exp := range h.seen {
		if !exp.After(now) {
			delete(h.seen, k)
		}
	}
	if _, dup := h.seen[sig]; dup {
		return ErrReplay
	}
	if len(h.seen) >= maxSeenSignatures {
		return ErrReplay
	}
	h.seen[sig] = ts.Add(TimestampWindow + time.Second)
	return nil
}

func isNotFound(err error) bool {
	// plugins.ErrNotFound is the store's missing-path sentinel; the
	// adapter maps vault.ErrNotFound onto it.
	return err == plugins.ErrNotFound
}
