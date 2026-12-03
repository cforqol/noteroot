package git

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

func traceLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		m := map[string]any{}
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad log line %q: %v", sc.Text(), err)
		}
		if m["msg"] == "git" {
			out = append(out, m)
		}
	}
	return out
}

func TestTrace_commandsAreLoggedAtDebug(t *testing.T) {
	dir := initRepo(t)
	buf := traceLog(t, slog.LevelDebug)

	if err := Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	lines := traceLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("lines = %s", buf)
	}
	l := lines[0]
	if l["level"] != "DEBUG" || l["dir"] != dir || l["args"] != "init -q" || l["exit"] != float64(0) {
		t.Errorf("line = %v", l)
	}
	if _, ok := l["dur_ms"].(float64); !ok {
		t.Errorf("no duration: %v", l)
	}
	if _, has := l["err"]; has {
		t.Errorf("a command that worked has no err: %v", l)
	}
}

func TestTrace_failedCommandCarriesItsError(t *testing.T) {
	dir := initRepo(t)
	buf := traceLog(t, slog.LevelDebug)

	if _, err := DiffFile(context.Background(), dir, "a.md", "nope1", "nope2"); err == nil {
		t.Fatal("diff of unknown revisions should fail")
	}
	lines := traceLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("lines = %s", buf)
	}
	l := lines[0]
	if l["err"] == nil || l["exit"] == float64(0) || !strings.HasPrefix(l["args"].(string), "diff nope1 nope2") {
		t.Errorf("line = %v", l)
	}
}

// Every way this package runs git is traced: the flusher's commits,
// history reads, and bundles.
func TestTrace_coversEveryEntryPoint(t *testing.T) {
	dir := initRepo(t)
	buf := traceLog(t, slog.LevelDebug)

	writeFile(t, dir, "a.md", "one")
	f := New(dir, testLogger())
	f.MarkDirty(Op{Action: "write", Path: "a.md", Actor: "alice"})
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LogFile(context.Background(), dir, "a.md", 10, ""); err != nil {
		t.Fatal(err)
	}
	head := gitOut(t, dir, "rev-parse", "HEAD")
	if _, err := GetCommit(context.Background(), dir, head); err != nil {
		t.Fatal(err)
	}
	var bundle bytes.Buffer
	if err := Bundle(context.Background(), dir, &bundle); err != nil {
		t.Fatal(err)
	}

	seen := map[string]bool{}
	for _, l := range traceLines(t, buf) {
		args := strings.Fields(l["args"].(string))
		for _, a := range args {
			seen[a] = true
		}
		if strings.Contains(l["args"].(string), "user.email") {
			t.Errorf("identity flags are noise, not arguments: %v", l)
		}
	}
	for _, sub := range []string{"add", "commit", "status", "log", "show", "bundle"} {
		if !seen[sub] {
			t.Errorf("git %s was not traced: %s", sub, buf)
		}
	}
}

func TestTrace_isDebugOnly(t *testing.T) {
	dir := initRepo(t)
	buf := traceLog(t, slog.LevelInfo)
	if err := Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("logged above debug: %s", buf)
	}
	SetLogger(nil)
	if err := Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
}

func TestTrace_longArgumentsAreClipped(t *testing.T) {
	if got := clipArgs([]string{"commit", "-m", strings.Repeat("x", 2000)}); len(got) > maxTracedArgs+3 {
		t.Errorf("len = %d", len(got))
	}
}
