package storemigrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
)

const (
	opaqueA = "ab0123456789abcdef0123456789abcd"
	opaqueB = "cd0123456789abcdef0123456789abcd"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// book lays out the three directories of a notebook under a temp root.
func book(t *testing.T, slug string) LocalBook {
	t.Helper()
	root := filepath.Join(t.TempDir(), slug)
	b := LocalBook{
		Slug:      slug,
		Encrypted: slug == "secret",
		Vault:     filepath.Join(root, "vault"),
		Trash:     filepath.Join(root, ".notebook", "trash"),
		Resources: filepath.Join(root, ".notebook", "resources"),
	}
	for _, d := range []string{b.Vault, b.Trash, b.Resources} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func blobPath(b LocalBook, sha string) string { return filepath.Join(b.Resources, sha[:2], sha) }

func listKeys(t *testing.T, st objstore.Store, prefix string, limit int) []string {
	t.Helper()
	var out []string
	tok := ""
	for {
		p, err := st.List(context.Background(), prefix, tok, limit)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range p.Items {
			out = append(out, it.Key)
		}
		if p.Next == "" {
			return out
		}
		tok = p.Next
	}
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("keys:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestLocalStore_plainNotesUseTheVaultPathKeys(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "a.md"), "# a")
	write(t, filepath.Join(b.Vault, "sub dir", "b c.md"), "# b")
	write(t, filepath.Join(b.Vault, "ünï", "100%.md"), "# u")
	write(t, filepath.Join(b.Vault, "plain.txt"), "not a note")
	write(t, filepath.Join(b.Vault, ".hidden.md"), "hidden")
	write(t, filepath.Join(b.Vault, ".git", "HEAD"), "ref")
	write(t, filepath.Join(b.Vault, ".nr-manifest"), "m")
	write(t, filepath.Join(b.Vault, ".obsidian", "x.md"), "cfg")
	write(t, filepath.Join(b.Vault, "a.md.swp"), "swap")
	write(t, filepath.Join(b.Vault, "draft.md~"), "backup")
	write(t, filepath.Join(b.Vault, "x.md.tmp"), "temp")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	p := srcID + "/work/vault/"
	eq(t, listKeys(t, s, "", 100), []string{
		p + "a.md", p + "sub%20dir/b%20c.md", p + "%C3%BCn%C3%AF/100%25.md",
	})
}

func TestLocalStore_keysDecodeBackToTheVaultPath(t *testing.T) {
	b := book(t, "work")
	rels := []string{"a b.md", "a%20b.md", "d/é.md", "x#y?z.md", "tab\there.md", "q\"uote.md"}
	for _, r := range rels {
		write(t, filepath.Join(b.Vault, filepath.FromSlash(r)), r)
	}
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	got := map[string]bool{}
	for _, k := range listKeys(t, s, "", 100) {
		segs := strings.Split(strings.TrimPrefix(k, srcID+"/work/vault/"), "/")
		for i, sg := range segs {
			d, err := url.PathUnescape(sg)
			if err != nil {
				t.Fatal(err)
			}
			segs[i] = d
		}
		got[strings.Join(segs, "/")] = true
	}
	for _, r := range rels {
		if !got[r] {
			t.Errorf("%q has no key that decodes to it: %v", r, got)
		}
	}
	if len(got) != len(rels) {
		t.Errorf("keys collide: %v", got)
	}
}

func TestLocalStore_opaqueNotesKeepTheirIdsAndTheManifestStaysLocal(t *testing.T) {
	b := book(t, "secret")
	write(t, filepath.Join(b.Vault, ".nr-manifest"), "sealed manifest")
	write(t, filepath.Join(b.Vault, "ab", opaqueA), "sealed-a")
	write(t, filepath.Join(b.Vault, "cd", opaqueB), "sealed-b")
	write(t, filepath.Join(b.Vault, "cd", opaqueA), "wrong fan-out folder")
	write(t, filepath.Join(b.Vault, "ab", "."+opaqueA+".conv.123"), "conversion temp")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	p := srcID + "/secret/vault/"
	eq(t, listKeys(t, s, "", 100), []string{p + "ab/" + opaqueA, p + "cd/" + opaqueB})
	rc, err := s.Get(context.Background(), p+"ab/"+opaqueA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	if body, _ := io.ReadAll(rc); string(body) != "sealed-a" {
		t.Fatalf("body %q", body)
	}
}

func TestLocalStore_trashEntriesAndTheirRecords(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Trash, "old note.md"), "# old")
	write(t, filepath.Join(b.Trash, "old note.md.json"), `{"name":"old note.md"}`)
	write(t, filepath.Join(b.Trash, "legacy.md-2"), "dup")
	write(t, filepath.Join(b.Trash, opaqueA), "sealed")
	write(t, filepath.Join(b.Trash, opaqueA+".json"), "{}")
	write(t, filepath.Join(b.Trash, "random.bin"), "not an entry")
	write(t, filepath.Join(b.Trash, "random.bin.json"), "record of nothing")
	write(t, filepath.Join(b.Trash, ".hidden.md"), "hidden")
	write(t, filepath.Join(b.Trash, "dir", "x.md"), "nested")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	p := srcID + "/work/trash/"
	eq(t, listKeys(t, s, "", 100), []string{
		p + "old%20note.md", p + "old%20note.md.json", p + "legacy.md-2", p + opaqueA, p + opaqueA + ".json",
	})
}

func TestLocalStore_blobsAreBareShasForASourceAndScopedForASink(t *testing.T) {
	b := book(t, "work")
	one, two := shaOf("one"), shaOf("two")
	write(t, blobPath(b, one), "one")
	write(t, blobPath(b, two), "two")
	write(t, filepath.Join(b.Resources, "ff", one), "wrong fan-out")
	write(t, filepath.Join(b.Resources, "xx", "notasha"), "junk")
	write(t, filepath.Join(b.Resources, one[:2], "."+one+".tmp"), "temp")
	write(t, filepath.Join(b.Resources, "stray"), "file at the top")
	src := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	eq(t, listKeys(t, src, "", 100), []string{one, two})
	sink := &LocalStore{ID: dstID, Books: []LocalBook{b}, Sink: true}
	eq(t, listKeys(t, sink, "", 100), []string{dstID + "/work/blobs/" + one, dstID + "/work/blobs/" + two})
}

func TestLocalStore_aBlobSharedByTwoNotebooksIsOneObject(t *testing.T) {
	a, b := book(t, "a"), book(t, "b")
	sha := shaOf("same")
	write(t, blobPath(a, sha), "same")
	write(t, blobPath(b, sha), "same")
	s := &LocalStore{ID: srcID, Books: []LocalBook{a, b}}
	eq(t, listKeys(t, s, "", 100), []string{sha})
	if info, err := s.Head(context.Background(), sha); err != nil || info.Size != 4 {
		t.Fatalf("%+v %v", info, err)
	}
}

func TestLocalStore_symlinksAreNeverFollowedOrListed(t *testing.T) {
	b := book(t, "work")
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret.md"), "outside")
	write(t, filepath.Join(outside, "inner", "n.md"), "outside dir")
	write(t, filepath.Join(b.Vault, "real.md"), "real")
	for link, target := range map[string]string{
		filepath.Join(b.Vault, "link.md"):    filepath.Join(outside, "secret.md"),
		filepath.Join(b.Vault, "linkdir"):    filepath.Join(outside, "inner"),
		filepath.Join(b.Trash, "t.md"):       filepath.Join(outside, "secret.md"),
		blobPath(b, strings.Repeat("a", 64)): filepath.Join(outside, "secret.md"),
		filepath.Join(b.Resources, "bb"):     filepath.Join(outside, "inner"),
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	eq(t, listKeys(t, s, "", 100), []string{srcID + "/work/vault/real.md"})
	if _, err := s.Get(context.Background(), srcID+"/work/vault/link.md"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("a symlink was readable: %v", err)
	}
}

func TestLocalStore_aSymlinkedNotebookRootIsResolved(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "a.md"), "a")
	link := filepath.Join(t.TempDir(), "vaultlink")
	if err := os.Symlink(b.Vault, link); err != nil {
		t.Fatal(err)
	}
	b.Vault = link
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	eq(t, listKeys(t, s, "", 100), []string{srcID + "/work/vault/a.md"})
}

func TestLocalStore_theMarkerIsSyntheticReadableAndNotListed(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "a.md"), "a")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	ctx := context.Background()
	m, err := objstore.ReadMarker(ctx, s)
	if err != nil || m.StoreID != srcID || m.FormatVersion != objstore.MarkerFormat {
		t.Fatalf("%+v %v", m, err)
	}
	if info, err := s.Head(ctx, objstore.MarkerKey); err != nil || info.Key != objstore.MarkerKey || info.Size == 0 {
		t.Fatalf("%+v %v", info, err)
	}
	for _, k := range listKeys(t, s, "", 100) {
		if k == objstore.MarkerKey {
			t.Fatal("the marker is listed")
		}
	}
}

