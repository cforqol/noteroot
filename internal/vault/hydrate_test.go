package vault

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// countStore counts reads from the store and can force small listing pages
// or fail every call.
type countStore struct {
	objstore.Store
	gets, heads, lists atomic.Int32
	page               int
	err                error
	getHook            func(key string)
}

func (c *countStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	c.gets.Add(1)
	if c.getHook != nil {
		c.getHook(key)
	}
	if c.err != nil {
		return nil, c.err
	}
	return c.Store.Get(ctx, key)
}

func (c *countStore) Head(ctx context.Context, key string) (objstore.Info, error) {
	c.heads.Add(1)
	if c.err != nil {
		return objstore.Info{}, c.err
	}
	return c.Store.Head(ctx, key)
}

func (c *countStore) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	c.lists.Add(1)
	if c.err != nil {
		return objstore.Page{}, c.err
	}
	if c.page > 0 && (limit <= 0 || limit > c.page) {
		limit = c.page
	}
	return c.Store.List(ctx, prefix, token, limit)
}

func (c *countStore) requests() int32 { return c.gets.Load() + c.heads.Load() + c.lists.Load() }

// seed stores objects directly, as a previous machine's writes would have.
func seed(t *testing.T, st objstore.Store, objs map[string]string) {
	t.Helper()
	for k, v := range objs {
		if err := st.Put(context.Background(), k, strings.NewReader(v), int64(len(v))); err != nil {
			t.Fatal(err)
		}
	}
}

func coldVault(t *testing.T) (*Vault, string, *countStore) {
	t.Helper()
	root := t.TempDir()
	cs := &countStore{Store: objstore.NewMem()}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: cs, Keys: testKeys(t),
		VaultMarker: filepath.Join(t.TempDir(), "vault.done"), TrashMarker: filepath.Join(t.TempDir(), "trash.done")})
	return v, root, cs
}

func TestRead_aWarmCacheNeverContactsTheStore(t *testing.T) {
	v, root, cs := coldVault(t)
	write(t, root, "a.md", "warm")
	if err := writeMarker(v.remote.VaultMarker); err != nil { // the cache is complete
		t.Fatal(err)
	}
	got, err := v.Read("a.md")
	if err != nil || string(got) != "warm" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := v.Tree(); err != nil {
		t.Fatal(err)
	}
	if n := cs.requests(); n != 0 {
		t.Fatalf("%d store requests with a warm cache", n)
	}
}

func TestRead_aColdNoteIsFetchedOnceAndThenServedFromTheCache(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/dir/n%C3%B6te%20one.md": "# from the store"})
	got, err := v.Read("dir/nöte one.md")
	if err != nil || string(got) != "# from the store" {
		t.Fatalf("%q %v", got, err)
	}
	first := cs.requests()
	if first == 0 {
		t.Fatal("the store was not asked")
	}
	if b, err := os.ReadFile(filepath.Join(root, "dir", "nöte one.md")); err != nil || string(b) != "# from the store" {
		t.Fatalf("the cache holds %q %v", b, err)
	}
	if _, err := v.Read("dir/nöte one.md"); err != nil {
		t.Fatal(err)
	}
	if cs.requests() != first {
		t.Fatal("the second read went to the store")
	}
}

