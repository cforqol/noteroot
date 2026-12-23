package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"noteroot/internal/diskspace"
	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
)

// The move of the notes from the object store back to this server's disks
// (#359): an external-mode server whose store holds the notes.

const (
	toLocPlan  = "/api/v1/storage/to-local/plan"
	toLocStart = "/api/v1/storage/to-local/start"
	backStore  = "0000000000000000000000000000abcd"
	gib        = int64(1) << 30
)

type backEnv struct {
	*localEnv
	id     string
	second string // the live attachment that exists only in the store
	writes atomic.Int64
	free   atomic.Int64
	probed sync.Map
}

// newBackEnv: notes served from the store (S3Notes), the store seeded with a
// changed note, a note only it has, trash, two live attachments, store-only
// material (git, backups) and an object no notebook could hold; the disk
// holds an older index.md, the identical rest and a note of its own.
func newBackEnv(t *testing.T) *backEnv {
	t.Helper()
	e := &backEnv{localEnv: newLocalEnv(t), id: backStore, second: shaHex([]byte("second picture"))}
	e.srv.cfg.S3Notes = true
	e.free.Store(100 * gib)
	e.srv.diskProbe = func(path string) (diskspace.Usage, error) {
		e.probed.Store(path, true)
		return diskspace.Usage{FreeBytes: uint64(e.free.Load()), Device: 1}, nil
	}
	st := e.srv.offsiteTestStore(t)
	put := func(key, body string) {
		t.Helper()
		if err := st.Put(context.Background(), key, strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		objstore.MarkerKey:                                   `{"store_id":"` + e.id + `","format_version":1}`,
		e.id + "/work/vault/index.md":                        "# From S3 index",
		e.id + "/work/vault/sub%20dir/my%20note%20%C3%A9.md": "# b",
		e.id + "/work/vault/remote-only.md":                  "# remote only",
		e.id + "/work/vault/..%2Fescape.md":                  "# hostile",
		e.id + "/work/vault/notes.txt":                       "not a note",
		e.id + "/work/trash/old.md":                          "# old",
		e.id + "/work/trash/old.md.json":                     `{"name":"old.md"}`,
		e.id + "/work/trash/gone.md":                         "# gone",
		e.id + "/work/trash/gone.md.json":                    `{"name":"gone.md"}`,
		e.id + "/work/git/manifest":                          "[]",
		e.id + "/work/backups/1-manifest.json":               "{}",
		e.sha:                                                "picture",
		e.second:                                             "second picture",
		shaHex([]byte("orphan")):                             "orphan",
	} {
		put(k, v)
	}
	if err := objstore.FileIdentity(filepath.Join(e.srv.cfg.DataDir, storeIDFile)).Save(e.id); err != nil {
		t.Fatal(err)
	}
	// both attachments are referenced by the notebook
	_, journal, cleanup, err := e.srv.openResources(context.Background(), e.nb)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for sha, size := range map[string]int64{e.sha: 7, e.second: 14} {
		jid, err := journal.Begin("p.png", size, "image/png")
		if err != nil {
			t.Fatal(err)
		}
		if err := journal.Commit(jid, sha); err != nil {
			t.Fatal(err)
		}
	}
	// the disk: an older index, the identical rest, and a note of its own
	for p, body := range map[string]string{
		filepath.Join(e.nb.Layout.Vault(), "index.md"):     "# Test SECRET-TITLE",
		filepath.Join(e.nb.Layout.Vault(), "local-own.md"): "# mine",
	} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// from here on every request that could change the store is counted
	e.s3.Inject = func(r *http.Request) int {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			e.writes.Add(1)
		}
		return 0
	}
	return e
}

func (e *backEnv) startBack(t *testing.T) (int, map[string]any) {
	t.Helper()
	return e.post(t, toLocStart, `{"confirm":true,"replace":true}`)
}

