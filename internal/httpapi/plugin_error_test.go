package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// #136 item 2: a failing plugin command answers with a fixed message.
// The Lua error text carries the plugin's script path; it goes to the log
// under the request's id instead.
func TestPluginCommand_failureAnswersFixedMessageAndLogsDetail(t *testing.T) {
	srv, buf := tracedServer(t, notesFixture(t, map[string]string{"a.md": "hello\n"}))
	dir := writeTestPlugin(t, srv, "boom", "name = \"boom\"\nversion = \"0.1.0\"\npermissions = []\n",
		"register_command(\"fail\", function() error(\"kaboom-detail\") end)\n")
	if rec := doReq(t, srv, http.MethodPost, "/n/work/plugins/reload", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("reload = %d %s", rec.Code, rec.Body)
	}
	buf.Reset()
	rec := doReq(t, srv, http.MethodPost, "/n/work/plugins/boom/commands/fail", `{}`, nil)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"plugin command failed"}` {
		t.Errorf("body = %s", got)
	}
	assertNoLeak(t, "response", rec.Body.String(), "kaboom-detail", dir, "plugin.lua")
	line := lastLineWithMsg(t, buf, "plugin command failed")
	if line["level"] != "ERROR" || line["plugin"] != "boom" || line["command"] != "fail" || line["notebook"] != "work" ||
		line["request_id"] != rec.Header().Get("X-Request-Id") || !strings.Contains(line["err"].(string), "kaboom-detail") {
		t.Errorf("log line = %v", line)
	}
}
