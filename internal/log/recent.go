package log

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Entry is one captured log record: just enough to show "what broke
// recently" in a diagnostics bundle, not a full structured-log replay.
type Entry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
	// Attrs are the record's own and its logger's With(...) attributes
	// (err, notebook, path, request_id, ...), flattened to strings with
	// group names as dotted prefixes. Without them an entry such as
	// "backup sweep: create failed" never said why or for which notebook.
	Attrs map[string]string `json:"attrs,omitempty"`
}

// MaxAttrValueLen caps each captured attribute value so one huge value
// (a panic stack, say) cannot dominate the bounded ring.
const MaxAttrValueLen = 1024

// Recent is a fixed-size, thread-safe ring buffer of the most recent
// Warn-or-above log records, independent of wherever the logger
// otherwise writes (stdout JSON in production). Oldest entries are
// overwritten once it fills, so memory use is bounded regardless of
// how long the process runs.
type Recent struct {
	mu      sync.Mutex
	entries []Entry
	next    int
	filled  bool
}

// DefaultRecentCapacity is used when NewRecent is given a non-positive
// capacity.
const DefaultRecentCapacity = 200

// NewRecent allocates a ring buffer holding up to capacity entries.
func NewRecent(capacity int) *Recent {
	if capacity <= 0 {
		capacity = DefaultRecentCapacity
	}
	return &Recent{entries: make([]Entry, capacity)}
}

func (r *Recent) add(e Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[r.next] = e
	r.next++
	if r.next == len(r.entries) {
		r.next = 0
		r.filled = true
	}
}

// Snapshot returns the captured entries, oldest first. The returned
// slice is a copy: safe to use after further log records arrive.
func (r *Recent) Snapshot() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.filled {
		out := make([]Entry, r.next)
		copy(out, r.entries[:r.next])
		return out
	}
	out := make([]Entry, len(r.entries))
	n := copy(out, r.entries[r.next:])
	copy(out[n:], r.entries[:r.next])
	return out
}

// Tee wraps an existing slog.Handler so every record still reaches it
// completely unchanged, while every Warn-or-above record is also
// captured into recent. A nil recent makes Tee a no-op passthrough.
func Tee(h slog.Handler, recent *Recent) slog.Handler {
	return &ringHandler{Handler: h, recent: recent}
}

type ringHandler struct {
	slog.Handler
	recent *Recent
	prefix string            // open group names, "a.b."
	attrs  map[string]string // accumulated With(...) attrs
}

func flatten(dst map[string]string, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		p := prefix
		if a.Key != "" {
			p += a.Key + "."
		}
		for _, g := range a.Value.Group() {
			flatten(dst, p, g)
		}
		return
	}
	if a.Key == "" {
		return
	}
	v := a.Value.String()
	if len(v) > MaxAttrValueLen {
		v = v[:MaxAttrValueLen] + "..."
	}
	dst[prefix+a.Key] = v
}

func (h *ringHandler) Handle(ctx context.Context, r slog.Record) error {
	if h.recent != nil && r.Level >= slog.LevelWarn {
		e := Entry{Time: r.Time, Level: r.Level.String(), Message: r.Message}
		if len(h.attrs) > 0 || r.NumAttrs() > 0 {
			e.Attrs = make(map[string]string, len(h.attrs)+r.NumAttrs())
			for k, v := range h.attrs {
				e.Attrs[k] = v
			}
			r.Attrs(func(a slog.Attr) bool { flatten(e.Attrs, h.prefix, a); return true })
		}
		h.recent.add(e)
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs/WithGroup must keep teeing into the same Recent: slog
// calls these to derive the handler a .With(...)'d or grouped Logger
// actually logs through, and losing the tee there would silently stop
// capturing most real call sites (anything using a derived logger).
func (h *ringHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	merged := make(map[string]string, len(h.attrs)+len(attrs))
	for k, v := range h.attrs {
		merged[k] = v
	}
	for _, a := range attrs {
		flatten(merged, h.prefix, a)
	}
	return &ringHandler{Handler: h.Handler.WithAttrs(attrs), recent: h.recent, prefix: h.prefix, attrs: merged}
}

func (h *ringHandler) WithGroup(name string) slog.Handler {
	return &ringHandler{Handler: h.Handler.WithGroup(name), recent: h.recent, prefix: h.prefix + name + ".", attrs: h.attrs}
}