func (e *backEnv) digest(t *testing.T) string {
	t.Helper()
	return dirDigest(t, e.nb.Layout.Vault(), e.nb.Layout.Trash(), e.nb.Layout.Resources())
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const (
	needIndex = len("# From S3 index")
	needBytes = needIndex + len("# remote only") + len("# gone") + len(`{"name":"gone.md"}`) + 14
)

func TestToLocal_planCountsWhatDiffersAndMeasuresTheRoomWritingNothing(t *testing.T) {
	e := newBackEnv(t)
	before := e.digest(t)
	code, resp := e.post(t, toLocPlan, `{}`)
	if code != http.StatusOK {
		t.Fatalf("%d %v", code, resp)
	}
	// nine objects the notebook can hold; five of them missing or different
	if resp["objects"] != float64(9) || resp["needObjects"] != float64(5) || resp["needBytes"] != float64(needBytes) {
		t.Fatalf("%v", resp)
	}
	if resp["freeBytes"] != float64(100*gib) || resp["requiredBytes"] != float64(needBytes+diskspace.MinMarginBytes) ||
		resp["spaceChecked"] != true || resp["skippedObjects"] != float64(3) || resp["estimateSeconds"].(float64) < 1 {
		t.Fatalf("%v", resp)
	}
	// one of them (index.md) is a local file the store copy overwrites
	if resp["newObjects"] != float64(4) || resp["replacedObjects"] != float64(1) {
		t.Fatalf("%v", resp)
	}
	if e.digest(t) != before || e.writes.Load() != 0 {
		t.Fatal("a plan changed something")
	}
	if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
		t.Fatal("a plan recorded a migration")
	}
	// the directories it measured are the notebook's own
	for _, d := range []string{e.nb.Layout.Vault(), e.nb.Layout.Trash(), e.nb.Layout.Resources()} {
		if _, ok := e.probed.Load(d); !ok {
			t.Errorf("%s was not measured", d)
		}
	}
}

func TestToLocal_startCopiesIntoTheRealDirectoriesAndTheStoreSeesNoWrite(t *testing.T) {
	e := newBackEnv(t)
	code, resp := e.startBack(t)
	if code != http.StatusAccepted || resp["migrating"] != true || resp["plan"] == nil {
		t.Fatalf("%d %v", code, resp)
	}
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if m.Kind != storecfg.KindToLocal || m.Verified != 9 || m.SrcID != e.id || m.DstID == e.id {
		t.Fatalf("%+v", m)
	}
	v, tr, rs := e.nb.Layout.Vault(), e.nb.Layout.Trash(), e.nb.Layout.Resources()
	for p, want := range map[string]string{
		filepath.Join(v, "index.md"):                "# From S3 index",
		filepath.Join(v, "remote-only.md"):          "# remote only",
		filepath.Join(v, "sub dir", "my note é.md"): "# b",
		filepath.Join(v, "local-own.md"):            "# mine",
		filepath.Join(tr, "old.md"):                 "# old",
		filepath.Join(tr, "gone.md"):                "# gone",
		filepath.Join(tr, "gone.md.json"):           `{"name":"gone.md"}`,
		filepath.Join(rs, e.sha[:2], e.sha):         "picture",
		filepath.Join(rs, e.second[:2], e.second):   "second picture",
	} {
		if got := readFile(t, p); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
	// the store's own material and the unusable keys did not come, nothing escaped
	for _, p := range []string{filepath.Join(v, "notes.txt"), filepath.Join(v, "git"), filepath.Join(filepath.Dir(v), "escape.md"),
		filepath.Join(rs, shaHex([]byte("orphan"))[:2], shaHex([]byte("orphan")))} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("%s exists", p)
		}
	}
	if n := e.writes.Load(); n != 0 {
		t.Fatalf("the store was written %d times", n)
	}
	p, ok, err := storecfg.ReadPending(e.srv.cfg.DataDir)
	if err != nil || !ok || p.Choice != storecfg.ChoiceToLocal || p.Notes != storecfg.ModeLocal || p.StoreID != e.id || p.Location != e.srv.configuredLocation() {
		t.Fatalf("pending %+v %v %v", p, ok, err)
	}
	if rr := httpDo(t, e.srv, http.MethodGet, changePath, "", nil); !strings.Contains(rr.Body.String(), `"kind":"to_local"`) {
		t.Fatalf("progress: %s", rr.Body)
	}
	if strings.Contains(e.logs.String(), offsiteSecret) || strings.Contains(e.logs.String(), "SECRET-TITLE") || strings.Contains(e.logs.String(), "From S3") {
		t.Fatal("a secret or a note title is in the logs")
	}
}