func TestRead_aNoteTheStoreLacksIsNotFound(t *testing.T) {
	v, _, _ := coldVault(t)
	if _, err := v.Read("nope.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestRead_anUnreachableStoreOnAColdNoteIsATypedError(t *testing.T) {
	v, _, cs := coldVault(t)
	cs.err = objstore.ErrUnavailable
	if _, err := v.Read("nope.md"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestRead_aWarmCacheIsServedWhileTheStoreIsDown(t *testing.T) {
	v, root, cs := coldVault(t)
	write(t, root, "a.md", "still here")
	cs.err = objstore.ErrUnavailable
	if got, err := v.Read("a.md"); err != nil || string(got) != "still here" {
		t.Fatalf("%q %v", got, err)
	}
	if cs.requests() != 0 {
		t.Fatal("a warm read contacted the store")
	}
}

func TestRead_aCorruptSealedFileIsRefetchedOnce(t *testing.T) {
	v0, root, _ := encVault(t)
	cs := &countStore{Store: objstore.NewMem()}
	v := v0.WithRemote(context.Background(), &Remote{Store: cs, Keys: testKeys(t)})
	if _, err := v.Write("n/a.md", []byte("TOP-SECRET body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "n", "a.md")
	b, _ := os.ReadFile(p)
	b[len(b)-3] ^= 0xff // damage the sealed bytes
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := v.Read("n/a.md")
	if err != nil || string(got) != "TOP-SECRET body" {
		t.Fatalf("%q %v", got, err)
	}
	if cs.gets.Load() != 1 {
		t.Fatalf("gets = %d", cs.gets.Load())
	}
	// A store copy that is bad too is reported, not looped on.
	_ = os.WriteFile(p, b, 0o644)
	seed(t, cs.Store, map[string]string{"s/nb/vault/n/a.md": string(b)}) // the store copy is damaged too
	if _, err := v.Read("n/a.md"); err == nil || cs.gets.Load() != 2 {
		t.Fatalf("err = %v, gets = %d", err, cs.gets.Load())
	}
}

func TestHydrate_aColdDiskIsFilledFromAPagedListingWithoutWritingToTheStore(t *testing.T) {
	v, root, cs := coldVault(t)
	cs.page = 2
	objs := map[string]string{}
	for _, n := range []string{"a.md", "b.md", "d/c.md", "d/e f.md", "ü/g.md"} {
		objs["s/nb/vault/"+escapePath(n)] = "body " + n
	}
	seed(t, cs.Store, objs)
	res, err := v.Hydrate()
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 5 || res.Skipped != 0 {
		t.Fatalf("result = %+v", res)
	}
	if cs.lists.Load() < 3 {
		t.Fatalf("lists = %d, want pages", cs.lists.Load())
	}
	for _, n := range []string{"a.md", "b.md", "d/c.md", "d/e f.md", "ü/g.md"} {
		if b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(n))); err != nil || string(b) != "body "+n {
			t.Fatalf("%s: %q %v", n, b, err)
		}
	}
	tree, err := v.Tree()
	if err != nil || len(tree.Children) == 0 {
		t.Fatalf("tree %v %v", tree, err)
	}
	// a second run is a warm one: nothing is fetched again
	gets := cs.gets.Load()
	res, err = v.Hydrate()
	if err != nil || res.Fetched != 0 || res.Skipped != 5 || cs.gets.Load() != gets {
		t.Fatalf("second run: %+v %v gets %d", res, err, cs.gets.Load())
	}
}

func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

func TestHydrate_withoutARemoteDoesNothing(t *testing.T) {
	res, err := Open(t.TempDir()).Hydrate()
	if err != nil || res != (HydrateResult{}) {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestHydrate_aKeyThatWouldEscapeTheVaultIsSkipped(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{
		"s/nb/vault/%2E%2E/escape.md": "x",
		"s/nb/vault/ok.md":            "fine",
		"s/nb/vault/a%2Fb.md":         "slash in a segment",
	})
	res, err := v.Hydrate()
	if err != nil || res.Fetched != 1 || res.Rejected != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escape.md")); err == nil {
		t.Fatal("a file was written outside the vault")
	}
}

func TestHydrate_aFailureMidwayKeepsWhatWasFetchedAndLeavesNoPartialFile(t *testing.T) {
	_, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "A", "s/nb/vault/b.md": "B"})
	fs := &failGetStore{Store: cs, failOn: "b.md"}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: fs, Keys: testKeys(t)})
	res, err := v.Hydrate()
	if !errors.Is(err, objstore.ErrUnavailable) || res.Fetched != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(root, "b.md")); err == nil {
		t.Fatal("a partial file exists")
	}
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
	// the next run finishes the job
	v = Open(root).WithRemote(context.Background(), &Remote{Store: cs, Keys: testKeys(t)})
	if res, err := v.Hydrate(); err != nil || res.Fetched != 1 || res.Skipped != 1 {
		t.Fatalf("retry: %+v %v", res, err)
	}
}