func TestLocalStore_paginationCoversEveryKeyOnceInOrder(t *testing.T) {
	b := book(t, "work")
	for i := 0; i < 25; i++ {
		write(t, filepath.Join(b.Vault, fmt.Sprintf("n%02d.md", i)), "x")
	}
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	ctx := context.Background()
	for _, limit := range []int{1, 4, 25, 26, 0, -1} {
		got := listKeys(t, s, "", limit)
		if len(got) != 25 || !sort.StringsAreSorted(got) {
			t.Fatalf("limit %d: %d keys, sorted=%v", limit, len(got), sort.StringsAreSorted(got))
		}
	}
	first, err := s.List(ctx, "", "", 4)
	if err != nil || len(first.Items) != 4 || first.Next != first.Items[3].Key {
		t.Fatalf("%+v %v", first, err)
	}
	last, err := s.List(ctx, "", "", 25)
	if err != nil || last.Next != "" || len(last.Items) != 25 {
		t.Fatalf("a full last page must end the listing: %+v %v", last, err)
	}
}

func TestLocalStore_aListingKeepsItsSnapshotAndANewOneSeesNewFiles(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "a.md"), "a")
	write(t, filepath.Join(b.Vault, "b.md"), "b")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	ctx := context.Background()
	first, err := s.List(ctx, "", "", 1)
	if err != nil || len(first.Items) != 1 {
		t.Fatalf("%+v %v", first, err)
	}
	write(t, filepath.Join(b.Vault, "a2.md"), "added mid-listing")
	rest := listFrom(t, s, first.Next)
	if len(rest) != 1 || !strings.HasSuffix(rest[0], "/b.md") {
		t.Fatalf("a running listing changed: %v", rest)
	}
	if got := listKeys(t, s, "", 100); len(got) != 3 {
		t.Fatalf("a new listing must see the file: %v", got)
	}
}

