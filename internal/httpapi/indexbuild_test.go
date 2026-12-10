package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// buildGate blocks the background build at its n-th note until released,
// so a test can look at the in-progress state deterministically.
type buildGate struct {
	at      int
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBuildGate(at int) *buildGate {
	return &buildGate{at: at, reached: make(chan struct{}), release: make(chan struct{})}
}

func (g *buildGate) hook(done, _ int) {
	if done == g.at {
		g.once.Do(func() { close(g.reached) })
		<-g.release
	}
}

func manyNotes(n int, tag string) map[string]string {
	files := map[string]string{}
	for i := 0; i < n; i++ {
		files[fmt.Sprintf("n%02d.md", i)] = "---\ntags: [" + tag + "]\n---\nbody\n"
	}
	return files
}

func waitFor(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
}

func TestRefreshWithin_fastBuildFinishesInline(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	h, _ := f.c.open(context.Background(), nb)
	st, err := h.RefreshWithin(context.Background(), v, refreshThrottled)
	if err != nil || st.Building {
		t.Fatalf("status %+v err %v, want a finished refresh", st, err)
	}
	if got := hitPaths(t, f, "alpha"); !reflect.DeepEqual(got, []string{"a.md"}) {
		t.Errorf("hits = %v", got)
	}
}

func TestRefreshWithin_slowBuildReportsProgressThenFinishes(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(6, "t"))
	f.c.wait = 20 * time.Millisecond
	g := newBuildGate(3)
	f.c.progressHook = g.hook
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)

	st, err := h.RefreshWithin(ctx, v, refreshThrottled)
	if err != nil || !st.Building {
		t.Fatalf("status %+v err %v, want building", st, err)
	}
	waitFor(t, g.reached)
	st, _ = h.RefreshWithin(ctx, v, refreshThrottled)
	if !st.Building || st.Indexed != 3 || st.Total != 6 {
		t.Errorf("status %+v, want building 3 of 6", st)
	}
	// A second request joins the run instead of starting another.
	close(g.release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err = h.RefreshWithin(ctx, v, refreshThrottled)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Building {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("build never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := hitPaths(t, f, "body"); len(got) != 6 {
		t.Errorf("indexed %d notes, want 6", len(got))
	}
}

func TestRefreshWithin_mutationRefreshWaitsForTheBuild(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(4, "t"))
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

	done := make(chan error, 1)
	go func() { done <- h.Refresh(ctx, v, refreshForce) }()
	select {
	case err := <-done:
		t.Fatalf("forced refresh returned during the build: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(g.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("forced refresh never returned")
	}
}

func TestRefreshWithin_failedBuildReturnsErrorOnceThenRetries(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	boom := errors.New("boom")
	calls := 0
	f.c.update = func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
		calls++
		if calls == 1 {
			return boom
		}
		_, err := idx.Update(ctx, v)
		return err
	}
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	if _, err := h.RefreshWithin(ctx, v, refreshForce); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	st, err := h.RefreshWithin(ctx, v, refreshForce)
	if err != nil || st.Building {
		t.Fatalf("retry: %+v %v", st, err)
	}
	if calls != 2 {
		t.Errorf("update calls = %d, want 2", calls)
	}
}

func TestRefreshWithin_failureAfterTheWaitIsSeenByTheNextPoll(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	f.c.wait = 5 * time.Millisecond
	release := make(chan struct{})
	boom := errors.New("boom")
	var first sync.Once
	f.c.update = func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
		failed := false
		first.Do(func() { <-release; failed = true })
		if failed {
			return boom
		}
		_, err := idx.Update(ctx, v)
		return err
	}
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	if st, _ := h.RefreshWithin(ctx, v, refreshForce); !st.Building {
		t.Fatal("want building")
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		if _, err = h.RefreshWithin(ctx, v, refreshForce); err != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("poll err = %v, want boom", err)
	}
	f.c.wait = 5 * time.Second
	if st, err := h.RefreshWithin(ctx, v, refreshForce); err != nil || st.Building {
		t.Fatalf("after the error: %+v %v, want a clean retry", st, err)
	}
}

func TestIndexCache_dropCancelsARunningBuild(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(6, "t"))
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
	dropped := make(chan struct{})
	go func() { f.c.drop("work"); close(dropped) }()
	time.Sleep(20 * time.Millisecond)
	close(g.release)
	waitFor(t, dropped)

	f.c.wait = 5 * time.Second
	h2, err := f.c.open(ctx, nb)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := h2.RefreshWithin(ctx, v, refreshForce); err != nil || st.Building {
		t.Fatalf("after drop: %+v %v", st, err)
	}
}

func TestRefreshWithin_logsStartMilestonesAndEndWithoutNoteNames(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(8, "secret-tag"))
	lg, buf := captureLogger()
	f.c.log = lg
	f.c.wait = time.Second
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	if _, err := h.RefreshWithin(ctx, v, refreshForce); err != nil {
		t.Fatal(err)
	}
	capturedLogMu.Lock()
	out := buf.String()
	capturedLogMu.Unlock()
	for _, want := range []string{"index build started", "index build finished", `"notebook":"work"`, `"total":8`, `"indexed":8`} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"n00.md", "secret-tag"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaks %q:\n%s", bad, out)
		}
	}
}

