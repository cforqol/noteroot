package index

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func traceLog(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() { SetLogger(nil) })
	return &buf
}

func traceLine(t *testing.T, buf *bytes.Buffer, msg string) map[string]any {
	t.Helper()
	var found map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		m := map[string]any{}
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad log line %q: %v", sc.Text(), err)
		}
		if m["msg"] == msg {
			found = m
		}
	}
	if found == nil {
		t.Fatalf("no %q line: %s", msg, buf)
	}
	return found
}

func TestTrace_buildUpdateSearch(t *testing.T) {
	v, idx := buildFixture(t)
	buf := traceLog(t, slog.LevelDebug)
	ctx := context.Background()

	if _, err := idx.Build(ctx, v); err != nil {
		t.Fatal(err)
	}
	b := traceLine(t, buf, "index: build")
	if b["level"] != "DEBUG" || b["vault"] != v.Root() || b["files"] != float64(3) || b["skipped"] != float64(0) {
		t.Errorf("build line = %v", b)
	}
	if _, ok := b["dur_ms"].(float64); !ok {
		t.Errorf("no duration: %v", b)
	}

	writeNote(t, v.Root(), "new.md", "a fresh note\n")
	if _, err := idx.Update(ctx, v); err != nil {
		t.Fatal(err)
	}
	u := traceLine(t, buf, "index: update")
	if u["files"] != float64(4) || u["updated"] != float64(1) || u["deleted"] != float64(0) {
		t.Errorf("update line = %v", u)
	}

	if _, err := idx.Search(ctx, "gardening", 0); err != nil {
		t.Fatal(err)
	}
	s := traceLine(t, buf, "index: search")
	if s["hits"] != float64(1) || s["query_len"] != float64(len("gardening")) {
		t.Errorf("search line = %v", s)
	}
	// What someone searched for is theirs; the trace says how much, not what.
	if strings.Contains(buf.String(), "gardening") {
		t.Errorf("the query text reached the log: %s", buf)
	}
}

func TestTrace_failuresCarryTheError(t *testing.T) {
	v, idx := buildFixture(t)
	buf := traceLog(t, slog.LevelDebug)

	if _, err := idx.Search(context.Background(), `"unbalanced`, 0); err == nil {
		t.Fatal("a malformed query should fail")
	}
	if s := traceLine(t, buf, "index: search"); s["err"] == nil {
		t.Errorf("search line = %v", s)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := idx.Build(ctx, v); err == nil {
		t.Fatal("a cancelled build should fail")
	}
	if b := traceLine(t, buf, "index: build"); b["err"] == nil {
		t.Errorf("build line = %v", b)
	}
	if _, err := idx.Update(ctx, v); err == nil {
		t.Fatal("a cancelled update should fail")
	}
	if u := traceLine(t, buf, "index: update"); u["err"] == nil {
		t.Errorf("update line = %v", u)
	}
}

func TestTrace_isDebugOnly(t *testing.T) {
	v, idx := buildFixture(t)
	buf := traceLog(t, slog.LevelInfo)
	if _, err := idx.Build(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("logged above debug: %s", buf)
	}
	SetLogger(nil)
	if _, err := idx.Build(context.Background(), v); err != nil {
		t.Fatal(err)
	}
}