func listFrom(t *testing.T, s objstore.Store, tok string) []string {
	t.Helper()
	var out []string
	for tok != "" {
		p, err := s.List(context.Background(), "", tok, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range p.Items {
			out = append(out, it.Key)
		}
		tok = p.Next
	}
	return out
}

func TestLocalStore_aTokenWithoutASnapshotStartsOne(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "a.md"), "a")
	write(t, filepath.Join(b.Vault, "b.md"), "b")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	if got := listFrom(t, s, srcID+"/work/vault/a.md"); len(got) != 1 {
		t.Fatalf("%v", got)
	}
}

func TestLocalStore_listHonoursThePrefix(t *testing.T) {
	a, b := book(t, "a"), book(t, "b")
	write(t, filepath.Join(a.Vault, "n.md"), "a")
	write(t, filepath.Join(a.Trash, "t.md"), "t")
	write(t, filepath.Join(b.Vault, "n.md"), "b")
	s := &LocalStore{ID: srcID, Books: []LocalBook{a, b}}
	eq(t, listKeys(t, s, srcID+"/a/", 100), []string{srcID + "/a/vault/n.md", srcID + "/a/trash/t.md"})
	eq(t, listKeys(t, s, srcID+"/a/trash/", 1), []string{srcID + "/a/trash/t.md"})
	if got := listKeys(t, s, "nothing/", 100); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	if _, err := s.List(context.Background(), "../x", "", 10); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("bad prefix: %v", err)
	}
}

func TestLocalStore_getAndHeadReadTheCurrentFile(t *testing.T) {
	b := book(t, "work")
	path := filepath.Join(b.Vault, "a.md")
	write(t, path, "short")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	ctx := context.Background()
	key := srcID + "/work/vault/a.md"
	_ = listKeys(t, s, "", 10)
	write(t, path, "now longer")
	info, err := s.Head(ctx, key)
	if err != nil || info.Size != 10 || info.Key != key || info.ModTime.IsZero() {
		t.Fatalf("%+v %v", info, err)
	}
	rc, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "now longer" {
		t.Fatalf("%q", body)
	}
}

