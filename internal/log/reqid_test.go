package log

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func reqIDLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	h := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	return slog.New(WithRequestIDs(h)), &buf
}

func TestRequestID_roundTrip(t *testing.T) {
	if got := RequestIDFrom(context.Background()); got != "" {
		t.Errorf("empty ctx id = %q", got)
	}
	ctx := WithRequestID(context.Background(), "abc123")
	if got := RequestIDFrom(ctx); got != "abc123" {
		t.Errorf("id = %q", got)
	}
	// An empty id must not mask the parent's.
	if got := RequestIDFrom(WithRequestID(ctx, "")); got != "abc123" {
		t.Errorf("empty id replaced the parent's: %q", got)
	}
}

func TestWithRequestIDs_addsTheIDFromContext(t *testing.T) {
	l, buf := reqIDLogger()
	ctx := WithRequestID(context.Background(), "abc123")
	l.DebugContext(ctx, "traced", "k", "v")
	l.Debug("background")
	l.InfoContext(WithRequestID(context.Background(), ""), "empty")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var m [3]map[string]any
	for i := range m {
		if err := json.Unmarshal([]byte(lines[i]), &m[i]); err != nil {
			t.Fatal(err)
		}
	}
	if m[0]["request_id"] != "abc123" || m[0]["k"] != "v" {
		t.Errorf("request line = %v", m[0])
	}
	for _, i := range []int{1, 2} {
		if _, has := m[i]["request_id"]; has {
			t.Errorf("line %d must carry no request_id (none, never an empty one): %v", i, m[i])
		}
	}
}

// A caller that already names the id explicitly must not get it twice.
func TestWithRequestIDs_noDuplicateKey(t *testing.T) {
	l, buf := reqIDLogger()
	ctx := WithRequestID(context.Background(), "abc123")
	l.InfoContext(ctx, "explicit", "request_id", "abc123")
	if n := strings.Count(buf.String(), `"request_id"`); n != 1 {
		t.Errorf("request_id appears %d times: %s", n, buf)
	}
}

func TestWithRequestIDs_survivesWithAttrsAndGroups(t *testing.T) {
	l, buf := reqIDLogger()
	ctx := WithRequestID(context.Background(), "abc123")
	l.With("feature", "x").WithGroup("g").InfoContext(ctx, "grouped", "a", 1)
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["feature"] != "x" {
		t.Errorf("With attr lost: %v", m)
	}
	// Inside a group the attr lands in the group; it must still be there.
	if g, _ := m["g"].(map[string]any); g["request_id"] != "abc123" || g["a"] != float64(1) {
		t.Errorf("grouped line = %v", m)
	}
}

func TestWithRequestIDs_enabledDelegates(t *testing.T) {
	var buf bytes.Buffer
	h := WithRequestIDs(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if h.Enabled(context.Background(), slog.LevelDebug) || !h.Enabled(context.Background(), slog.LevelError) {
		t.Error("Enabled must follow the wrapped handler")
	}
}