type failGetStore struct {
	objstore.Store
	failOn string
}

func (f *failGetStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if strings.Contains(key, f.failOn) {
		return nil, objstore.ErrUnavailable
	}
	return f.Store.Get(ctx, key)
}

func TestHydrate_anOpaqueNotebookComesBackWithItsNames(t *testing.T) {
	v0, _, k := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	paths := []string{"a.md", "work/b.md", "ünï/d e.md"}
	for _, p := range paths {
		if _, err := v.Write(p, []byte("body of "+p), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	_ = ks

	// a fresh disk, the same key
	fresh := t.TempDir()
	crypt.Keys.Unlock(fresh, k)
	t.Cleanup(func() { crypt.Keys.Disable(fresh) })
	fv := Open(fresh).WithRemote(context.Background(), &Remote{Store: spy.Store, Keys: testKeys(t)})
	res, err := fv.Hydrate()
	if err != nil || res.Fetched != len(paths) || !res.Opaque {
		t.Fatalf("%+v %v", res, err)
	}
	if !IsOpaque(fresh) {
		t.Fatal("the opaque layout was not restored")
	}
	for _, p := range paths {
		got, err := fv.Read(p)
		if err != nil || string(got) != "body of "+p {
			t.Fatalf("%s: %q %v", p, got, err)
		}
	}
}

func TestHydrate_theTrashComesBackToo(t *testing.T) {
	v, root, cs := coldVault(t)
	_ = root
	trash := filepath.Join(t.TempDir(), "trash")
	seed(t, cs.Store, map[string]string{
		"s/nb/trash/x_y.md":      "# trashed",
		"s/nb/trash/x_y.md.json": `{"name":"x_y.md","origPath":"x/y.md"}`,
	})
	tr := OpenTrash(v, trash)
	res, err := tr.Hydrate()
	if err != nil || res.Fetched != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	es, err := tr.List()
	if err != nil || len(es) != 1 || es[0].OrigPath != "x/y.md" {
		t.Fatalf("%+v %v", es, err)
	}
	if b, _ := os.ReadFile(filepath.Join(trash, "x_y.md")); !bytes.Equal(b, []byte("# trashed")) {
		t.Fatalf("%q", b)
	}
}

func TestRemote_aLazyStoreIsOnlyResolvedWhenSomethingMustBeFetched(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.md", "warm")
	var calls atomic.Int32
	mem := objstore.NewMem()
	seed(t, mem, map[string]string{"s/nb/vault/cold.md": "from the store"})
	v := Open(root).WithRemote(context.Background(), &Remote{Lazy: func(context.Context) (objstore.Store, objstore.Keyspace, error) {
		calls.Add(1)
		return mem, testKeys(t), nil
	}})
	if _, err := v.Read("a.md"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("the store was resolved for a warm read")
	}
	if got, err := v.Read("cold.md"); err != nil || string(got) != "from the store" {
		t.Fatalf("%q %v", got, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("resolved %d times", calls.Load())
	}
}

func TestRemote_aLazyStoreThatCannotBeResolvedSurfacesItsError(t *testing.T) {
	boom := errors.New("refused")
	v := Open(t.TempDir()).WithRemote(context.Background(), &Remote{Lazy: func(context.Context) (objstore.Store, objstore.Keyspace, error) {
		return nil, objstore.Keyspace{}, boom
	}})
	if _, err := v.Read("cold.md"); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if _, err := v.Hydrate(); !errors.Is(err, boom) {
		t.Fatalf("hydrate: %v", err)
	}
	if _, err := v.Write("w.md", []byte("x"), WriteOpts{}); !errors.Is(err, boom) {
		t.Fatalf("write: %v", err)
	}
}

func TestTrashHydrate_rejectsUnusableNamesAndNeedsARemote(t *testing.T) {
	if res, err := OpenTrash(Open(t.TempDir()), t.TempDir()).Hydrate(); err != nil || res != (HydrateResult{}) {
		t.Fatalf("no remote: %+v %v", res, err)
	}
	v, _, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{
		"s/nb/trash/notes.txt":    "not an entry",
		"s/nb/trash/a%2Fb.md":     "slash",
		"s/nb/trash/%ZZ.md":       "bad escape",
		"s/nb/trash/ok.md":        "fine",
		"s/nb/trash/x.md-1":       "old collision name",
		"s/nb/trash/x.md-1.json":  "{}",
		"s/nb/trash/ok.md.json":   "{}",
		"s/nb/trash/other.md.bak": "no",
	})
	dir := filepath.Join(t.TempDir(), "trash")
	res, err := OpenTrash(v, dir).Hydrate()
	if err != nil || res.Fetched != 4 || res.Rejected != 4 {
		t.Fatalf("%+v %v", res, err)
	}
	res, err = OpenTrash(v, dir).Hydrate()
	if err != nil || res.Fetched != 0 || res.Skipped != 4 {
		t.Fatalf("second run %+v %v", res, err)
	}
}

func TestTrashHydrate_aStoreFailureStopsTheRun(t *testing.T) {
	v, _, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/trash/a.md": "A"})
	cs.err = objstore.ErrTimeout
	if _, err := OpenTrash(v, filepath.Join(t.TempDir(), "trash")).Hydrate(); !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	cs.err = nil
	fs := &failGetStore{Store: cs, failOn: "a.md"}
	v2 := Open(t.TempDir()).WithRemote(context.Background(), &Remote{Store: fs, Keys: testKeys(t)})
	if _, err := OpenTrash(v2, filepath.Join(t.TempDir(), "trash")).Hydrate(); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("get failure: %v", err)
	}
}

func TestHydrate_aListFailureAndACacheWriteFailureAreReported(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/d/a.md": "A"})
	cs.err = objstore.ErrAccessDenied
	if _, err := v.Hydrate(); !errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("list: %v", err)
	}
	cs.err = nil
	// a file where the directory must go
	if err := os.WriteFile(filepath.Join(root, "d"), []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res, err := v.Hydrate(); err != nil || res.Rejected != 1 {
		t.Fatalf("a blocked directory concerns that object only: %+v %v", res, err)
	}
	if _, err := v.Read("d/a.md"); err == nil {
		t.Fatal("a read into a blocked directory must fail")
	}
}

func TestRead_aRefillThatCannotBeStoredIsAnError(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/d/a.md": "A"})
	if err := os.WriteFile(filepath.Join(root, "d"), []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Read("d/a.md"); err == nil {
		t.Fatal("want an error")
	}
}

func TestRemote_anObjectBeyondTheSizeBoundIsRefused(t *testing.T) {
	v, _, cs := coldVault(t)
	big := strings.Repeat("x", int(maxObject)+1)
	seed(t, cs.Store, map[string]string{"s/nb/vault/big.md": big})
	if _, err := v.Read("big.md"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestRemote_aLazyFailureReachesEveryRemoteOperation(t *testing.T) {
	boom := errors.New("refused")
	rm := Open(t.TempDir()).WithRemote(context.Background(), &Remote{Lazy: func(context.Context) (objstore.Store, objstore.Keyspace, error) {
		return nil, objstore.Keyspace{}, boom
	}}).remote
	if err := rm.put("k", nil); !errors.Is(err, boom) {
		t.Errorf("put: %v", err)
	}
	if err := rm.del("k"); !errors.Is(err, boom) {
		t.Errorf("del: %v", err)
	}
	rm.drop("k") // best effort, silent
	if err := rm.putTrash("n.md", nil, nil); !errors.Is(err, boom) {
		t.Errorf("putTrash: %v", err)
	}
	if err := rm.delTrash("n.md"); !errors.Is(err, boom) {
		t.Errorf("delTrash: %v", err)
	}
	if _, err := rm.get("k"); !errors.Is(err, boom) {
		t.Errorf("get: %v", err)
	}
	if err := rm.list("p/", func(objstore.Info) error { return nil }); !errors.Is(err, boom) {
		t.Errorf("list: %v", err)
	}
	if _, err := OpenTrash(Open(t.TempDir()).WithRemote(context.Background(), &Remote{Lazy: rm.Lazy}), t.TempDir()).Hydrate(); !errors.Is(err, boom) {
		t.Errorf("trash hydrate: %v", err)
	}
}

func TestRemote_aCallbackErrorStopsTheListing(t *testing.T) {
	v, _, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "A", "s/nb/vault/b.md": "B"})
	stop := errors.New("stop")
	n := 0
	err := v.remote.list("s/nb/vault/", func(objstore.Info) error { n++; return stop })
	if !errors.Is(err, stop) || n != 1 {
		t.Fatalf("n = %d, err = %v", n, err)
	}
}

func TestRead_anOpaqueNoteMissingFromTheCacheIsRefetchedByItsId(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	cs := &countStore{Store: objstore.NewMem()}
	v := v0.WithRemote(context.Background(), &Remote{Store: cs, Keys: testKeys(t)})
	if _, err := v.Write("clients/acme.md", []byte("opaque body"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("clients/acme.md")
	if err := os.Remove(filepath.Join(root, id[:2], id)); err != nil {
		t.Fatal(err)
	}
	got, err := v.Read("clients/acme.md")
	if err != nil || string(got) != "opaque body" {
		t.Fatalf("%q %v", got, err)
	}
	before := cs.requests()
	if _, err := v.Read("unknown.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if cs.requests() != before {
		t.Fatal("a name the index does not know must not cost a store request")
	}
}

func TestTree_aColdDiskIsListedFromTheStoreOnce(t *testing.T) {
	v, _, cs := coldVault(t)
	cs.page = 2
	seed(t, cs.Store, map[string]string{
		"s/nb/vault/a.md": "A", "s/nb/vault/d/b.md": "B", "s/nb/vault/d/c.md": "C", "s/nb/vault/e.md": "E",
	})
	tree, err := v.Tree()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	var walk func(n *Node)
	walk = func(n *Node) {
		for _, c := range n.Children {
			if !c.IsDir {
				names[c.Path] = true
			}
			walk(c)
		}
	}
	walk(tree)
	for _, want := range []string{"a.md", "d/b.md", "d/c.md", "e.md"} {
		if !names[want] {
			t.Errorf("tree lacks %s: %v", want, names)
		}
	}
	if cs.lists.Load() < 2 {
		t.Fatalf("lists = %d, want a paged listing", cs.lists.Load())
	}
	before := cs.requests()
	if _, err := v.Tree(); err != nil {
		t.Fatal(err)
	}
	if cs.requests() != before {
		t.Fatal("the second tree went to the store")
	}
}

func TestTree_anEmptyNotebookAsksTheStoreOnlyOnce(t *testing.T) {
	v, _, cs := coldVault(t)
	if _, err := v.Tree(); err != nil {
		t.Fatal(err)
	}
	n := cs.requests()
	if n == 0 {
		t.Fatal("a cold notebook must ask the store")
	}
	if _, err := v.Tree(); err != nil || cs.requests() != n {
		t.Fatalf("second tree: err %v, requests %d -> %d", err, n, cs.requests())
	}
}

func TestTree_aColdDiskWithADownStoreIsATypedErrorNotAnEmptyTree(t *testing.T) {
	v, _, cs := coldVault(t)
	cs.err = objstore.ErrUnavailable
	if _, err := v.Tree(); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	cs.err = nil // and the next call, with the store back, works
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "A"})
	tree, err := v.Tree()
	if err != nil || len(tree.Children) != 1 {
		t.Fatalf("%v %v", tree, err)
	}
}

func TestTree_aReadBeforeTheTreeDoesNotHideTheRestOfTheNotebook(t *testing.T) {
	v, _, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "A", "s/nb/vault/b.md": "B", "s/nb/vault/c.md": "C"})
	if _, err := v.Read("a.md"); err != nil {
		t.Fatal(err)
	}
	tree, err := v.Tree()
	if err != nil || len(tree.Children) != 3 {
		t.Fatalf("tree has %d entries, err %v", len(tree.Children), err)
	}
}