func TestLocalStore_aMissOrAVanishedFileIsNotFoundAndANewFileIsFoundOnce(t *testing.T) {
	b := book(t, "work")
	path := filepath.Join(b.Vault, "a.md")
	write(t, path, "a")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	ctx := context.Background()
	key := srcID + "/work/vault/a.md"
	_ = listKeys(t, s, "", 10)
	_ = os.Remove(path)
	if _, err := s.Head(ctx, key); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("vanished: %v", err)
	}
	if _, err := s.Get(ctx, key); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("vanished: %v", err)
	}
	write(t, filepath.Join(b.Vault, "later.md"), "later")
	if _, err := s.Head(ctx, srcID+"/work/vault/later.md"); err != nil {
		t.Fatalf("a file added after the snapshot: %v", err)
	}
	if _, err := s.Get(ctx, srcID+"/work/vault/never.md"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	for _, k := range []string{"", "/abs", "a/../b", srcID + "/work/vault/"} {
		if _, err := s.Head(ctx, k); !errors.Is(err, objstore.ErrBadKey) {
			t.Errorf("%q: %v", k, err)
		}
	}
}

func TestLocalStore_aFileSwappedForASymlinkAfterTheSnapshotIsRefused(t *testing.T) {
	b := book(t, "work")
	path := filepath.Join(b.Vault, "a.md")
	write(t, path, "a")
	outside := filepath.Join(t.TempDir(), "o.md")
	write(t, outside, "outside")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	_ = listKeys(t, s, "", 10)
	_ = os.Remove(path)
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background(), srcID+"/work/vault/a.md"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestLocalStore_missingDirectoriesAndInvalidSlugsAreSkipped(t *testing.T) {
	good := book(t, "good")
	write(t, filepath.Join(good.Vault, "a.md"), "a")
	gone := LocalBook{Slug: "gone", Vault: filepath.Join(t.TempDir(), "x"), Trash: filepath.Join(t.TempDir(), "y"), Resources: filepath.Join(t.TempDir(), "z")}
	bad := book(t, "bad")
	bad.Slug = "../bad"
	write(t, filepath.Join(bad.Vault, "a.md"), "a")
	s := &LocalStore{ID: srcID, Books: []LocalBook{gone, bad, good}}
	eq(t, listKeys(t, s, "", 10), []string{srcID + "/good/vault/a.md"})
	if _, err := (&LocalStore{ID: "short", Books: []LocalBook{good}}).List(context.Background(), "", "", 10); err == nil {
		t.Fatal("a store id that is not 32 hex was accepted")
	}
}

func TestLocalStore_anUnreadableDirectoryFailsTheListingInsteadOfShrinkingIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "locked", "a.md"), "a")
	if err := os.Chmod(filepath.Join(b.Vault, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(b.Vault, "locked"), 0o755) })
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	_, err := s.List(context.Background(), "", "", 10)
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), b.Vault) {
		t.Fatal("the error names a path")
	}
}

