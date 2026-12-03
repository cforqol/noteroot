package plugins

import (
	"bytes"
	"log/slog"
	"testing"
)

func debugFixture(t *testing.T, body string) (*fixture, *bytes.Buffer) {
	t.Helper()
	f := newFixture(t, "test", printManifest, `register_command("go", function(args) `+body+` end)`)
	f.ensure(t)
	var buf bytes.Buffer
	h := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	f.plugin(t).log = slog.New(h).With("plugin", "test", "notebook", "work")
	return f, &buf
}

func invocations(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range logLines(t, buf) {
		if l["msg"] == "plugin invocation" {
			out = append(out, l)
		}
	}
	return out
}

func TestTrace_invocationIsLoggedAtDebug(t *testing.T) {
	f, buf := debugFixture(t, `return 1`)
	if _, err := f.run(t, "go", `{}`); err != nil {
		t.Fatal(err)
	}
	lines := invocations(t, buf)
	if len(lines) != 1 {
		t.Fatalf("lines = %s", buf)
	}
	l := lines[0]
	if l["level"] != "DEBUG" || l["what"] != "command go" || l["plugin"] != "test" || l["notebook"] != "work" {
		t.Errorf("line = %v", l)
	}
	if _, ok := l["dur_ms"].(float64); !ok {
		t.Errorf("no duration: %v", l)
	}
	if _, has := l["err"]; has {
		t.Errorf("a call that worked has no err: %v", l)
	}
}

func TestTrace_failedInvocationCarriesItsError(t *testing.T) {
	f, buf := debugFixture(t, `error("boom")`)
	if _, err := f.run(t, "go", `{}`); err == nil {
		t.Fatal("the command should fail")
	}
	lines := invocations(t, buf)
	if len(lines) != 1 || lines[0]["err"] == nil {
		t.Fatalf("lines = %s", buf)
	}
}