func TestTree_aFailedHydrationIsRetriedNotMistakenForAFinishedOne(t *testing.T) {
	_, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "A", "s/nb/vault/b.md": "B"})
	rem := &Remote{Store: &failGetStore{Store: cs, failOn: "b.md"}, Keys: testKeys(t),
		VaultMarker: filepath.Join(t.TempDir(), "vault.done")}
	v := Open(root).WithRemote(context.Background(), rem)
	if _, err := v.Tree(); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("first tree: %v", err)
	}
	if _, err := v.Tree(); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("the second tree must fail again, not show a partial notebook: %v", err)
	}
	rem.Store = cs
	v = Open(root).WithRemote(context.Background(), rem)
	tree, err := v.Tree()
	if err != nil || len(tree.Children) != 2 {
		t.Fatalf("after the store recovered: %d entries, %v", len(tree.Children), err)
	}
}

func TestHydrate_aSymlinkInsideTheVaultCannotLeadAKeyOutside(t *testing.T) {
	v, root, cs := coldVault(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skip("no symlinks here")
	}
	seed(t, cs.Store, map[string]string{"s/nb/vault/link/x.md": "planted"})
	if res, err := v.Hydrate(); err != nil || res.Rejected != 1 || res.Fetched != 0 {
		t.Fatalf("a key through a symlink is rejected: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "x.md")); err == nil {
		t.Fatal("a file was written outside the vault")
	}
}

func TestHydrate_keysNamingHiddenFilesAreRejected(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{
		"s/nb/vault/.nr-manifest":    "flip the layout",
		"s/nb/vault/.nr-state/x":     "state",
		"s/nb/vault/d/.hidden.md":    "hidden",
		"s/nb/vault/%2Enr-manifest":  "encoded dot",
		"s/nb/vault/visible.md":      "fine",
		"s/nb/vault/d/.git/config.x": "git",
	})
	res, err := v.Hydrate()
	if err != nil || res.Fetched != 1 || res.Rejected != 5 {
		t.Fatalf("%+v %v", res, err)
	}
	if IsOpaque(root) {
		t.Fatal("a planted manifest flipped the layout")
	}
}

