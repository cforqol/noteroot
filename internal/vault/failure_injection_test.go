package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// Failure injection for #249: every store call of an operation is failed in
// turn (and, for the kill tests, every call from that one on), and after each
// the cache and the store are checked against the same invariants.

// nthStore counts every store call. failAt fails only that call (1-based),
// cutFrom fails that call and every later one, like a process that is gone.
type nthStore struct {
	objstore.Store
	n       int
	failAt  int
	cutFrom int
	err     error
	// afterPut runs once after a Put went through, to break something local
	// at the moment between the copy and the local rename.
	afterPut func()
	// dieAfterPut, when set, panics with processDied right after that many
	// puts went through: the process is gone between two steps (#300).
	dieAfterPut int
	puts        int
	// mu guards the counters: a Reconcile may run beside an operation.
	mu sync.Mutex
	// gets and getBytes count the Get calls and the bytes handed to readers.
	gets     int
	getBytes int64
	// onGet runs once, at the start of the next Get.
	onGet func()
}

// countingBody counts what its reader takes from the object.
type countingBody struct {
	io.ReadCloser
	s *nthStore
}

func (c countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.s.mu.Lock()
	c.s.getBytes += int64(n)
	c.s.mu.Unlock()
	return n, err
}

// reads returns the Get calls and bytes read so far.
func (s *nthStore) reads() (int, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets, s.getBytes
}

// processDied is what dieAfterPut panics with.
type processDied struct{}

func (s *nthStore) hit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	if (s.failAt != 0 && s.n == s.failAt) || (s.cutFrom != 0 && s.n >= s.cutFrom) {
		return s.err
	}
	return nil
}

func (s *nthStore) Put(ctx context.Context, key string, r io.Reader, n int64) error {
	if err := s.hit(); err != nil {
		return err
	}
	err := s.Store.Put(ctx, key, r, n)
	var hook func()
	if err == nil {
		s.mu.Lock()
		s.puts++
		die := s.dieAfterPut != 0 && s.puts == s.dieAfterPut
		hook, s.afterPut = s.afterPut, nil
		s.mu.Unlock()
		if die {
			panic(processDied{})
		}
	}
	if hook != nil {
		hook()
	}
	return err
}

func (s *nthStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := s.hit(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.gets++
	hook := s.onGet
	s.onGet = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	rc, err := s.Store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	return countingBody{rc, s}, nil
}

func (s *nthStore) Head(ctx context.Context, key string) (objstore.Info, error) {
	if err := s.hit(); err != nil {
		return objstore.Info{}, err
	}
	return s.Store.Head(ctx, key)
}

func (s *nthStore) Delete(ctx context.Context, key string) error {
	if err := s.hit(); err != nil {
		return err
	}
	return s.Store.Delete(ctx, key)
}

func (s *nthStore) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	if err := s.hit(); err != nil {
		return objstore.Page{}, err
	}
	return s.Store.List(ctx, prefix, token, limit)
}

// inj is one notebook: a cache directory, a trash directory and a store that
// outlives the vault objects built over them.
type inj struct {
	t        *testing.T
	opaque   bool
	root     string
	trashDir string
	key      crypt.Key
	mem      *objstore.Mem
	st       *nthStore
	ks       objstore.Keyspace
	vm, tm   string
	v        *Vault
	tr       *Trash
}

func newInj(t *testing.T, opaque bool) *inj {
	t.Helper()
	f := &inj{t: t, opaque: opaque, mem: objstore.NewMem(), ks: testKeys(t)}
	if opaque {
		_, f.root, f.key = opaqueVault(t)
	} else {
		f.root = t.TempDir()
	}
	f.trashDir = filepath.Join(t.TempDir(), "trash")
	f.vm, f.tm = filepath.Join(t.TempDir(), "v.done"), filepath.Join(t.TempDir(), "t.done")
	for _, m := range []string{f.vm, f.tm} {
		if err := writeMarker(m); err != nil {
			t.Fatal(err)
		}
	}
	f.restart()
	return f
}

// restart is a fresh process: new vault, trash and store wrapper over the same
// cache directories and the same store, with the name index read from disk.
func (f *inj) restart() {
	f.t.Helper()
	if f.opaque {
		forgetNamesForTest(f.root)
	}
	f.st = &nthStore{Store: f.mem, err: objstore.ErrUnavailable}
	f.v = Open(f.root).WithRemote(context.Background(), &Remote{Store: f.st, Keys: f.ks, VaultMarker: f.vm, TrashMarker: f.tm})
	f.tr = OpenTrash(f.v, f.trashDir)
}

