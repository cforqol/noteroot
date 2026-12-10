package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

// Cancel route for a conversion that waits for the object store (#278,
// relates to #276).

// pausedConversion starts an encryption with the store down and waits until
// the job reports paused.
func pausedConversion(t *testing.T) (*Server, func(), *bytes.Buffer) {
	t.Helper()
	return pausedConversionWith(t, nil)
}

// pausedConversionWith runs before first, while writes are still allowed.
func pausedConversionWith(t *testing.T, before func(*Server)) (*Server, func(), *bytes.Buffer) {
	t.Helper()
	srv, f, _ := countedServer(t)
	srv.encParams = fastKDF
	logs := &bytes.Buffer{}
	srv.log = slog.New(slog.NewTextHandler(&drillLogSink{w: logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	nb, _ := srv.reg.Get("work")
	t.Cleanup(func() {
		srv.encCancel()
		srv.encWG.Wait()
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	putNoteReq(t, srv, "a.md", "alpha TOP-SECRET")
	if before != nil {
		before(srv)
	}
	down := true
	f.Inject = func(*http.Request) int {
		if down {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if st := encState(t, srv); st.Job != nil && st.Job.Paused {
			return srv, func() { down = false }, logs
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the conversion never paused")
	return nil, nil, nil
}

func cancelEnc(t *testing.T, srv *Server) (int, encStatus) {
	t.Helper()
	rec := postJSON(t, srv, "/n/work/encryption/cancel", "")
	var st encStatus
	decodeJSON(t, rec, &st)
	return rec.Code, st
}

func TestCancelEncryption_aPausedConversionStopsStaysResumableAndWritesAreAllowed(t *testing.T) {
	srv, storeBack, _ := pausedConversion(t)
	if rr := putNoteReq(t, srv, "x.md", "# x"); rr.Code != http.StatusLocked {
		t.Fatalf("setup: writes must be paused, got %d", rr.Code)
	}
	code, st := cancelEnc(t, srv)
	if code != http.StatusOK || st.Job == nil || st.Job.State != "canceled" || st.Job.Paused {
		t.Fatalf("cancel: %d %+v job %+v", code, st, st.Job)
	}
	if st.Pending != "encrypt" {
		t.Fatalf("the pending marker must stay so the run can be resumed: %+v", st)
	}
	if got := encState(t, srv); got.Job == nil || got.Job.State != "canceled" {
		t.Fatalf("status after cancel: %+v", got.Job)
	}
	storeBack()
	if rr := putNoteReq(t, srv, "x.md", "# x"); rr.Code == http.StatusLocked {
		t.Fatalf("a write after the cancel is still refused: %d %s", rr.Code, rr.Body)
	}
	// resumable: the run finishes with the store back
	rec := postJSON(t, srv, "/n/work/encryption/resume", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	if st := waitJob(t, srv); st.Job == nil || st.Job.State != "done" || st.Pending != "" {
		t.Fatalf("after resume: %+v job %+v", st, st.Job)
	}
	// both the note the run began with and the one written while it was
	// canceled are readable and sealed on disk
	for rel, want := range map[string]string{"a.md": "alpha TOP-SECRET", "x.md": "# x"} {
		rr := httpDo(t, srv, http.MethodGet, "/n/work/raw?path="+rel, "", nil)
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), want) {
			t.Fatalf("%s unreadable after resume: %d %s", rel, rr.Code, rr.Body)
		}
		if raw := rawNote(t, srv, rel); !crypt.IsEncrypted(raw) || strings.Contains(string(raw), "TOP-SECRET") {
			t.Fatalf("%s is not sealed on disk after resume", rel)
		}
	}
}

func TestCancelEncryption_aTokenWithTheCancelScopeReachesNothingElseOfEncryption(t *testing.T) {
	var rw tokenCreated
	srv, _, _ := pausedConversionWith(t, func(srv *Server) {
		rw = issueToken(t, srv, `{"name":"rw","scopes":"encryption:write"}`)
	})
	h := map[string]string{"Authorization": "Bearer " + rw.Token}
	for _, c := range []struct{ method, route string }{
		{http.MethodPost, "enable"}, {http.MethodPost, "disable"}, {http.MethodPost, "unlock"},
		{http.MethodPost, "lock"}, {http.MethodPost, "resume"}, {http.MethodPost, "hide-names"},
		{http.MethodGet, ""}, {http.MethodGet, "estimate"},
	} {
		rec := doReq(t, srv, c.method, "/api/v1/n/work/encryption/"+c.route, `{"password":"`+encPW+`"}`, h)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s encryption/%s through the bearer surface answered %d", c.method, c.route, rec.Code)
		}
	}
	if encState(t, srv).Job == nil || !encState(t, srv).Job.Paused {
		t.Fatal("the conversion must be untouched by the refused calls")
	}
}

func TestCancelEncryption_noConversionIs409AndAnUnknownNotebookIs404(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	if rec := postJSON(t, srv, "/n/work/encryption/cancel", ""); rec.Code != http.StatusConflict {
		t.Fatalf("no conversion: %d %s", rec.Code, rec.Body)
	}
	if rec := postJSON(t, srv, "/n/ghost/encryption/cancel", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown notebook: %d", rec.Code)
	}
}

func TestCancelEncryption_aFinishedJobIsNotCancelable(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	enableEnc(t, srv)
	nb, _ := srv.reg.Get("work")
	t.Cleanup(func() {
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	if rec := postJSON(t, srv, "/n/work/encryption/cancel", ""); rec.Code != http.StatusConflict {
		t.Fatalf("done job: %d %s", rec.Code, rec.Body)
	}
}

func TestCancelEncryption_theBearerRouteNeedsItsScopeAndAnswers404And409(t *testing.T) {
	var ro, rw tokenCreated
	srv, _, _ := pausedConversionWith(t, func(srv *Server) {
		ro = issueToken(t, srv, `{"name":"ro","scopes":"backup:write"}`)
		rw = issueToken(t, srv, `{"name":"rw","scopes":"encryption:write"}`)
	})
	target := "/api/v1/n/work/encryption/cancel"
	if rec := doReq(t, srv, http.MethodPost, target, "", map[string]string{"Authorization": "Bearer " + ro.Token}); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong scope: %d", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodPost, target, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodPost, "/api/v1/n/ghost/encryption/cancel", "", map[string]string{"Authorization": "Bearer " + rw.Token}); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown notebook: %d", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodPost, target, "", map[string]string{"Authorization": "Bearer " + rw.Token}); rec.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, srv, http.MethodPost, target, "", map[string]string{"Authorization": "Bearer " + rw.Token}); rec.Code != http.StatusConflict {
		t.Fatalf("second cancel: %d", rec.Code)
	}
}

func TestCancelEncryption_aServerShutdownIsNotACancel(t *testing.T) {
	srv, _, _ := pausedConversion(t)
	srv.encCancel()
	srv.encWG.Wait()
	st := encState(t, srv)
	if st.Job == nil || st.Job.State != "failed" {
		t.Fatalf("a shutdown ends the run as failed, got %+v", st.Job)
	}
}

func TestCancelEncryption_logsCarryNoNoteNamesOrContent(t *testing.T) {
	srv, _, logs := pausedConversion(t)
	if code, _ := cancelEnc(t, srv); code != http.StatusOK {
		t.Fatalf("cancel: %d", code)
	}
	out := logs.String()
	if !strings.Contains(out, "encryption conversion canceled") || !strings.Contains(out, "notebook=work") {
		t.Fatalf("no cancel log with the slug:\n%s", out)
	}
	for _, leak := range []string{"a.md", "TOP-SECRET", encPW, offsiteSecret} {
		if strings.Contains(out, leak) {
			t.Errorf("the log carries %q", leak)
		}
	}
}

func TestEncManager_aCancelBeforeTheRunRegistersStopsItAtOnce(t *testing.T) {
	m := newEncManager()
	if m.cancel("work") {
		t.Fatal("nothing running: cancel must say so")
	}
	m.tryStart("work", dirEncrypt)
	if !m.cancel("work") {
		t.Fatal("a running job must be cancelable")
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	cctx := m.register("work", ctx)
	select {
	case <-cctx.Done():
	default:
		t.Fatal("the run started after the cancel must see it")
	}
	if !m.userCanceled("work") {
		t.Fatal("the cancel must be remembered as the owner's")
	}
	m.finishCanceled("work")
	if j := m.snapshot("work"); j.State != jobCanceled || j.Paused {
		t.Fatalf("%+v", j)
	}
	if m.busy("work") {
		t.Fatal("a canceled job is not busy")
	}
	if strings.Contains(jobCanceled, " ") {
		t.Fatal("state is a single word")
	}
}