func TestHydrate_anOpaqueRunThatStopsHalfwayStillMarksTheLayout(t *testing.T) {
	v0, _, k := opaqueVault(t)
	v, spy, _ := withSpy(t, v0)
	for _, p := range []string{"a.md", "b.md", "c.md"} {
		if _, err := v.Write(p, []byte("x"+p), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	fresh := t.TempDir()
	crypt.Keys.Unlock(fresh, k)
	t.Cleanup(func() { crypt.Keys.Disable(fresh) })
	fs := &failGetStore{Store: spy.Store, failOn: "/"} // every get fails
	fv := Open(fresh).WithRemote(context.Background(), &Remote{Store: fs, Keys: testKeys(t)})
	if _, err := fv.Hydrate(); err == nil {
		t.Fatal("want a failure")
	}
	if !IsOpaque(fresh) {
		t.Fatal("a half run must not leave the notebook looking plain")
	}
}

func TestRead_aRefillWaitsForAConcurrentWriteAndDoesNotOverwriteIt(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "OLD store copy"})
	mu := v.stripe("a.md")
	mu.Lock() // a write to a.md is in flight
	done := make(chan string, 1)
	go func() {
		b, _ := v.Read("a.md")
		done <- string(b)
	}()
	time.Sleep(50 * time.Millisecond)
	write(t, root, "a.md", "NEW local write")
	mu.Unlock()
	select {
	case got := <-done:
		if got != "NEW local write" {
			t.Fatalf("read %q: the older store copy replaced a concurrent write", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read never finished")
	}
	if cs.gets.Load() != 0 {
		t.Fatal("the store was read although the file had appeared")
	}
}

func TestWarmFromRemote_aCompleteCacheMakesNoRequestAndAnIncompleteOneWritesTheMarkerOnlyAtTheEnd(t *testing.T) {
	v, _, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "A"})
	if markerDone(v.remote.VaultMarker) {
		t.Fatal("a marker before the first run")
	}
	cs.err = objstore.ErrTimeout
	if err := v.WarmFromRemote(); !errors.Is(err, objstore.ErrTimeout) || markerDone(v.remote.VaultMarker) {
		t.Fatalf("failed run: %v marker %v", err, markerDone(v.remote.VaultMarker))
	}
	cs.err = nil
	if err := v.WarmFromRemote(); err != nil || !markerDone(v.remote.VaultMarker) {
		t.Fatalf("run: %v", err)
	}
	n := cs.requests()
	if err := v.WarmFromRemote(); err != nil || cs.requests() != n {
		t.Fatalf("a complete cache asked the store: %v", err)
	}
	// without markers configured nothing is listed
	plain := Open(t.TempDir()).WithRemote(context.Background(), &Remote{Store: cs, Keys: testKeys(t)})
	before := cs.requests()
	if err := plain.WarmFromRemote(); err != nil || cs.requests() != before {
		t.Fatalf("no marker configured: %v", err)
	}
	if err := OpenTrash(plain, t.TempDir()).WarmFromRemote(); err != nil || cs.requests() != before {
		t.Fatalf("trash without marker: %v", err)
	}
}