func (f *inj) write(paths ...string) {
	f.t.Helper()
	for _, p := range paths {
		if _, err := f.v.Write(p, []byte("body of "+p), WriteOpts{}); err != nil {
			f.t.Fatal(err)
		}
	}
}

// snap is what the cache and the store hold.
type snap struct {
	Notes map[string]string // path -> plaintext
	Disk  []string          // every file and folder under the cache, manifest and hidden names left out
	Trash map[string]string // entry name -> origin + body
	Store map[string]string // key -> plaintext (sealed objects opened), raw otherwise
}

func (f *inj) open(raw []byte) string {
	if f.opaque {
		if pt, err := crypt.Open(f.key, raw); err == nil {
			return string(pt)
		}
	}
	return string(raw)
}

// snapshot reads the state through a fresh process with a healthy store.
func (f *inj) snapshot() snap {
	f.t.Helper()
	f.restart()
	s := snap{Notes: map[string]string{}, Trash: map[string]string{}, Store: map[string]string{}}
	paths, err := f.v.NotePaths()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, p := range paths {
		b, err := f.v.ReadNote(p)
		if err != nil {
			f.t.Fatalf("note %s listed but unreadable: %v", p, err)
		}
		s.Notes[p] = string(b)
	}
	ids := 0
	_ = filepath.WalkDir(f.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == f.root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(f.root, p)
		if f.opaque && (validID(d.Name()) || (d.IsDir() && len(d.Name()) == 2)) {
			if validID(d.Name()) {
				ids++ // ids are random per notebook: only their number is compared
			}
			return nil
		}
		s.Disk = append(s.Disk, filepath.ToSlash(rel))
		return nil
	})
	if f.opaque {
		s.Disk = append(s.Disk, "ids="+itoa(ids))
	}
	sort.Strings(s.Disk)
	es, err := f.tr.List()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range es {
		_, b, err := f.tr.Read(e.Name)
		if err != nil {
			f.t.Fatalf("trash entry %s listed but unreadable: %v", e.Name, err)
		}
		s.Trash[e.OrigPath] = e.OrigPath + "\x00" + string(b) // by origin: opaque names are ids
	}
	for _, k := range remoteKeysAll(f.t, f.mem) {
		s.Store[k] = f.open(remoteBytes(f.t, f.mem, k))
	}
	return s
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// cacheEqual compares what the cache holds, not the store.
func cacheEqual(a, b snap) bool {
	return reflect.DeepEqual(a.Notes, b.Notes) && reflect.DeepEqual(a.Disk, b.Disk) && reflect.DeepEqual(a.Trash, b.Trash)
}

// referenced is the set of store keys the cache points at, with the bytes the
// object must hold: every note and every trash entry with its record.
func (f *inj) referenced() map[string]string {
	f.t.Helper()
	f.restart()
	out := map[string]string{}
	idx, err := f.v.index()
	if err != nil {
		f.t.Fatal(err)
	}
	paths, err := f.v.NotePaths()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, p := range paths {
		body, err := f.v.ReadNote(p)
		if err != nil {
			f.t.Fatal(err)
		}
		key := keyOf(f.t, f.ks, p)
		if idx != nil {
			id, ok := idx.Lookup(p)
			if !ok {
				f.t.Fatalf("note %s has no id", p)
			}
			key = f.ks.Vault(id[:2], id)
		}
		out[key] = string(body)
	}
	es, err := f.tr.List()
	if err != nil {
		f.t.Fatal(err)
	}
	for _, e := range es {
		ok, _ := f.ks.TrashObject(e.Name)
		rk, _ := f.ks.TrashRecord(e.Name)
		raw, err := os.ReadFile(filepath.Join(f.trashDir, e.Name))
		if err != nil {
			f.t.Fatal(err)
		}
		out[ok] = f.open(raw)
		out[rk] = "" // a record: only its presence is checked
	}
	return out
}

// checkReferencedExist fails when a key the cache refers to is missing in the
// store or holds other bytes than the cache.
func (f *inj) checkReferencedExist(when string) {
	f.t.Helper()
	for key, want := range f.referenced() {
		raw, err := f.mem.Get(context.Background(), key)
		if err != nil {
			f.t.Errorf("%s: the cache refers to %s but the store has no such object (%v)", when, key, err)
			continue
		}
		b, _ := io.ReadAll(raw)
		_ = raw.Close()
		if want != "" && f.open(b) != want {
			f.t.Errorf("%s: %s holds other bytes than the cache", when, key)
		}
	}
}

