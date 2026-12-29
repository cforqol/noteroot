package httpapi

import (
	"context"
	"net/http"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/git"
)

// A user save is committed at once by the flush route (#390), under the real
// action and path, not after the 60 s window and not as "unknown".
func TestGitFlush_commitsPendingSaveNow(t *testing.T) {
	c := newLockClient(t, map[string]string{"h.md": "one\n"})
	dir := vaultWithHistory(t, c.srv)
	hdr := map[string]string{"Origin": "http://example.com"}

	if rec := c.do(http.MethodPut, "/n/work/note?path=h.md", "two\n", hdr); rec.Code >= 300 {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	if s, _ := git.HeadSubject(context.Background(), dir); s == "noteroot: write h.md" {
		t.Fatalf("committed before the flush: %q", s)
	}
	if rec := c.do(http.MethodPost, "/n/work/git/flush", "", hdr); rec.Code != http.StatusNoContent {
		t.Fatalf("flush = %d %s", rec.Code, rec.Body)
	}
	if s, _ := git.HeadSubject(context.Background(), dir); s != "noteroot: write h.md" {
		t.Errorf("head subject = %q, want %q", s, "noteroot: write h.md")
	}
	commits, _, err := git.LogFile(context.Background(), dir, "h.md", 5, "")
	if err != nil || len(commits) != 2 {
		t.Fatalf("history = %d commits, err %v; want 2", len(commits), err)
	}
	// Nothing pending now: a second flush is a no-op, not an empty commit.
	if rec := c.do(http.MethodPost, "/n/work/git/flush", "", hdr); rec.Code != http.StatusNoContent {
		t.Fatalf("second flush = %d", rec.Code)
	}
	if again, _, _ := git.LogFile(context.Background(), dir, "h.md", 5, ""); len(again) != 2 {
		t.Errorf("second flush added a commit: %d", len(again))
	}
}

func TestGitFlush_unknownNotebookAndNothingPendingAreHarmless(t *testing.T) {
	c := newLockClient(t, map[string]string{"h.md": "one\n"})
	hdr := map[string]string{"Origin": "http://example.com"}
	if rec := c.do(http.MethodPost, "/n/nope/git/flush", "", hdr); rec.Code != http.StatusNotFound {
		t.Errorf("unknown notebook = %d, want 404", rec.Code)
	}
	if rec := c.do(http.MethodPost, "/n/work/git/flush", "", hdr); rec.Code != http.StatusNoContent {
		t.Errorf("nothing pending = %d, want 204", rec.Code)
	}
}

func TestGitFlush_refusesACrossOriginRequest(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, openTestRegistry(t, "work"))
	rec := doReq(t, srv, http.MethodPost, "/n/work/git/flush", "", map[string]string{"Origin": "http://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin flush = %d, want 403", rec.Code)
	}
}
