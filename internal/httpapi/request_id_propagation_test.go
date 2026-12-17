package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/git"
	"noteroot/internal/notebooks"
	"noteroot/internal/platform"
)

// logLines returns every JSON log line whose msg is msg.
func logLines(t *testing.T, buf *bytes.Buffer, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	data := lockedBytes(buf)
	for _, l := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		m := map[string]any{}
		if json.Unmarshal(l, &m) == nil && m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}

// tracedServer is a server with an S3 fake whose every layer logs at
// Debug into one buffer.
func tracedServer(t *testing.T, reg *notebooks.Registry) (*Server, *bytes.Buffer) {
	t.Helper()
	l, buf := captureLogger()
	f := newS3Fake(t)
	cfg := config.Config{
		DataDir: t.TempDir(), ListenAddr: ":0", LogLevel: "debug", AuthMode: config.AuthNone,
		S3Endpoint: f.srv.URL, S3Bucket: "testbucket", S3Region: "us-east-1",
		S3AccessKey: "AKIDEXAMPLE", S3SecretKey: "SECRETKEY", S3PathStyle: true,
	}
	srv := stopBackgroundOnCleanup(t, New(cfg, l, reg))
	// The start-up capability probe talks to the fake with no request id;
	// let it finish so its lines cannot land in a test's window.
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelWait()
	srv.waitStartProbe(waitCtx)
	return srv, buf
}

// wantRequestID asserts every line carries the request's own id.
func wantRequestID(t *testing.T, what string, lines []map[string]any, id string) {
	t.Helper()
	if len(lines) == 0 {
		t.Fatalf("no %q trace lines", what)
	}
	for _, l := range lines {
		if l["request_id"] != id {
			t.Errorf("%s trace has request_id %v, want the request's %s: %v", what, l["request_id"], id, l)
		}
	}
}

// #135: the Debug trace of every layer a request reaches carries the
// X-Request-Id of that request, so one id pulls the whole story.
func TestRequestID_reachesIndexGitS3AndPluginTraces(t *testing.T) {
	srv, buf := tracedServer(t, notesFixture(t, map[string]string{"a.md": "---\ntitle: A\n---\n\nhello body\n"}))
	writeTestPlugin(t, srv, "peek", "name = \"peek\"\nversion = \"0.1.0\"\npermissions = [\"note:read\"]\n",
		"register_command(\"go\", function() return true end)\non(\"note.write\", function(ev) end)\n")
	if rec := doReq(t, srv, http.MethodPost, "/n/work/plugins/reload", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("reload = %d %s", rec.Code, rec.Body)
	}

	call := func(method, target, body string) string {
		resetCapturedLog(buf)
		rec := doReq(t, srv, method, target, body, map[string]string{"Content-Type": "application/json"})
		id := rec.Header().Get("X-Request-Id")
		if id == "" {
			t.Fatal("no X-Request-Id")
		}
		return id
	}

	t.Run("index", func(t *testing.T) {
		id := call(http.MethodGet, "/n/work/search?q=hello", "")
		wantRequestID(t, "index: search", logLines(t, buf, "index: search"), id)
		wantRequestID(t, "index: update", logLines(t, buf, "index: update"), id)
	})
	t.Run("git", func(t *testing.T) {
		id := call(http.MethodGet, "/n/work/note/history?path=a.md", "")
		// The git logger is process-wide: a flusher left running by an
		// earlier test can trace into this buffer, so keep only the
		// commands run in this server's own notebook.
		nb, _ := srv.reg.Get("work")
		var own []map[string]any
		for _, l := range logLines(t, buf, "git") {
			if dir, _ := l["dir"].(string); strings.HasPrefix(dir, nb.Layout.Root()) {
				own = append(own, l)
			}
		}
		wantRequestID(t, "git", own, id)
	})
	t.Run("s3 ping", func(t *testing.T) {
		id := call(http.MethodGet, "/api/v1/integrations/s3/test", "")
		wantRequestID(t, "s3 request", logLines(t, buf, "s3 request"), id)
	})
	t.Run("s3 object requests", func(t *testing.T) {
		resetCapturedLog(buf)
		rec := postResource(t, srv, "work", "x.txt", "text/plain", []byte("s3 body"))
		if rec.Code != http.StatusCreated {
			t.Fatalf("upload = %d %s", rec.Code, rec.Body)
		}
		wantRequestID(t, "s3 request (upload)", logLines(t, buf, "s3 request"), rec.Header().Get("X-Request-Id"))
		var raw map[string]any
		decodeJSON(t, rec, &raw)
		sha, _ := raw["sha"].(string)
		id := call(http.MethodGet, "/n/work/resources/"+sha, "")
		wantRequestID(t, "s3 request (get)", logLines(t, buf, "s3 request"), id)
		id = call(http.MethodDelete, "/n/work/resources/"+sha, "")
		wantRequestID(t, "s3 request (delete)", logLines(t, buf, "s3 request"), id)
	})
	t.Run("plugin command", func(t *testing.T) {
		id := call(http.MethodPost, "/n/work/plugins/peek/commands/go", `{}`)
		wantRequestID(t, "plugin invocation", logLines(t, buf, "plugin invocation"), id)
	})
	t.Run("plugin hook fired by a write", func(t *testing.T) {
		id := call(http.MethodPut, "/n/work/note?path=b.md", "---\ntitle: B\n---\n\nbody\n")
		srv.plat.Bus("work").Flush()
		deadline := time.Now().Add(3 * time.Second)
		var lines []map[string]any
		for time.Now().Before(deadline) {
			if lines = logLines(t, buf, "plugin invocation"); len(lines) > 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		wantRequestID(t, "plugin hook invocation", lines, id)
	})
}

// Work no request caused logs no request_id: not an empty one, not a
// stale one.
func TestRequestID_absentFromBackgroundWork(t *testing.T) {
	srv, buf := tracedServer(t, notesFixture(t, map[string]string{"a.md": "hello\n"}))
	nb, _ := srv.reg.Get("work")
	srv.markGitDirty(nb, git.Op{Action: "write", Path: "a.md"})
	resetCapturedLog(buf)
	srv.flushGit()
	lines := logLines(t, buf, "git")
	if len(lines) == 0 {
		t.Fatal("autocommit left no git trace")
	}
	for _, l := range lines {
		if _, has := l["request_id"]; has {
			t.Errorf("background git trace carries a request_id: %v", l)
		}
	}

	resetCapturedLog(buf)
	srv.plat.Bus("work").Publish(platformEvent("note.write", "a.md"))
	srv.plat.Bus("work").Flush()
	time.Sleep(50 * time.Millisecond)
	for _, l := range logLines(t, buf, "plugin invocation") {
		if _, has := l["request_id"]; has {
			t.Errorf("event with no request behind it carries a request_id: %v", l)
		}
	}
}

// The id is taken from the request context and never trusted from a
// header: a client-supplied X-Request-Id is replaced.
func TestRequestID_isServerGeneratedNotClientSupplied(t *testing.T) {
	srv, buf := tracedServer(t, notesFixture(t, map[string]string{"a.md": "hello\n"}))
	req := httptest.NewRequest(http.MethodGet, "/n/work/search?q=hello", nil)
	req.Header.Set("X-Request-Id", "forged\nlevel=ERROR")
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	id := rec.Header().Get("X-Request-Id")
	if strings.Contains(id, "forged") {
		t.Fatalf("client id echoed: %q", id)
	}
	wantRequestID(t, "index: search", logLines(t, buf, "index: search"), id)
}

func platformEvent(typ, path string) platform.Event {
	return platform.Event{Type: typ, Path: path}
}