// savedManifest returns the id -> path map of the manifest on disk, nil when
// there is none.
func (f *inj) savedManifest() map[string]string {
	f.t.Helper()
	if !f.opaque {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(f.root, ManifestFile))
	if err != nil {
		return nil
	}
	pt, err := crypt.Open(f.key, raw)
	if err != nil {
		f.t.Fatalf("the saved manifest does not open: %v", err)
	}
	var m manifest
	if err := json.Unmarshal(pt, &m); err != nil {
		f.t.Fatal(err)
	}
	return m.Files
}

// checkManifestObjects asserts the saved name index refers to no missing
// object, and, when headers is set, that the object's sealed header carries
// the name the index has (a rebuild from the store must not bring an old name
// back).
func (f *inj) checkManifestObjects(when string, headers bool) {
	f.t.Helper()
	for id, p := range f.savedManifest() {
		key := f.ks.Vault(id[:2], id)
		rc, err := f.mem.Get(context.Background(), key)
		if err != nil {
			f.t.Errorf("%s: the manifest refers to %s (%s) which is not in the store (%v)", when, id, p, err)
			continue
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !headers {
			continue
		}
		info, err := crypt.Inspect(bytes.NewReader(b), int64(len(b)), f.key)
		if err != nil || info.Meta.Path != p {
			f.t.Errorf("%s: the object of %s carries the header path %q, the manifest says %q (%v)", when, id, info.Meta.Path, p, err)
		}
	}
}

// injOp is one operation under test. setup runs with a healthy store; run is
// the operation, strict says whether it must end wholly old or wholly new
// (a folder trash moves note by note and is only held to "no note lost").
type injOp struct {
	name   string
	setup  func(f *inj)
	run    func(f *inj) error
	strict bool
}

func firstTrashName(t *testing.T, f *inj) string {
	t.Helper()
	es, err := f.tr.List()
	if err != nil || len(es) == 0 {
		t.Fatalf("no trash entry: %v %v", es, err)
	}
	return es[0].Name
}

func injOps(t *testing.T) []injOp {
	return []injOp{
		{
			name:   "note rename",
			setup:  func(f *inj) { f.write("a/one.md", "keep.md") },
			run:    func(f *inj) error { return f.v.Rename("a/one.md", "b/c/two.md") },
			strict: true,
		},
		{
			name:   "folder rename",
			setup:  func(f *inj) { f.write("a/one.md", "a/sub/two.md", "keep.md") },
			run:    func(f *inj) error { return f.v.RenameDir("a", "z/b") },
			strict: true,
		},
		{
			name:  "note delete",
			setup: func(f *inj) { f.write("a/one.md", "keep.md") },
			run: func(f *inj) error {
				_, err := f.tr.Put("a/one.md", WriteOpts{})
				return err
			},
			strict: true,
		},
		{
			name:  "folder delete",
			setup: func(f *inj) { f.write("a/one.md", "a/sub/two.md", "keep.md") },
			run: func(f *inj) error {
				_, err := f.tr.Put("a", WriteOpts{})
				return err
			},
		},
		{
			name: "note restore",
			setup: func(f *inj) {
				f.write("a/one.md", "keep.md")
				if _, err := f.tr.Put("a/one.md", WriteOpts{}); err != nil {
					t.Fatal(err)
				}
			},
			run: func(f *inj) error {
				_, err := f.tr.Restore(firstTrashName(t, f))
				return err
			},
			strict: true,
		},
		{
			name: "folder restore",
			setup: func(f *inj) {
				f.write("a/one.md", "a/sub/two.md", "keep.md")
				if _, err := f.tr.Put("a", WriteOpts{}); err != nil {
					t.Fatal(err)
				}
			},
			run: func(f *inj) error {
				_, _, err := f.tr.RestoreUnder("a")
				return err
			},
		},
	}
}

// prepare builds a fresh notebook with the op's setup done and the call
// counter at zero, and returns the state before the op.
func (o injOp) prepare(t *testing.T, opaque bool) (*inj, snap) {
	t.Helper()
	f := newInj(t, opaque)
	o.setup(f)
	before := f.snapshot()
	f.st.n = 0
	return f, before
}

// lost reports a note body that is neither in the notes nor in the trash.
func lost(before, after snap) []string {
	have := map[string]bool{}
	for _, b := range after.Notes {
		have[b] = true
	}
	for _, e := range after.Trash {
		have[e[strings.Index(e, "\x00")+1:]] = true
	}
	var out []string
	for _, b := range before.Notes {
		if !have[b] {
			out = append(out, b)
		}
	}
	for _, e := range before.Trash {
		if b := e[strings.Index(e, "\x00")+1:]; !have[b] {
			out = append(out, b)
		}
	}
	return out
}

// unreferenced lists the store keys no cache file refers to.
func (f *inj) unreferenced() []string {
	ref := f.referenced()
	var out []string
	for _, k := range remoteKeysAll(f.t, f.mem) {
		if _, ok := ref[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

func layouts() []struct {
	name   string
	opaque bool
} {
	return []struct {
		name   string
		opaque bool
	}{{"plain", false}, {"opaque", true}}
}

func TestFailureInjection_everyStoreCallOfEveryOperationEndsWhollyOldOrWhollyNew(t *testing.T) {
	for _, lay := range layouts() {
		for _, op := range injOps(t) {
			t.Run(lay.name+"/"+op.name, func(t *testing.T) {
				t.Parallel()
				probe, _ := op.prepare(t, lay.opaque)
				if err := op.run(probe); err != nil {
					t.Fatal(err)
				}
				calls := probe.st.n
				after := probe.snapshot()
				if calls == 0 {
					t.Fatal("the operation made no store call")
				}
				for _, injected := range []error{objstore.ErrUnavailable, objstore.ErrTimeout, objstore.ErrAccessDenied} {
					for n := 1; n <= calls; n++ {
						if injected != objstore.ErrUnavailable && n != 1 && n != calls {
							continue // every call for unavailable; the other classes at the first and the last
						}
						f, before := op.prepare(t, lay.opaque)
						f.st.failAt, f.st.err = n, injected
						err := op.run(f)
						when := injected.Error() + " at call " + itoa(n) + "/" + itoa(calls)
						if err != nil && !errors.Is(err, injected) {
							t.Fatalf("%s: the error is not the typed one: %v", when, err)
						}
						got := f.snapshot()
						if gone := lost(before, got); len(gone) > 0 {
							t.Fatalf("%s: notes lost: %q", when, gone)
						}
						if op.strict {
							want, label := before, "old"
							if err == nil {
								want, label = after, "new"
							}
							if !cacheEqual(got, want) {
								t.Fatalf("%s: err=%v: the cache is not wholly %s\n got %+v\nwant %+v", when, err, label, got, want)
							}
						}
						f.checkReferencedExist(when)
						f.checkManifestObjects(when, true)
						// what is left over is for the reconcile, and it leaves the notebook exact
						res, rerr := f.tr.Reconcile(0)
						if rerr != nil || res.Kept != 0 || res.Failed != 0 {
							t.Fatalf("%s: reconcile %+v %v", when, res, rerr)
						}
						if extra := f.unreferenced(); len(extra) > 0 {
							t.Fatalf("%s: orphans after the reconcile: %v", when, extra)
						}
						f.checkReferencedExist(when + " after reconcile")
						// the sealed header is the source of truth: after the pass the
						// manifest carries the name of every object's header (#300)
						f.checkManifestObjects(when+" after reconcile", true)

						if after2 := f.snapshot(); !cacheEqual(after2, got) {
							t.Fatalf("%s: the reconcile changed the cache", when)
						}
					}
				}
			})
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestFailureInjection_aProcessKilledAtAnyStoreCallIsCompletedOrRolledBackAndReconcileLeavesNoOrphan(t *testing.T) {
	for _, lay := range layouts() {
		for _, op := range injOps(t) {
			t.Run(lay.name+"/"+op.name, func(t *testing.T) {
				t.Parallel()
				probe, _ := op.prepare(t, lay.opaque)
				if err := op.run(probe); err != nil {
					t.Fatal(err)
				}
				calls := probe.st.n
				after := probe.snapshot()
				for n := 1; n <= calls; n++ {
					f, before := op.prepare(t, lay.opaque)
					f.st.cutFrom = n
					_ = op.run(f) // the process dies here; its own answer does not matter
					when := "killed from call " + itoa(n) + "/" + itoa(calls)

					f.restart() // a new process over the same cache and store
					got := f.snapshot()
					if gone := lost(before, got); len(gone) > 0 {
						t.Fatalf("%s: notes lost: %q", when, gone)
					}
					if op.strict && !cacheEqual(got, before) && !cacheEqual(got, after) {
						t.Fatalf("%s: neither rolled back nor completed\n got %+v", when, got)
					}
					f.checkReferencedExist(when)
					f.checkManifestObjects(when, false)

					// the objects are young: the default grace leaves everything alone
					storeBefore := remoteKeysAll(t, f.mem)
					res, err := f.tr.Reconcile(DefaultReconcileGrace)
					if err != nil || res.Deleted != 0 {
						t.Fatalf("%s: a young object was judged: %+v %v", when, res, err)
					}
					if !reflect.DeepEqual(remoteKeysAll(t, f.mem), storeBefore) {
						t.Fatalf("%s: the store changed inside the grace period", when)
					}
					// aged past the grace: orphans go, referenced objects stay
					res, err = f.tr.Reconcile(0)
					if err != nil || res.Kept != 0 || res.Failed != 0 {
						t.Fatalf("%s: reconcile %+v %v", when, res, err)
					}
					f.checkReferencedExist(when + " after reconcile")
					if extra := f.unreferenced(); len(extra) > 0 {
						t.Fatalf("%s: orphans left: %v", when, extra)
					}
					if gone := lost(before, f.snapshot()); len(gone) > 0 {
						t.Fatalf("%s: notes lost by the reconcile: %q", when, gone)
					}
					// a second pass has nothing to do
					if res, err := f.tr.Reconcile(0); err != nil || res.Deleted != 0 {
						t.Fatalf("%s: second pass %+v %v", when, res, err)
					}
				}
			})
		}
	}
}

func TestFailureInjection_theOpaqueRenameNeverLeavesTheManifestAheadOfTheStore(t *testing.T) {
	// at each call of an opaque rename, the saved manifest and every object
	// it refers to exist, also while the call just before the save fails.
	for _, op := range injOps(t)[:2] {
		probe, _ := op.prepare(t, true)
		if err := op.run(probe); err != nil {
			t.Fatal(err)
		}
		for n := 1; n <= probe.st.n; n++ {
			f, _ := op.prepare(t, true)
			seen := 0
			f.st.failAt, f.st.err = n, objstore.ErrUnavailable
			_ = op.run(f)
			for id := range f.savedManifest() {
				if !has(t, f.mem, f.ks.Vault(id[:2], id)) {
					t.Fatalf("%s call %d: manifest id %s has no object", op.name, n, id)
				}
				seen++
			}
			if seen == 0 {
				t.Fatalf("%s call %d: no manifest entries to check", op.name, n)
			}
		}
	}
}

func TestFailureInjection_theOldObjectIsRetiredOnlyAfterTheLocalRename(t *testing.T) {
	// the local rename fails after the copy was stored (the source file is
	// gone at that moment): the old object must still be there and the copy
	// taken back, so the note can be found again in the store.
	for _, tc := range []struct {
		name   string
		remove string
		run    func(f *inj) error
		keys   func(t *testing.T, f *inj) (old, new string)
	}{
		{"note", "a/one.md", func(f *inj) error { return f.v.Rename("a/one.md", "b/two.md") },
			func(t *testing.T, f *inj) (string, string) {
				return keyOf(t, f.ks, "a/one.md"), keyOf(t, f.ks, "b/two.md")
			}},
		{"folder", "a", func(f *inj) error { return f.v.RenameDir("a", "z") },
			func(t *testing.T, f *inj) (string, string) {
				return keyOf(t, f.ks, "a/one.md"), keyOf(t, f.ks, "z/one.md")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInj(t, false)
			f.write("a/one.md")
			f.st.afterPut = func() {
				if err := os.RemoveAll(filepath.Join(f.root, tc.remove)); err != nil {
					t.Fatal(err)
				}
			}
			if err := tc.run(f); err == nil {
				t.Fatal("the local rename was expected to fail")
			}
			oldKey, newKey := tc.keys(t, f)
			if !has(t, f.mem, oldKey) {
				t.Fatalf("the old object %s was retired before the local rename", oldKey)
			}
			if has(t, f.mem, newKey) {
				t.Fatalf("the copy %s was left behind", newKey)
			}
		})
	}
}

func TestFailureInjection_aFailedRenameTakesBackTheFoldersItMadeWhenTheParentCannotBeResolved(t *testing.T) {
	// "new" is made, then the level below it cannot be (name too long): the
	// error path must remove "new" again.
	tooLong := strings.Repeat("x", 300)
	for _, tc := range []struct {
		name string
		run  func(f *inj) error
	}{
		{"note", func(f *inj) error { return f.v.Rename("a/one.md", "new/"+tooLong+"/two.md") }},
		{"folder", func(f *inj) error { return f.v.RenameDir("a", "new/"+tooLong+"/b") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newInj(t, false)
			f.write("a/one.md")
			if err := tc.run(f); err == nil {
				t.Fatal("expected an error")
			}
			if _, err := os.Lstat(filepath.Join(f.root, "new")); !os.IsNotExist(err) {
				t.Fatalf("the empty folder 'new' was left behind: %v", err)
			}
			if _, err := f.v.ReadNote("a/one.md"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