func TestLocalStore_aCancelledContextStopsTheListing(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "a.md"), "a")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.List(ctx, "", "", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if _, err := s.Get(ctx, srcID+"/work/vault/a.md"); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if _, err := s.Head(ctx, srcID+"/work/vault/a.md"); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

func TestLocalStore_onlyKeepsTheNamedNotebooksIncludingTheirBlobs(t *testing.T) {
	a, b := book(t, "a"), book(t, "b")
	write(t, filepath.Join(a.Vault, "n.md"), "a")
	write(t, filepath.Join(b.Vault, "n.md"), "b")
	write(t, blobPath(a, shaOf("a")), "a")
	write(t, blobPath(b, shaOf("b")), "b")
	s := &LocalStore{ID: srcID, Books: []LocalBook{a, b}}
	only := s.Only([]string{"b", "unknown"})
	eq(t, listKeys(t, only, "", 10), []string{srcID + "/b/vault/n.md", shaOf("b")})
	if only.ID != srcID || only.Sink || len(s.Books) != 2 {
		t.Fatalf("the original changed or the copy lost its identity: %+v", only)
	}
	if got := listKeys(t, s.Only(nil), "", 10); len(got) != 0 {
		t.Fatalf("no notebooks selected must list nothing: %v", got)
	}
}

// fixed lists a canned set of keys, in pages of the asked size.
type fixed struct {
	objstore.Store
	keys []string
}

func newFixed(t *testing.T, keys ...string) *fixed {
	t.Helper()
	m := objstore.NewMem()
	for _, k := range keys {
		put(t, m, k, "x")
	}
	return &fixed{Store: m, keys: keys}
}

func TestOnly_scopesAnObjectStoreViewToNotebookPrefixes(t *testing.T) {
	st := newFixed(t,
		objstore.MarkerKey,
		srcID+"/a/vault/n.md", srcID+"/a/trash/t.md", srcID+"/a/blobs/"+shaOf("a"),
		srcID+"/ab/vault/n.md", srcID+"/b/vault/n.md", srcID+"/stray",
		"00000000000000000000000000000099/a/vault/z.md", shaOf("bare"))
	got := listKeys(t, Only(st, srcID, []string{"a"}), "", 2)
	eq(t, got, []string{objstore.MarkerKey, srcID + "/a/vault/n.md", srcID + "/a/trash/t.md", srcID + "/a/blobs/" + shaOf("a")})
	if _, ok := get(t, Only(st, srcID, nil), srcID+"/a/vault/n.md"); !ok {
		t.Fatal("reads pass through")
	}
}

func TestNotesOnly_keepsVaultAndTrashAndTheMarker(t *testing.T) {
	st := newFixed(t,
		objstore.MarkerKey,
		srcID+"/a/vault/n.md", srcID+"/a/vault/ab/"+opaqueA, srcID+"/a/trash/t.md", srcID+"/a/trash/t.md.json",
		srcID+"/a/git/manifest", srcID+"/a/backups/1-state.db", srcID+"/a/platform/1.db", srcID+"/a/blobs/"+shaOf("a"),
		srcID+"/.key-fingerprint", srcID+"/meta/prefs.json", srcID+"/a/meta/x", shaOf("bare"),
		srcID+"/a/vaultish/x")
	eq(t, listKeys(t, NotesOnly(st, srcID), "", 3), []string{
		objstore.MarkerKey, srcID + "/a/vault/n.md", srcID + "/a/vault/ab/" + opaqueA,
		srcID + "/a/trash/t.md", srcID + "/a/trash/t.md.json",
	})
}

func TestFilters_failuresPassThroughAndThePageTokenIsTheStoresOwn(t *testing.T) {
	st := &failList{err: objstore.ErrUnavailable}
	if _, err := NotesOnly(st, srcID).List(context.Background(), "", "", 10); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if _, err := Only(st, srcID, []string{"a"}).List(context.Background(), "", "", 10); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	m := newFixed(t, srcID+"/a/git/1", srcID+"/a/git/2", srcID+"/a/vault/n.md")
	p, err := NotesOnly(m, srcID).List(context.Background(), "", "", 2)
	if err != nil || len(p.Items) != 0 || p.Next == "" {
		t.Fatalf("a page of dropped keys is empty but not the end: %+v %v", p, err)
	}
}

type failList struct {
	objstore.Store
	err error
}

func (f *failList) List(context.Context, string, string, int) (objstore.Page, error) {
	return objstore.Page{}, f.err
}

// seedLocal builds two notebooks (plain with trash and blobs, and opaque).
func seedLocal(t *testing.T) (*LocalStore, map[string]string) {
	t.Helper()
	w, o := book(t, "work"), book(t, "secret")
	one, two := shaOf("blob-one"), shaOf("blob-two")
	want := map[string]string{
		srcID + "/work/vault/a.md":            "# a",
		srcID + "/work/vault/sub%20dir/b.md":  "# b longer",
		srcID + "/work/trash/old.md":          "# old",
		srcID + "/work/trash/old.md.json":     `{"name":"old.md"}`,
		srcID + "/secret/vault/ab/" + opaqueA: "sealed-a",
		srcID + "/secret/trash/" + opaqueB:    "sealed-trash",
		one:                                   "blob-one",
		two:                                   "blob-two",
	}
	write(t, filepath.Join(w.Vault, "a.md"), "# a")
	write(t, filepath.Join(w.Vault, "sub dir", "b.md"), "# b longer")
	write(t, filepath.Join(w.Trash, "old.md"), "# old")
	write(t, filepath.Join(w.Trash, "old.md.json"), `{"name":"old.md"}`)
	write(t, filepath.Join(o.Vault, ".nr-manifest"), "m")
	write(t, filepath.Join(o.Vault, "ab", opaqueA), "sealed-a")
	write(t, filepath.Join(o.Trash, opaqueB), "sealed-trash")
	write(t, blobPath(w, one), "blob-one")
	write(t, blobPath(o, two), "blob-two")
	return &LocalStore{ID: srcID, Books: []LocalBook{w, o}}, want
}

func localDeps(t *testing.T, s *LocalStore) Deps {
	t.Helper()
	return Deps{
		Src: s, Dst: objstore.NewMem(), Dir: t.TempDir(),
		Notebooks: func() []string { return []string{"work", "secret"} },
		LiveBlobs: func(_ context.Context, slug string) (map[string]bool, error) {
			if slug == "work" {
				return map[string]bool{shaOf("blob-one"): true}, nil
			}
			return map[string]bool{shaOf("blob-two"): true}, nil
		},
	}
}

func TestLocalStore_copiesToAnObjectStoreAndVerifies(t *testing.T) {
	s, want := seedLocal(t)
	d := localDeps(t, s)
	ctx := context.Background()
	plan, err := BuildPlan(ctx, d, srcID)
	if err != nil {
		t.Fatal(err)
	}
	// 6 notebook objects + 2 verbatim blobs + 2 scoped
	if plan.Objects != 10 || plan.Notebooks != 2 {
		t.Fatalf("%+v", plan)
	}
	m, err := Start(d, testLoc, srcID, dstID, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, d, &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		dk := k
		if strings.HasPrefix(k, srcID+"/") {
			dk = dstID + strings.TrimPrefix(k, srcID)
		}
		got, ok := get(t, d.Dst, dk)
		if !ok || got != v {
			t.Errorf("%s = %q %v, want %q", dk, got, ok, v)
		}
	}
	for _, k := range []string{dstID + "/work/blobs/" + shaOf("blob-one"), dstID + "/secret/blobs/" + shaOf("blob-two")} {
		if _, ok := get(t, d.Dst, k); !ok {
			t.Errorf("missing scoped %s", k)
		}
	}
	if mk, err := objstore.ReadMarker(ctx, d.Dst); err != nil || mk.StoreID != dstID {
		t.Fatalf("%+v %v", mk, err)
	}
}

func TestLocalStore_aKilledCopyResumesWithoutRecopying(t *testing.T) {
	s, _ := seedLocal(t)
	d := localDeps(t, s)
	pl := &putLog{}
	d.Dst = logStore{Store: d.Dst, log: pl}
	ctx := context.Background()
	plan, _ := BuildPlan(ctx, d, srcID)
	m, err := Start(d, testLoc, srcID, dstID, plan)
	if err != nil {
		t.Fatal(err)
	}
	killed := errors.New("kill")
	d.Hook = func(n int64) error {
		if n == 4 {
			return killed
		}
		return nil
	}
	if err := Run(ctx, d, &m); !errors.Is(err, killed) {
		t.Fatalf("%v", err)
	}
	if pl.count("") != 4 {
		t.Fatalf("puts before the kill: %d", pl.count(""))
	}
	d.Hook = nil
	if err := Run(ctx, d, &m); err != nil {
		t.Fatal(err)
	}
	// 10 objects once each, plus the marker; nothing verified was written again
	if n := pl.count(""); n != 11 {
		t.Fatalf("puts in total: %d", n)
	}
}

func TestLocalStore_aFileChangedWhileCopyingIsCarriedOverByReconcile(t *testing.T) {
	s, _ := seedLocal(t)
	d := localDeps(t, s)
	ctx := context.Background()
	plan, _ := BuildPlan(ctx, d, srcID)
	m, _ := Start(d, testLoc, srcID, dstID, plan)
	changed := filepath.Join(s.Books[0].Vault, "a.md")
	d.Hook = func(n int64) error {
		if n == 1 {
			write(t, changed, "# a changed after it was copied")
			write(t, filepath.Join(s.Books[0].Vault, "late.md"), "# late")
		}
		return nil
	}
	if err := Run(ctx, d, &m); err != nil {
		t.Fatal(err)
	}
	if got, _ := get(t, d.Dst, dstID+"/work/vault/a.md"); got != "# a changed after it was copied" {
		t.Fatalf("%q", got)
	}
	if got, _ := get(t, d.Dst, dstID+"/work/vault/late.md"); got != "# late" {
		t.Fatalf("%q", got)
	}
}

func TestLocalStore_theSourceFilesAreNeverTouched(t *testing.T) {
	s, _ := seedLocal(t)
	before := tree(t, s)
	d := localDeps(t, s)
	plan, _ := BuildPlan(context.Background(), d, srcID)
	m, _ := Start(d, testLoc, srcID, dstID, plan)
	if err := Run(context.Background(), d, &m); err != nil {
		t.Fatal(err)
	}
	if after := tree(t, s); after != before {
		t.Fatalf("source changed:\n%s\nvs\n%s", before, after)
	}
}

func tree(t *testing.T, s *LocalStore) string {
	t.Helper()
	var out []string
	for _, b := range s.Books {
		for _, root := range []string{b.Vault, b.Trash, b.Resources} {
			_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					fi, _ := d.Info()
					out = append(out, fmt.Sprintf("%s %d %d", p, fi.Size(), fi.ModTime().UnixNano()))
				}
				return nil
			})
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// cancelAfter reports a cancelled context after n calls of Err.
type cancelAfter struct {
	context.Context
	n int
}

func (c *cancelAfter) Err() error {
	if c.n--; c.n < 0 {
		return context.Canceled
	}
	return nil
}

func TestLocalStore_aListingCancelledWhileWalkingStops(t *testing.T) {
	s, _ := seedLocal(t)
	stopped := 0
	for n := 1; n < 40; n++ {
		_, err := s.List(&cancelAfter{Context: context.Background(), n: n}, "", "", 10)
		switch {
		case err == nil:
		case errors.Is(err, context.Canceled):
			stopped++
		default:
			t.Fatalf("n=%d: %v", n, err)
		}
	}
	if stopped < 10 {
		t.Fatalf("only %d of the walks noticed the cancellation", stopped)
	}
}

func TestLocalStore_namesNoBackendCouldHoldAreSkipped(t *testing.T) {
	b := book(t, "work")
	write(t, filepath.Join(b.Vault, "back\\slash.md"), "x")
	write(t, filepath.Join(b.Vault, "new\nline.md"), "x")
	write(t, filepath.Join(b.Vault, "ok.md"), "x")
	write(t, filepath.Join(b.Trash, "back\\slash.md"), "x")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	eq(t, listKeys(t, s, "", 10), []string{srcID + "/work/vault/ok.md"})
}

func TestLocalStore_emptyAndLoopingDirectoriesAreHandled(t *testing.T) {
	dir := t.TempDir()
	loop := filepath.Join(dir, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	s := &LocalStore{ID: srcID, Books: []LocalBook{{Slug: "none"}}}
	if got := listKeys(t, s, "", 10); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	s = &LocalStore{ID: srcID, Books: []LocalBook{{Slug: "loop", Vault: loop}}}
	if _, err := s.List(context.Background(), "", "", 10); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

func TestLocalStore_unreadableTrashAndAttachmentDirectoriesFailTheListing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	for name, lock := range map[string]func(LocalBook) string{
		"trash":     func(b LocalBook) string { return b.Trash },
		"resources": func(b LocalBook) string { return b.Resources },
		"fan-out": func(b LocalBook) string {
			write(t, blobPath(b, shaOf("x")), "x")
			return filepath.Join(b.Resources, shaOf("x")[:2])
		},
	} {
		b := book(t, "work")
		dir := lock(b)
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
		if _, err := s.List(context.Background(), "", "", 10); !errors.Is(err, objstore.ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
		_ = os.Chmod(dir, 0o755)
	}
}

func TestLocalStore_aFileThatCannotBeOpenedIsAccessDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	b := book(t, "work")
	path := filepath.Join(b.Vault, "a.md")
	write(t, path, "a")
	s := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background(), srcID+"/work/vault/a.md"); !errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("%v", err)
	}
}