func TestTrashWarmFromRemote_retriesUntilItFinishes(t *testing.T) {
	v, _, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/trash/a.md": "A", "s/nb/trash/a.md.json": `{"origPath":"a.md"}`})
	dir := filepath.Join(t.TempDir(), "trash")
	tr := OpenTrash(v, dir)
	cs.err = objstore.ErrUnavailable
	if err := tr.WarmFromRemote(); err == nil || markerDone(v.remote.TrashMarker) {
		t.Fatalf("failed run: %v", err)
	}
	cs.err = nil
	if err := tr.WarmFromRemote(); err != nil || !markerDone(v.remote.TrashMarker) {
		t.Fatalf("run: %v", err)
	}
	if es, _ := tr.List(); len(es) != 1 {
		t.Fatalf("entries = %+v", es)
	}
}

func TestCacheWriteAndMarker_failuresLeaveNothingBehind(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cacheWrite(filepath.Join(blocker, "a.md"), []byte("b")); err == nil {
		t.Fatal("a parent that is a file must fail")
	}
	if err := writeMarker(filepath.Join(blocker, "m.done")); err == nil {
		t.Fatal("a marker under a file must fail")
	}
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := cacheWrite(filepath.Join(ro, "a.md"), []byte("b")); err == nil {
			t.Fatal("a read only directory must fail")
		}
	}
	if ents, _ := os.ReadDir(ro); len(ents) != 0 {
		t.Fatalf("left behind: %v", ents)
	}
}

