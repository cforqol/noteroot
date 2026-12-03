package plugins

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const printManifest = `
name = "test"
version = "0.1.0"
permissions = []
`

// printFixture loads a plugin whose "go" command runs body, with the
// plugin's logger captured as JSON lines.
func printFixture(t *testing.T, body string) (*fixture, *bytes.Buffer) {
	t.Helper()
	f := newFixture(t, "test", printManifest, `register_command("go", function(args) `+body+` end)`)
	f.ensure(t)
	var buf bytes.Buffer
	f.plugin(t).log = slog.New(slog.NewJSONHandler(&buf, nil)).With("plugin", "test", "notebook", "work")
	return f, &buf
}

func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		m := map[string]any{}
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad log line %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

func TestPrint_logsArgumentsAtInfo(t *testing.T) {
	f, buf := printFixture(t, `print("hello", 42, true)`)
	if _, err := f.run(t, "go", `{}`); err != nil {
		t.Fatal(err)
	}
	lines := logLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("lines = %v", lines)
	}
	l := lines[0]
	if l["level"] != "INFO" || l["msg"] != "print" || l["text"] != "hello\t42\ttrue" || l["plugin"] != "test" {
		t.Errorf("line = %v", l)
	}
	if _, has := l["truncated_bytes"]; has {
		t.Errorf("a short line is not truncated: %v", l)
	}
}

// One print() of a huge string must not become a huge log line.
func TestPrint_longOutputIsTruncated(t *testing.T) {
	// 3-byte runes, so the cut cannot land on a rune boundary by luck.
	f, buf := printFixture(t, `print(string.rep("€", 100000), "tail")`)
	if _, err := f.run(t, "go", `{}`); err != nil {
		t.Fatal(err)
	}
	lines := logLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("want one line, got %d", len(lines))
	}
	text, _ := lines[0]["text"].(string)
	if len(text) > maxPrintLen {
		t.Errorf("logged %d bytes, cap is %d", len(text), maxPrintLen)
	}
	if len(text) < maxPrintLen-utf8.UTFMax {
		t.Errorf("logged only %d bytes of a %d-byte cap", len(text), maxPrintLen)
	}
	if !utf8.ValidString(text) {
		t.Error("truncation split a rune")
	}
	if strings.Contains(text, "tail") {
		t.Error("the tail should have been cut")
	}
	want := float64(300000 + 1 + 4 - len(text))
	if lines[0]["truncated_bytes"] != want {
		t.Errorf("truncated_bytes = %v, want %v", lines[0]["truncated_bytes"], want)
	}
}

// A print() in a tight loop must not flood the log: the first burst is
// kept, the rest dropped with one warning saying so.
func TestPrint_floodIsRateLimited(t *testing.T) {
	f, buf := printFixture(t, `for i = 1, 500 do print("line", i) end`)
	if _, err := f.run(t, "go", `{}`); err != nil {
		t.Fatal(err)
	}
	var prints, warns int
	for _, l := range logLines(t, buf) {
		switch {
		case l["msg"] == "print":
			prints++
		case l["msg"] == "print output dropped: rate limit reached" && l["level"] == "WARN":
			warns++
			if l["limit"] != float64(maxPrintBurst) || l["plugin"] != "test" {
				t.Errorf("warning = %v", l)
			}
		default:
			t.Errorf("unexpected line %v", l)
		}
	}
	if prints != maxPrintBurst || warns != 1 {
		t.Errorf("prints = %d (want %d), warnings = %d (want 1)", prints, maxPrintBurst, warns)
	}

	// A new window starts clean.
	p := f.plugin(t)
	p.mu.Lock()
	p.printWindowStart = time.Now().Add(-2 * printWindow)
	p.mu.Unlock()
	buf.Reset()
	if _, err := f.run(t, "go", `{}`); err != nil {
		t.Fatal(err)
	}
	prints = 0
	for _, l := range logLines(t, buf) {
		if l["msg"] == "print" {
			prints++
		}
	}
	if prints != maxPrintBurst {
		t.Errorf("after the window: prints = %d, want %d", prints, maxPrintBurst)
	}
}