func TestLocalStore_anInvalidStoreIdRefusesEverything(t *testing.T) {
	s := &LocalStore{ID: "x"}
	ctx := context.Background()
	if _, err := s.Head(ctx, objstore.MarkerKey); err == nil {
		t.Fatal("head")
	}
	if _, err := s.Get(ctx, objstore.MarkerKey); err == nil {
		t.Fatal("get")
	}
	if _, err := objstore.ReadMarker(ctx, s); err == nil {
		t.Fatal("marker")
	}
}

func TestStartKind_recordsTheDirectionAndFinalizeQueuesTheNotesMode(t *testing.T) {
	s, _ := seedLocal(t)
	d := localDeps(t, s)
	ctx := context.Background()
	plan, _ := BuildPlan(ctx, d, srcID)
	m, err := StartKind(d, storecfg.KindToExternal, nil, testLoc, srcID, dstID, plan)
	if err != nil {
		t.Fatal(err)
	}
	rec, ok, err := storecfg.ReadMigration(d.Dir)
	if err != nil || !ok || rec.Kind != storecfg.KindToExternal || len(rec.Books) != 0 {
		t.Fatalf("record %+v %v %v", rec, ok, err)
	}
	if err := Run(ctx, d, &m); err != nil {
		t.Fatal(err)
	}
	p, ok, err := storecfg.ReadPending(d.Dir)
	if err != nil || !ok || p.Choice != storecfg.ChoiceMigrate || p.Notes != storecfg.ModeExternal || p.StoreID != dstID {
		t.Fatalf("pending %+v %v %v", p, ok, err)
	}
}