func TestHydrate_oneConflictingObjectDoesNotStopTheRest(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{
		"s/nb/vault/a.md":   "A",
		"s/nb/vault/a.md/b": "under a note",
		"s/nb/vault/z.md":   "Z",
		"s/nb/vault/dir.md": "folder in the way",
	})
	if err := os.Mkdir(filepath.Join(root, "dir.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := v.Hydrate()
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected < 2 {
		t.Fatalf("%+v", res)
	}
	if b, err := os.ReadFile(filepath.Join(root, "z.md")); err != nil || string(b) != "Z" {
		t.Fatalf("z.md was not fetched: %q %v", b, err)
	}
}

func TestHydrate_anObjectDeletedAfterTheListingIsSkipped(t *testing.T) {
	v, root, cs := coldVault(t)
	seed(t, cs.Store, map[string]string{"s/nb/vault/a.md": "A", "s/nb/vault/b.md": "B"})
	cs.getHook = func(key string) {
		if strings.HasSuffix(key, "a.md") {
			_ = cs.Delete(context.Background(), key)
		}
	}
	res, err := v.Hydrate()
	if err != nil || res.Fetched != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(root, "b.md")); err != nil {
		t.Fatal(err)
	}
}

func TestCacheWrite_aFailedRenameLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a.md"), 0o755); err != nil { // a folder where the file goes
		t.Fatal(err)
	}
	if err := cacheWrite(filepath.Join(dir, "a.md"), []byte("x")); err == nil {
		t.Fatal("renaming over a folder must fail")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("left behind: %v", ents)
	}
}

func TestMarkOpaque_failuresAreReported(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := markOpaque(filepath.Join(file, "root")); err == nil {
		t.Fatal("a root under a file must fail")
	}
}
