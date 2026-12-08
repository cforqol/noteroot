package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/notebooks"
)

type tagsAnswer struct {
	Tags     map[string][]string `json:"tags"`
	Building bool                `json:"building"`
	Indexed  int                 `json:"indexed"`
	Total    int                 `json:"total"`
}

// pollTags asks for the tags until the answer is a 200 and returns it.
func pollTags(t *testing.T, srv *Server) tagsAnswer {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec := get(t, srv, "/n/work/tags", nil)
		if rec.Code == http.StatusOK {
			var out tagsAnswer
			decodeJSON(t, rec, &out)
			return out
		}
		if rec.Code != http.StatusAccepted || time.Now().After(deadline) {
			t.Fatalf("tags: %d %s", rec.Code, rec.Body)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTags_encryptedNotebookAnswers202WithProgressThenComplete(t *testing.T) {
	srv := encServer(t, manyNotes(6, "go"))
	enableEnc(t, srv)
	srv.idxc.wait = 20 * time.Millisecond
	g := newBuildGate(4)
	srv.idxc.progressHook = g.hook

	rec := get(t, srv, "/n/work/tags", nil)
	if rec.Code != http.StatusAccepted || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("first: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	waitFor(t, g.reached)
	var prog tagsAnswer
	decodeJSON(t, get(t, srv, "/n/work/tags", nil), &prog)
	if !prog.Building || prog.Indexed != 4 || prog.Total != 6 {
		t.Errorf("progress = %+v, want building 4 of 6", prog)
	}
	close(g.release)
	if got := pollTags(t, srv); len(got.Tags["go"]) != 6 {
		t.Errorf("tags = %v, want go on 6 notes", got.Tags)
	}
}

func TestLock_duringAnEncryptedBuildCancelsItAndFreesTheIndex(t *testing.T) {
	srv := encServer(t, manyNotes(6, "go"))
	enableEnc(t, srv)
	srv.idxc.wait = 20 * time.Millisecond
	g := newBuildGate(3)
	srv.idxc.progressHook = g.hook

	if rec := get(t, srv, "/n/work/tags", nil); rec.Code != http.StatusAccepted {
		t.Fatalf("first: %d", rec.Code)
	}
	waitFor(t, g.reached)

	locked := make(chan int, 1)
	go func() { locked <- postJSON(t, srv, "/n/work/encryption/lock", "").Code }()
	select {
	case code := <-locked:
		t.Fatalf("lock returned %d while the build was still running", code)
	case <-time.After(50 * time.Millisecond):
	}
	close(g.release) // the held build sees its cancelled context and stops
	select {
	case code := <-locked:
		if code != http.StatusOK {
			t.Fatalf("lock: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lock never returned")
	}
	srv.idxc.mu.Lock()
	n := len(srv.idxc.enc)
	srv.idxc.mu.Unlock()
	if n != 0 {
		t.Errorf("%d encrypted index sessions survive the lock", n)
	}
	rec := get(t, srv, "/n/work/tags", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "go") {
		t.Errorf("locked tags: %d %s, want empty", rec.Code, rec.Body)
	}

	// Unlock and ask again: a new build equal to a scan of the vault.
	srv.idxc.progressHook = nil
	if rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("unlock: %d %s", rec.Code, rec.Body)
	}
	if got := pollTags(t, srv); len(got.Tags["go"]) != 6 {
		t.Errorf("tags after unlock = %v, want go on 6 notes", got.Tags)
	}
}

func TestRefreshWithin_encryptedMutationRefreshWaitsForTheBuild(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(4, "t"))
	f.c.wait = 10 * time.Millisecond
	g := newBuildGate(2)
	f.c.progressHook = g.hook
	nb, _ := f.srv.reg.Get("work")
	enc := *nb
	enc.Manifest.Encryption = &notebooks.Encryption{Enabled: true}
	ctx := context.Background()
	h, err := f.c.open(ctx, &enc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	if st, _ := h.RefreshWithin(ctx, v, refreshForce); !st.Building {
		t.Fatal("want building")
	}
	waitFor(t, g.reached)
	done := make(chan error, 1)
	go func() { done <- h.Refresh(ctx, v, refreshForce) }()
	select {
	case err := <-done:
		t.Fatalf("forced refresh returned during the build: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(g.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A build stopped because its notebook was dropped is routine, not a
// failure: it must not log at ERROR.
func TestIndexCache_droppedBuildIsNotLoggedAsAFailure(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(4, "t"))
	l, buf := captureLogger()
	f.c.log = l
	f.c.wait = 10 * time.Millisecond
	g := newBuildGate(2)
	f.c.progressHook = g.hook
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	if st, _ := h.RefreshWithin(ctx, v, refreshThrottled); !st.Building {
		t.Fatal("want building")
	}
	waitFor(t, g.reached)
	go func() { time.Sleep(30 * time.Millisecond); close(g.release) }()
	f.c.drop("work")
	capturedLogMu.Lock()
	out := append([]byte(nil), buf.Bytes()...)
	capturedLogMu.Unlock()
	if bytes.Contains(out, []byte(`"level":"ERROR"`)) || !bytes.Contains(out, []byte("index build cancelled")) {
		t.Errorf("log:\n%s", out)
	}
}

func TestRefresh_encryptedRunThatCannotOpenItsIndexReportsTheError(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	enc := *nb
	enc.Manifest.Encryption = &notebooks.Encryption{Enabled: true}
	ctx := context.Background()
	h, err := f.c.open(ctx, &enc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := enc
	broken.Layout = notebooks.NewLayout(file)
	h.nb = &broken
	if err := h.Refresh(ctx, v, refreshForce); err == nil {
		t.Fatal("want an error from a run that cannot open its index")
	}
}
