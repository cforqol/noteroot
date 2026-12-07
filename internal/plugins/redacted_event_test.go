package plugins

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"noteroot/internal/platform"
)

// #207: an event from an encrypted notebook is delivered whole, but the
// plugin runtime never writes its path to a log line.
func TestHookFailureLogOmitsPathOfRedactedEvent(t *testing.T) {
	f := newFixture(t, "test", printManifest, `on("note.write", function(ev) error("boom") end)`)
	f.ensure(t)
	var buf bytes.Buffer
	f.plugin(t).log = slog.New(slog.NewJSONHandler(&buf, nil))

	f.bus.Publish(platform.Event{Type: "note.write", Path: "secret-plans/q4.md", Origin: "http", Redacted: true})
	f.bus.Flush()
	eventually(t, "hook failure logged", func() bool { return strings.Contains(buf.String(), "plugin hook failed") })
	if strings.Contains(buf.String(), "secret-plans") || strings.Contains(buf.String(), "q4.md") {
		t.Fatalf("path leaked into the log: %s", buf.String())
	}

	buf.Reset()
	f.bus.Publish(platform.Event{Type: "note.write", Path: "open.md", Origin: "http"})
	f.bus.Flush()
	eventually(t, "plain event keeps its path", func() bool { return strings.Contains(buf.String(), "open.md") })
}