func TestStart_theOriginalMoveQueuesNoNotesMode(t *testing.T) {
	s, _ := seedLocal(t)
	d := localDeps(t, s)
	ctx := context.Background()
	plan, _ := BuildPlan(ctx, d, srcID)
	m, err := Start(d, testLoc, srcID, dstID, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, d, &m); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := storecfg.ReadPending(d.Dir); p.Notes != "" || m.Kind != "" {
		t.Fatalf("%+v kind %q", p, m.Kind)
	}
}

func TestLocalStore_blobConflictsNamesTheNotebooksHoldingOneShaInTwoSizes(t *testing.T) {
	a, b, c := book(t, "a"), book(t, "b"), book(t, "c")
	sha := shaOf("same-name")
	write(t, blobPath(a, sha), "12345")
	write(t, blobPath(b, sha), "123") // another size
	write(t, blobPath(c, sha), "12345")
	write(t, blobPath(c, shaOf("alone")), "x")
	s := &LocalStore{ID: srcID, Books: []LocalBook{a, b, c}}
	got, err := s.BlobConflicts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	eq(t, got, []string{"a", "b"})
	s.Books = []LocalBook{a, c}
	if got, err := s.BlobConflicts(context.Background()); err != nil || len(got) != 0 {
		t.Fatalf("equal sizes are not a conflict: %v %v", got, err)
	}
}

