package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/resources"
)

func TestUndo_logsOnlyRealFailures(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	buf := captureServerLog(srv)
	ctx := context.Background()

	srv.undo(ctx, "work", "journal abort", nil, "entry", "e1")
	// An abort that finds the entry already settled undid nothing, and
	// lost nothing.
	srv.undo(ctx, "work", "journal abort", resources.ErrBadState, "entry", "e1")
	srv.undo(ctx, "work", "journal abort", fmt.Errorf("abort: %w", resources.ErrEntryNotFound), "entry", "e1")
	if len(lockedBytes(buf)) != 0 {
		t.Fatalf("nothing failed, nothing should be logged: %s", lockedBytes(buf))
	}

	signed := &url.Error{Op: "Delete", URL: "https://s3.example.com/b/k?X-Amz-Signature=SIGSECRET", Err: errors.New("EOF")}
	srv.undo(ctx, "work", "blob delete", signed, "sha", "abc")
	line := lastLine(buf)
	if line["level"] != "WARN" || line["msg"] != "resource cleanup failed" ||
		line["step"] != "blob delete" || line["notebook"] != "work" || line["sha"] != "abc" {
		t.Errorf("log line = %v", line)
	}
	if _, has := line["request_id"]; has {
		t.Errorf("no request, no request_id: %v", line)
	}
	assertNoLeak(t, "log", string(lockedBytes(buf)), "SIGSECRET")

	var withID context.Context
	RequestID(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { withID = r.Context() })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	srv.undo(withID, "work", "journal abort", errors.New("database is closed"), "entry", "e2")
	if line := lastLine(buf); line["request_id"] == nil || line["request_id"] == "" || line["entry"] != "e2" {
		t.Errorf("log line = %v", line)
	}
}

// A corrupted upload is rejected and its blob removed. When the store
// refuses the removal the answer is still 422, but the orphan it leaves
// must be on record.
func TestUploadResource_failedBlobCleanupIsLogged(t *testing.T) {
	f := newS3Fake(t)
	srv := newS3Server(t, resourceFixture(t), f, nil)
	buf := captureServerLog(srv)
	f.mu.Lock()
	f.failDelete = true
	f.mu.Unlock()

	content := []byte("bytes mangled in transit")
	req := httptest.NewRequest(http.MethodPost, "/n/work/resources?filename=x.txt", bytes.NewReader(content))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-Content-SHA256", strings.Repeat("0", 64))
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	assertLogged(t, buf, `"level":"WARN"`, "resource cleanup failed", `"step":"blob delete"`,
		`"notebook":"work"`, `"sha":"`+shaHex(content)+`"`, `"request_id":"`)
}