// restart does what the next start does with the queued change: Apply, then
// config.Load's reading of the mode file.
func (e *backEnv) restart(t *testing.T) {
	t.Helper()
	e.srv.stopMigration()
	ok, err := storecfg.Apply(e.srv.cfg.DataDir, objstore.FileIdentity(filepath.Join(e.srv.cfg.DataDir, storeIDFile)).Save)
	if err != nil || !ok {
		t.Fatalf("apply %v %v", ok, err)
	}
	mode, _, err := storecfg.ReadMode(e.srv.cfg.DataDir)
	if err != nil || mode.Mode != storecfg.ModeLocal {
		t.Fatalf("mode %+v %v", mode, err)
	}
	e.srv.cfg.S3Notes, e.srv.cfg.DataLocal = false, true
	e.srv.migr.active.Store(false)
	e.srv.migr.m = storecfg.Migration{}
}

func TestToLocal_afterTheRestartNotesAndAttachmentsAreServedFromDiskAlone(t *testing.T) {
	e := newBackEnv(t)
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationComplete)
	e.restart(t)

	// no request to the store may be needed any more
	var calls atomic.Int64
	e.s3.Inject = func(*http.Request) int { calls.Add(1); return http.StatusServiceUnavailable }
	for path, want := range map[string]string{
		"/n/work/raw?path=index.md":                                   "# From S3 index",
		"/n/work/raw?path=remote-only.md":                             "# remote only",
		"/n/work/raw?path=" + url.QueryEscape("sub dir/my note é.md"): "# b",
		"/n/work/resources/" + e.sha:                                  "picture",
		"/n/work/resources/" + e.second:                               "second picture",
	} {
		rr := httpDo(t, e.srv, http.MethodGet, path, "", nil)
		if rr.Code != http.StatusOK || rr.Body.String() != want {
			t.Errorf("%s: %d %q, want %q", path, rr.Code, rr.Body.String(), want)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("%d requests went to the store after the switch", n)
	}
	if e.srv.noteRemoteEnabled() {
		t.Fatal("notes are still remote")
	}
	// writes are open again
	if rr := putNoteReq(t, e.srv, "after.md", "# after"); rr.Code >= 300 {
		t.Fatalf("write after the switch: %d %s", rr.Code, rr.Body)
	}
	// the stats name the backend the attachments are on
	if rr := httpDo(t, e.srv, http.MethodGet, "/n/work/resources/stats", "", nil); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"backend":"local"`) {
		t.Fatalf("stats: %s", rr.Body)
	}
	// the mode route reports the notes as local and the move back as not applicable
	_, out := e.get(t, modePath)
	if r := out["reverse"].(map[string]any); out["effective"] != storecfg.ModeLocal || r["available"] != false || r["reason"] != codeNotExternal {
		t.Fatalf("%v", out)
	}
}

func TestToLocal_modeRouteSaysWhetherTheMoveBackIsAvailable(t *testing.T) {
	e := newBackEnv(t)
	_, out := e.get(t, modePath)
	if r := out["reverse"].(map[string]any); r["available"] != true || out["effective"] != storecfg.ModeExternal {
		t.Fatalf("%v", out)
	}
	// each reason on a server of its own
	for reason, mk := range map[string]func(*backEnv){
		"not_external":           func(e *backEnv) { e.srv.cfg.S3Notes = false },
		"storage_not_configured": func(e *backEnv) { e.srv.cfg.S3Endpoint = "" },
		"change_recorded": func(e *backEnv) {
			if err := storecfg.WritePending(e.srv.cfg.DataDir, storecfg.Pending{Location: e.srv.configuredLocation(), StoreID: backStore, Choice: storecfg.ChoiceToLocal}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		e := newBackEnv(t)
		mk(e)
		_, out := e.get(t, modePath)
		r := out["reverse"].(map[string]any)
		if r["available"] != false || r["reason"] != reason {
			t.Errorf("%s: %v", reason, r)
		}
	}
}

func TestToLocal_refusalsBeforeAnythingIsRecorded(t *testing.T) {
	type tc struct {
		prep         func(e *backEnv)
		status       int
		code, reason string
	}
	cases := map[string]tc{
		"not configured": {func(e *backEnv) { e.srv.cfg.S3Endpoint = "" }, 409, "storage_not_configured", ""},
		"already local":  {func(e *backEnv) { e.srv.cfg.S3Notes = false }, 409, codeNotExternal, ""},
		"change queued": {func(e *backEnv) {
			if err := storecfg.WritePending(e.srv.cfg.DataDir, storecfg.Pending{Location: e.srv.configuredLocation(), StoreID: newStoreID, Choice: storecfg.ChoiceStartFresh}); err != nil {
				panic(err)
			}
		}, 409, "change_pending", ""},
		"migration recorded": {func(e *backEnv) {
			e.srv.migr.active.Store(true)
		}, 409, "migration_exists", ""},
		"conversion pending": {func(e *backEnv) {
			e.nb.Manifest.Encryption = &notebooks.Encryption{Enabled: true, Pending: notebooks.PendingEncrypt}
		}, 409, codeToLocalUnavailable, "conversion_pending"},
		"conversion running": {func(e *backEnv) {
			e.srv.enc.mu.Lock()
			e.srv.enc.jobs = map[string]*encJob{"work": {State: jobRunning}}
			e.srv.enc.mu.Unlock()
		}, 409, codeToLocalUnavailable, "conversion_running"},
		"unreachable": {func(e *backEnv) { e.s3.Inject = func(*http.Request) int { return 503 } }, 503, codeToLocalUnavailable, "unavailable"},
		"another server's store": {func(e *backEnv) {
			if err := objstore.FileIdentity(filepath.Join(e.srv.cfg.DataDir, storeIDFile)).Save("00000000000000000000000000000fed"); err != nil {
				panic(err)
			}
		}, 502, codeToLocalUnavailable, "store_mismatch"},
		"no store here": {func(e *backEnv) {
			_ = os.Remove(filepath.Join(e.srv.cfg.DataDir, storeIDFile))
			_ = e.srv.offsiteTestStore(t).Delete(context.Background(), objstore.MarkerKey)
		}, 502, codeToLocalUnavailable, "marker_missing"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newBackEnv(t)
			c.prep(e)
			before := e.digest(t)
			for _, path := range []string{toLocPlan, toLocStart} {
				code, resp := e.post(t, path, `{"confirm":true}`)
				if code != c.status || resp["code"] != c.code || (c.reason != "" && resp["reason"] != c.reason) {
					t.Fatalf("%s: %d %v", path, code, resp)
				}
			}
			if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
				t.Fatal("a refused start was recorded")
			}
			if e.digest(t) != before {
				t.Fatal("a refusal changed the disk")
			}
		})
	}
}

func TestToLocal_startNeedsConfirmAndValidJSON(t *testing.T) {
	e := newBackEnv(t)
	if code, resp := e.post(t, toLocStart, `{}`); code != http.StatusBadRequest || resp["code"] != "confirm_required" {
		t.Fatalf("%d %v", code, resp)
	}
	for _, path := range []string{toLocPlan, toLocStart} {
		if code, _ := e.post(t, path, `{bad`); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", path, code)
		}
	}
}

// --- the free-space check ---

func TestToLocal_insufficientSpaceMatrix(t *testing.T) {
	need := int64(needBytes)
	required := need + diskspace.MinMarginBytes
	for name, c := range map[string]struct {
		free int64
		ok   bool
	}{
		"plenty":           {100 * gib, true},
		"exactly required": {required, true},
		"one byte short":   {required - 1, false},
		"only the need":    {need, false},
		"nothing left":     {0, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newBackEnv(t)
			e.free.Store(c.free)
			before := e.digest(t)
			for _, path := range []string{toLocPlan, toLocStart} {
				code, resp := e.post(t, path, `{"confirm":true}`)
				if c.ok {
					if path == toLocPlan && code != http.StatusOK {
						t.Fatalf("%s: %d %v", path, code, resp)
					}
					continue
				}
				if code != http.StatusConflict || resp["code"] != codeInsufficientSpace ||
					resp["needBytes"] != float64(need) || resp["freeBytes"] != float64(c.free) || resp["requiredBytes"] != float64(required) {
					t.Fatalf("%s: %d %v", path, code, resp)
				}
			}
			if !c.ok {
				if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
					t.Fatal("a refused start was recorded")
				}
				if e.digest(t) != before || e.writes.Load() != 0 {
					t.Fatal("a refusal wrote something")
				}
			}
		})
	}
}

func TestToLocal_eachFilesystemIsCheckedOnItsOwn(t *testing.T) {
	e := newBackEnv(t)
	// the vault on a roomy volume, the attachments on a small one
	e.srv.diskProbe = func(path string) (diskspace.Usage, error) {
		if path == e.nb.Layout.Resources() {
			return diskspace.Usage{FreeBytes: 1 << 20, Device: 2}, nil
		}
		return diskspace.Usage{FreeBytes: uint64(100 * gib), Device: 1}, nil
	}
	code, resp := e.post(t, toLocPlan, `{}`)
	if code != http.StatusConflict || resp["code"] != codeInsufficientSpace || resp["needBytes"] != float64(14) || resp["freeBytes"] != float64(1<<20) {
		t.Fatalf("%d %v", code, resp)
	}
}

func TestToLocal_nothingToWriteNeedsNoRoomAndAMeasuringFailureIsAnError(t *testing.T) {
	e := newBackEnv(t)
	e.free.Store(0)
	// make the disk equal the store: nothing is missing or different
	v := e.nb.Layout.Vault()
	for p, body := range map[string]string{
		filepath.Join(v, "index.md"): "# From S3 index", filepath.Join(v, "remote-only.md"): "# remote only",
		filepath.Join(e.nb.Layout.Trash(), "gone.md"): "# gone", filepath.Join(e.nb.Layout.Trash(), "gone.md.json"): `{"name":"gone.md"}`,
		filepath.Join(e.nb.Layout.Resources(), e.second[:2], e.second): "second picture",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code, resp := e.post(t, toLocPlan, `{}`); code != http.StatusOK || resp["needBytes"] != float64(0) || resp["spaceChecked"] != false {
		t.Fatalf("%d %v", code, resp)
	}
	e2 := newBackEnv(t)
	e2.srv.diskProbe = func(p string) (diskspace.Usage, error) {
		return diskspace.Usage{}, &os.PathError{Op: "statfs", Path: p, Err: syscall.EIO}
	}
	if code, resp := e2.post(t, toLocPlan, `{}`); code != http.StatusInternalServerError || resp["code"] != "space_check_failed" {
		t.Fatalf("%d %v", code, resp)
	}
	// the failure is in the log, as a class and without the path it was about
	if out := e2.logs.String(); !strings.Contains(out, "free space could not be measured") || !strings.Contains(out, "input/output error") ||
		strings.Contains(out, e2.nb.Layout.Vault()) {
		t.Fatalf("%s", out)
	}
}

func TestToLocal_aPlatformThatCannotMeasureSkipsTheCheckAndSaysSo(t *testing.T) {
	e := newBackEnv(t)
	e.srv.diskProbe = func(string) (diskspace.Usage, error) { return diskspace.Usage{}, diskspace.ErrUnsupported }
	code, resp := e.post(t, toLocPlan, `{}`)
	if code != http.StatusOK || resp["spaceChecked"] != false || !strings.Contains(e.logs.String(), "free space cannot be measured") {
		t.Fatalf("%d %v\n%s", code, resp, e.logs)
	}
}

func TestToLocal_theRealStatfsIsUsedWhenNothingIsInjected(t *testing.T) {
	e := newBackEnv(t)
	e.srv.diskProbe = nil
	if code, resp := e.post(t, toLocPlan, `{}`); code != http.StatusOK && resp["code"] != codeInsufficientSpace {
		t.Fatalf("%d %v", code, resp)
	}
}

// --- run, pause, resume, faults ---

func TestToLocal_writesArePausedWhileItRunsAndUntilTheRestart(t *testing.T) {
	e := newBackEnv(t)
	hold, reached := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.srv.migr.hook = func(n int64) error {
		if n == 2 {
			once.Do(func() { close(reached) })
			<-hold
		}
		return nil
	}
	if code, resp := e.startBack(t); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	t.Cleanup(e.idle)
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the copy never started")
	}
	if rr := putNoteReq(t, e.srv, "during.md", "# x"); rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrating) {
		t.Fatalf("during the run: %d %s", rr.Code, rr.Body)
	}
	if code, resp := e.startBack(t); code != http.StatusConflict || resp["code"] != "migration_exists" {
		t.Fatalf("a second start: %d %v", code, resp)
	}
	close(hold)
	e.wait(t, storecfg.MigrationComplete)
	if rr := putNoteReq(t, e.srv, "after.md", "# x"); rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrationDone) {
		t.Fatalf("after the run: %d %s", rr.Code, rr.Body)
	}
}

func TestToLocal_aKilledRunResumesAtStartFromItsCursor(t *testing.T) {
	e := newBackEnv(t)
	killed := make(chan struct{})
	e.srv.migr.hook = func(n int64) error {
		if n == 3 {
			close(killed)
			return context.Canceled // the process dies after the third object
		}
		return nil
	}
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	select {
	case <-killed:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never reached the third object")
	}
	e.srv.stopMigration()
	if m := e.record(t); m.State != storecfg.MigrationRunning || m.Verified != 3 || m.Kind != storecfg.KindToLocal {
		t.Fatalf("record %+v", m)
	}
	e.srv.migr.hook = nil
	e.srv.initMigration() // the next start
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if m.Verified != 9 {
		t.Fatalf("%+v", m)
	}
	if got := readFile(t, filepath.Join(e.nb.Layout.Vault(), "remote-only.md")); got != "# remote only" {
		t.Fatalf("%q", got)
	}
	if n := e.writes.Load(); n != 0 {
		t.Fatalf("the store was written %d times", n)
	}
}

func TestToLocal_theRoomIsMeasuredAgainOnResumeAtBootAndAtStart(t *testing.T) {
	e := newBackEnv(t)
	killed := make(chan struct{})
	e.srv.migr.hook = func(n int64) error {
		if n == 3 {
			close(killed)
			return context.Canceled
		}
		return nil
	}
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	select {
	case <-killed:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never reached the third object")
	}
	e.srv.stopMigration() // waits for the run to end
	e.srv.migr.hook = nil

	// the disk filled up meanwhile: the boot-time resume stops with a reason
	e.free.Store(1 << 20)
	e.srv.initMigration()
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationFailed)
	if m.Reason != codeInsufficientSpace || m.Verified != 3 {
		t.Fatalf("%+v", m)
	}
	// a start while it is still short is refused and leaves the record as it is
	code, resp := e.startBack(t)
	if code != http.StatusConflict || resp["code"] != codeInsufficientSpace || resp["freeBytes"] != float64(1<<20) {
		t.Fatalf("%d %v", code, resp)
	}
	if rec := e.record(t); rec.State != storecfg.MigrationFailed || rec.Reason != codeInsufficientSpace {
		t.Fatalf("%+v", rec)
	}
	// room again: the same start resumes the same run
	e.free.Store(100 * gib)
	code, resp = e.startBack(t)
	if code != http.StatusAccepted || resp["resumed"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	m = e.wait(t, storecfg.MigrationComplete)
	if m.Verified != 9 {
		t.Fatalf("%+v", m)
	}
}

func TestToLocal_anObjectGoneFromTheStoreMidCopyFailsTheRunAndStartResumesIt(t *testing.T) {
	e := newBackEnv(t)
	st := e.srv.offsiteTestStore(t)
	e.srv.migr.hook = func(n int64) error {
		if n == 1 {
			_ = st.Delete(context.Background(), e.id+"/work/trash/old.md.json") // behind the listing's back
		}
		return nil
	}
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationFailed)
	if m.Reason != "error" {
		t.Fatalf("%+v", m)
	}
	// writes stay paused while it is failed
	if rr := putNoteReq(t, e.srv, "x.md", "# x"); rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrationFailed) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	e.srv.migr.hook = nil
	if code, resp := e.startBack(t); code != http.StatusAccepted || resp["resumed"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	e.wait(t, storecfg.MigrationComplete)
}

func TestToLocal_aLocalWriteErrorStopsTheRunAndStartResumesIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	e := newBackEnv(t)
	tr := e.nb.Layout.Trash()
	if err := os.Chmod(tr, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tr, 0o755) })
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationFailed)
	if m.Reason != "local_write" {
		t.Fatalf("%+v", m)
	}
	if _, ok, _ := storecfg.ReadPending(e.srv.cfg.DataDir); ok {
		t.Fatal("a switch was queued after a failed copy")
	}
	if err := os.Chmod(tr, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, resp := e.startBack(t); code != http.StatusAccepted || resp["resumed"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	e.wait(t, storecfg.MigrationComplete)
	if got := readFile(t, filepath.Join(tr, "gone.md")); got != "# gone" {
		t.Fatalf("%q", got)
	}
}

func TestToLocal_cancelKeepsTheStoreAndTheModeAndDropsTheQueuedSwitch(t *testing.T) {
	e := newBackEnv(t)
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	e.wait(t, storecfg.MigrationComplete)
	if rr := httpDo(t, e.srv, http.MethodDelete, changePath, "", nil); rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if _, ok, _ := storecfg.ReadPending(e.srv.cfg.DataDir); ok {
		t.Fatal("pending kept")
	}
	if _, ok, _ := storecfg.ReadMode(e.srv.cfg.DataDir); ok {
		t.Fatal("a cancelled move wrote the mode")
	}
	if e.writes.Load() != 0 {
		t.Fatal("the store was written")
	}
	// writes are open again and the move can be started again
	if rr := putNoteReq(t, e.srv, "again.md", "# x"); rr.Code >= 300 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestToLocal_aRecordWhoseStoreIsNotThisServersStopsInsteadOfCopying(t *testing.T) {
	e := newBackEnv(t)
	m := storecfg.Migration{
		Kind: storecfg.KindToLocal, Dest: e.srv.configuredLocation(), SrcID: "00000000000000000000000000000fed",
		DstID: "00000000000000000000000000000dad", Units: []string{"p:work"}, State: storecfg.MigrationRunning,
	}
	if err := storecfg.WriteMigration(e.srv.cfg.DataDir, m); err != nil {
		t.Fatal(err)
	}
	e.srv.initMigration()
	t.Cleanup(e.idle)
	got := e.wait(t, storecfg.MigrationFailed)
	if got.Reason != "source_changed" {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Lstat(filepath.Join(e.nb.Layout.Vault(), "remote-only.md")); err == nil {
		t.Fatal("copied from the wrong store")
	}
}

func TestToLocal_aBookLimitNarrowsTheSinkAndTheView(t *testing.T) {
	e := newBackEnv(t)
	if got := len(e.srv.localSink(dstIDForTest, []string{"nope"}).Books); got != 0 {
		t.Fatalf("%d books", got)
	}
	sink := e.srv.localSink(dstIDForTest, []string{"work"})
	raw := e.srv.offsiteTestStore(t)
	all := e.srv.toLocalView(raw, e.id, []string{"work"}, sink)
	none := e.srv.toLocalView(raw, e.id, []string{"nope"}, sink)
	count := func(v interface {
		List(context.Context, string, string, int) (objstore.Page, error)
	}) int {
		p, err := v.List(context.Background(), e.id+"/", "", 100)
		if err != nil {
			t.Fatal(err)
		}
		return len(p.Items)
	}
	if count(all) != 9 || count(none) != 0 {
		t.Fatalf("work %d, other %d", count(all), count(none))
	}
}

const dstIDForTest = "0000000000000000000000000000dddd"

func TestToLocal_aResumeThatCannotReachTheStoreIsRefusedAndKeepsTheRecord(t *testing.T) {
	e := newBackEnv(t)
	e.srv.migr.hook = func(n int64) error {
		if n == 2 {
			return errors.New("kill")
		}
		return nil
	}
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationFailed)
	e.srv.migr.hook = nil
	e.s3.Inject = func(*http.Request) int { return 503 }
	code, resp := e.startBack(t)
	if code != http.StatusServiceUnavailable || resp["code"] != codeToLocalUnavailable {
		t.Fatalf("%d %v", code, resp)
	}
	if rec := e.record(t); rec.State != storecfg.MigrationFailed {
		t.Fatalf("%+v", rec)
	}
}

func TestToLocal_aMoveThatCannotBeRecordedIsAnErrorAndChangesNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	e := newBackEnv(t)
	before := e.digest(t)
	if err := os.Chmod(e.srv.cfg.DataDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.srv.cfg.DataDir, 0o755) })
	if code, _ := e.startBack(t); code != http.StatusInternalServerError {
		t.Fatalf("%d", code)
	}
	if e.digest(t) != before {
		t.Fatal("the disk changed")
	}
}

// --- review round 1 ---

func TestToLocal_startThatWouldReplaceLocalFilesNeedsTheOwnersWordForIt(t *testing.T) {
	e := newBackEnv(t)
	before := e.digest(t)
	code, resp := e.post(t, toLocStart, `{"confirm":true}`)
	if code != http.StatusBadRequest || resp["code"] != "replace_confirm_required" ||
		resp["replacedObjects"] != float64(1) || resp["newObjects"] != float64(4) {
		t.Fatalf("%d %v", code, resp)
	}
	if e.digest(t) != before {
		t.Fatal("a refused start changed the disk")
	}
	if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
		t.Fatal("a refused start recorded a migration")
	}
	if code, _ := e.post(t, toLocStart, `{"confirm":true,"replace":false}`); code != http.StatusBadRequest {
		t.Fatalf("%d", code)
	}
	// with nothing to replace the plain confirm is enough
	if err := os.Remove(filepath.Join(e.nb.Layout.Vault(), "index.md")); err != nil {
		t.Fatal(err)
	}
	code, resp = e.post(t, toLocStart, `{"confirm":true}`)
	if code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationComplete)
}

func TestToLocal_aSealedNoteOfAPlainNotebookStaysInTheStoreAndIsCounted(t *testing.T) {
	e := newBackEnv(t)
	hex := "ab0123456789abcdef0123456789abcd"
	st := e.srv.offsiteTestStore(t)
	if err := st.Put(context.Background(), e.id+"/work/vault/ab/"+hex, strings.NewReader("sealed"), 6); err != nil {
		t.Fatal(err)
	}
	code, resp := e.post(t, toLocPlan, `{}`)
	if code != http.StatusOK || resp["skippedObjects"] != float64(4) || resp["objects"] != float64(9) {
		t.Fatalf("%d %v", code, resp)
	}
	if code, _ := e.startBack(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationComplete)
	if _, err := os.Lstat(filepath.Join(e.nb.Layout.Vault(), "ab")); err == nil {
		t.Fatal("a sealed id was written into a plain notebook")
	}
	if _, err := os.Lstat(filepath.Join(e.nb.Layout.Vault(), ".nr-manifest")); err == nil {
		t.Fatal("the plain notebook was flipped to the opaque layout")
	}
}

func TestErrCause_isTheOSReasonWithoutThePath(t *testing.T) {
	for want, err := range map[string]error{
		"input/output error":      &os.PathError{Op: "statfs", Path: "/secret/place", Err: syscall.EIO},
		"no space left on device": syscall.ENOSPC,
		"unknown":                 errors.New("opaque"),
	} {
		if got := errCause(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}