func TestListTags_whileBuildingAnswers202WithProgressThenComplete(t *testing.T) {
	files := manyNotes(6, "go")
	srv := newTestServer(t, config.AuthNone, notesFixture(t, files))
	srv.idxc.wait = 20 * time.Millisecond
	g := newBuildGate(4)
	srv.idxc.progressHook = g.hook

	start := time.Now()
	rec := get(t, srv, "/n/work/tags", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if time.Since(start) > time.Second {
		t.Errorf("answered after %v, want under 1 s", time.Since(start))
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("202 without Retry-After")
	}
	waitFor(t, g.reached)
	var prog struct {
		Building bool `json:"building"`
		Indexed  int  `json:"indexed"`
		Total    int  `json:"total"`
	}
	decodeJSON(t, get(t, srv, "/n/work/tags", nil), &prog)
	if !prog.Building || prog.Indexed != 4 || prog.Total != 6 {
		t.Errorf("progress = %+v, want building 4 of 6", prog)
	}
	close(g.release)

	var tags map[string][]string
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec = get(t, srv, "/n/work/tags", nil)
		if rec.Code == http.StatusOK {
			var resp struct {
				Tags map[string][]string `json:"tags"`
			}
			decodeJSON(t, rec, &resp)
			tags = resp.Tags
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still %d at the deadline", rec.Code)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(tags["go"]) != 6 {
		t.Errorf("tags = %v, want go on 6 notes", tags)
	}
}

func TestListTags_buildFailureIs500ThenRetried(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "---\ntags: [go]\n---\n"}))
	calls := 0
	srv.idxc.update = func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
		if calls++; calls == 1 {
			return errors.New("disk on fire")
		}
		_, err := idx.Update(ctx, v)
		return err
	}
	rec := get(t, srv, "/n/work/tags", nil)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "index update failed") {
		t.Fatalf("first: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "disk on fire") {
		t.Error("internal error text leaked to the client")
	}
	if rec := get(t, srv, "/n/work/tags", nil); rec.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRefreshWithin_encryptedNotebookRefreshesInline(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	nb, _ := f.srv.reg.Get("work")
	enc := *nb
	enc.Manifest.Encryption = &notebooks.Encryption{Enabled: true}
	h, err := f.c.open(context.Background(), &enc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	st, err := h.RefreshWithin(context.Background(), v, refreshForce)
	if err != nil || st.Building {
		t.Fatalf("status %+v err %v, want an inline finished refresh", st, err)
	}
}

func TestRefreshWithin_callerGoneStopsWaitingButBuildContinues(t *testing.T) {
	f, v := newCacheFixture(t, manyNotes(4, "t"))
	f.c.wait = time.Minute
	g := newBuildGate(2)
	f.c.progressHook = g.hook
	nb, _ := f.srv.reg.Get("work")
	h, _ := f.c.open(context.Background(), nb)

	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan buildStatus, 1)
	go func() { st, _ := h.RefreshWithin(ctx, v, refreshThrottled); res <- st }()
	waitFor(t, g.reached)
	cancel()
	select {
	case st := <-res:
		if !st.Building {
			t.Errorf("status %+v, want building", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RefreshWithin ignored the cancelled request")
	}
	close(g.release)
	f.c.wait = 5 * time.Second
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := h.RefreshWithin(context.Background(), v, refreshThrottled)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Building {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("build never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := hitPaths(t, f, "body"); len(got) != 4 {
		t.Errorf("indexed %d notes after the caller left, want 4", len(got))
	}
}

// A run that failed while nobody was waiting is reported to the next
// caller, once, and then forgotten.
func TestRefreshWithin_unclaimedFailedRunIsReportedToTheNextCaller(t *testing.T) {
	f, v := newCacheFixture(t, map[string]string{"a.md": "alpha"})
	f.c.wait = 5 * time.Millisecond
	release := make(chan struct{})
	boom := errors.New("boom")
	calls := 0
	f.c.update = func(ctx context.Context, idx *index.Index, v *vault.Vault) error {
		if calls++; calls == 1 {
			<-release
			return boom
		}
		_, err := idx.Update(ctx, v)
		return err
	}
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, _ := f.c.open(ctx, nb)
	if st, _ := h.RefreshWithin(ctx, v, refreshForce); !st.Building {
		t.Fatal("want building")
	}
	h.entry.rm.Lock()
	run := h.entry.run
	h.entry.rm.Unlock()
	close(release)
	waitFor(t, run.done)

	if _, err := h.RefreshWithin(ctx, v, refreshForce); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	f.c.wait = 5 * time.Second
	if st, err := h.RefreshWithin(ctx, v, refreshForce); err != nil || st.Building {
		t.Fatalf("retry: %+v %v", st, err)
	}
}