func TestLocalStore_blobConflictsFailsOnAnUnreadableDirectoryAndAnInvalidId(t *testing.T) {
	a := book(t, "a")
	write(t, blobPath(a, shaOf("x")), "x")
	if err := os.Chmod(filepath.Join(a.Resources, shaOf("x")[:2]), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(a.Resources, shaOf("x")[:2]), 0o755) })
	if os.Geteuid() != 0 {
		s := &LocalStore{ID: srcID, Books: []LocalBook{a}}
		if _, err := s.BlobConflicts(context.Background()); !errors.Is(err, objstore.ErrUnavailable) {
			t.Fatalf("%v", err)
		}
	}
	if _, err := (&LocalStore{ID: "x", Books: []LocalBook{a}}).BlobConflicts(context.Background()); err == nil {
		t.Fatal("an invalid id must be refused")
	}
}

func TestFinalize_aRunForSomeNotebooksQueuesTheirIdsAndNoGlobalMode(t *testing.T) {
	for _, kind := range []string{storecfg.KindToExternal} {
		s, _ := seedLocal(t)
		d := localDeps(t, s)
		d.BookIDs = func(slugs []string) (map[string]string, error) {
			out := map[string]string{}
			for _, sl := range slugs {
				out[sl] = "000000000000000000000000WXYZ" // a real id format; only "work" is asked
			}
			return out, nil
		}
		ctx := context.Background()
		plan, _ := BuildPlan(ctx, d, srcID)
		m, err := StartKind(d, kind, []string{"work"}, testLoc, srcID, dstID, plan)
		if err != nil {
			t.Fatal(err)
		}
		if err := Run(ctx, d, &m); err != nil {
			t.Fatal(err)
		}
		p, ok, err := storecfg.ReadPending(d.Dir)
		if err != nil || !ok || p.Notes != "" || len(p.Books) != 1 || p.Books["000000000000000000000000WXYZ"] != storecfg.ModeExternal {
			t.Fatalf("pending %+v %v %v", p, ok, err)
		}
	}
}

func TestFinalize_aRunForSomeNotebooksFailsWithoutTheirIds(t *testing.T) {
	for name, ids := range map[string]func([]string) (map[string]string, error){
		"none":    nil,
		"error":   func([]string) (map[string]string, error) { return nil, errors.New("x") },
		"missing": func([]string) (map[string]string, error) { return map[string]string{}, nil },
	} {
		s, _ := seedLocal(t)
		d := localDeps(t, s)
		d.BookIDs = ids
		ctx := context.Background()
		plan, _ := BuildPlan(ctx, d, srcID)
		m, _ := StartKind(d, storecfg.KindToExternal, []string{"work"}, testLoc, srcID, dstID, plan)
		if err := Run(ctx, d, &m); err == nil || m.State != storecfg.MigrationFailed {
			t.Errorf("%s: err=%v state=%s", name, err, m.State)
		}
		if _, ok, _ := storecfg.ReadPending(d.Dir); ok {
			t.Errorf("%s: a pending change was queued", name)
		}
	}
}
