package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/vault"
)

// staleCopy puts a second object with the bytes of a note under another key,
// as a failed delete after a rename leaves one.
func staleCopy(t *testing.T, srv *Server, from, to string) string {
	t.Helper()
	st, id, err := srv.remoteStore(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ks, _ := objstore.NewKeyspace(id, "work")
	fk, _ := ks.VaultPath(from)
	tk, _ := ks.VaultPath(to)
	rc, err := st.Get(context.Background(), fk)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	b := new(strings.Builder)
	buf := make([]byte, 4096)
	for {
		n, err := rc.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if err := st.Put(context.Background(), tk, strings.NewReader(b.String()), int64(b.Len())); err != nil {
		t.Fatal(err)
	}
	return tk
}

func TestReconcileRoute_removesAStaleObjectAndReportsCounts(t *testing.T) {
	srv, f, _ := countedServer(t)
	srv.reconcileGrace = 0
	putNoteReq(t, srv, "a.md", "# a body")
	srv.hydrateCold(context.Background()) // marks the cache complete
	staleCopy(t, srv, "a.md", "old.md")
	rr := httpDo(t, srv, http.MethodPost, "/n/work/storage/reconcile", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	var got struct{ Referenced, Deleted, Kept, Failed int }
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || got.Deleted != 1 || got.Failed != 0 {
		t.Fatalf("%+v %v %s", got, err, rr.Body)
	}
	if hasKeySuffix(f.Keys(), "/work/vault/old.md") || !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatalf("keys %v", f.Keys())
	}
}

func TestReconcileRoute_withoutTheOptInOrAnIncompleteCacheIs409(t *testing.T) {
	srv, _, _ := countedServer(t)
	srv.reconcileGrace = 0
	putNoteReq(t, srv, "a.md", "# a")
	// no marker yet: the cache was never filled completely
	if rr := httpDo(t, srv, http.MethodPost, "/n/work/storage/reconcile", "", nil); rr.Code != http.StatusConflict {
		t.Fatalf("incomplete: %d %s", rr.Code, rr.Body)
	}
	srv.cfg.S3Notes = false
	if rr := httpDo(t, srv, http.MethodPost, "/n/work/storage/reconcile", "", nil); rr.Code != http.StatusConflict {
		t.Fatalf("opt-out: %d %s", rr.Code, rr.Body)
	}
	if rr := httpDo(t, srv, http.MethodPost, "/n/nope/storage/reconcile", "", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown notebook: %d", rr.Code)
	}
}

func TestReconcileRoute_aStoreThatIsDownAnswers503(t *testing.T) {
	srv, f, _ := countedServer(t)
	srv.reconcileGrace = 0
	putNoteReq(t, srv, "a.md", "# a")
	srv.hydrateCold(context.Background())
	f.Close()
	if rr := httpDo(t, srv, http.MethodPost, "/n/work/storage/reconcile", "", nil); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestStartup_reconcileRunsAfterTheCacheIsFilled(t *testing.T) {
	srv, f, _ := countedServer(t)
	srv.reconcileGrace = 0
	putNoteReq(t, srv, "a.md", "# a body")
	srv.hydrateCold(context.Background())
	staleCopy(t, srv, "a.md", "old.md")
	srv.reconcileStore(context.Background())
	if hasKeySuffix(f.Keys(), "/work/vault/old.md") {
		t.Fatalf("the stale object stayed: %v", f.Keys())
	}
	srv.cfg.S3Notes = false
	srv.reconcileStore(context.Background()) // a no-op without the opt-in
}

func TestStartup_reconcileFailsSoftly(t *testing.T) {
	srv, f, _ := countedServer(t)
	srv.reconcileGrace = 0
	putNoteReq(t, srv, "a.md", "# a")
	srv.hydrateCold(context.Background())
	f.Close()
	srv.reconcileStore(context.Background()) // logs, never panics or hangs
}

func TestReconcileRoute_aYoungObjectIsLeftForALaterRun(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "a.md", "# a body")
	srv.hydrateCold(context.Background())
	staleCopy(t, srv, "a.md", "old.md")
	srv.reconcileGrace = vault.DefaultReconcileGrace
	rr := httpDo(t, srv, http.MethodPost, "/n/work/storage/reconcile", "", nil)
	var got struct{ Deleted, Recent int }
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || got.Deleted != 0 || got.Recent != 1 {
		t.Fatalf("%+v %v %s", got, err, rr.Body)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/old.md") {
		t.Fatal("a young object was removed")
	}
}
