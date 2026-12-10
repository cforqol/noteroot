package collections

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/crypt"
)

func plainPath(t *testing.T) string { return filepath.Join(t.TempDir(), "collections.json") }

func TestListMissingFileIsEmpty(t *testing.T) {
	got, err := List(plainPath(t), "")
	if err != nil || len(got) != 0 {
		t.Fatalf("List = %v %v", got, err)
	}
}

func TestCreateTrimsStoresAndListsInOrder(t *testing.T) {
	p := plainPath(t)
	a, err := Create(p, "", "  Reading  ", "  tag:read  ")
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "Reading" || a.Query != "tag:read" || len(a.ID) != 16 {
		t.Fatalf("created %+v", a)
	}
	b, err := Create(p, "", "Work", "project")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID {
		t.Fatal("ids collide")
	}
	got, err := List(p, "")
	if err != nil || len(got) != 2 || got[0].ID != a.ID || got[1].ID != b.ID {
		t.Fatalf("List = %+v %v", got, err)
	}
	raw, _ := os.ReadFile(p)
	if !strings.Contains(string(raw), `"version":1`) {
		t.Fatalf("file is not versioned: %s", raw)
	}
}

func TestCreateValidates(t *testing.T) {
	p := plainPath(t)
	long := strings.Repeat("x", MaxNameRunes+1)
	longQ := strings.Repeat("q", MaxQueryRunes+1)
	cases := []struct{ name, query string }{
		{"", "q"}, {"   ", "q"}, {long, "q"}, {"ok", ""}, {"ok", "  "}, {"ok", longQ},
		{"bad\nname", "q"}, {"ok", "bad\x00query"},
	}
	for _, c := range cases {
		if _, err := Create(p, "", c.name, c.query); !errors.Is(err, ErrInvalid) {
			t.Errorf("Create(%q,%q) = %v, want ErrInvalid", c.name, c.query, err)
		}
	}
}

func TestNamesAreUniquePerNotebookIgnoringCase(t *testing.T) {
	p := plainPath(t)
	a, _ := Create(p, "", "Reading", "x")
	if _, err := Create(p, "", " reading ", "y"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate create: %v", err)
	}
	b, _ := Create(p, "", "Other", "y")
	n := "READING"
	if _, err := Update(p, "", b.ID, &n, nil); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("rename onto another: %v", err)
	}
	// Renaming a collection to its own name (case change) is allowed.
	n = "READING"
	if _, err := Update(p, "", a.ID, &n, nil); err != nil {
		t.Fatalf("self rename: %v", err)
	}
}

func TestUpdateRenamesAndEditsQuery(t *testing.T) {
	p := plainPath(t)
	a, _ := Create(p, "", "Reading", "x")
	n, q := " Books ", " tag:book "
	got, err := Update(p, "", a.ID, &n, &q)
	if err != nil || got.Name != "Books" || got.Query != "tag:book" || got.ID != a.ID {
		t.Fatalf("Update = %+v %v", got, err)
	}
	only := "y"
	got, err = Update(p, "", a.ID, nil, &only)
	if err != nil || got.Name != "Books" || got.Query != "y" {
		t.Fatalf("query only = %+v %v", got, err)
	}
	empty := " "
	if _, err := Update(p, "", a.ID, &empty, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty name: %v", err)
	}
	if _, err := Update(p, "", "nope", &n, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := Update(p, "", a.ID, nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nothing to change: %v", err)
	}
}

func TestDeleteAndGet(t *testing.T) {
	p := plainPath(t)
	a, _ := Create(p, "", "A", "x")
	b, _ := Create(p, "", "B", "y")
	if got, err := Get(p, "", b.ID); err != nil || got.Name != "B" {
		t.Fatalf("Get = %+v %v", got, err)
	}
	if err := Delete(p, "", a.ID); err != nil {
		t.Fatal(err)
	}
	if err := Delete(p, "", a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := Get(p, "", a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get deleted: %v", err)
	}
	if got, _ := List(p, ""); len(got) != 1 || got[0].ID != b.ID {
		t.Fatalf("List = %+v", got)
	}
}

func TestLimitOnCollectionCount(t *testing.T) {
	p := plainPath(t)
	for i := 0; i < MaxCollections; i++ {
		if _, err := Create(p, "", strings.Repeat("n", 1)+string(rune('a'+i%26))+strings.Repeat("z", i/26), "q"); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}
	if _, err := Create(p, "", "one too many", "q"); !errors.Is(err, ErrTooMany) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestCorruptFileIsAnErrorNotEmpty(t *testing.T) {
	p := plainPath(t)
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := List(p, ""); err == nil {
		t.Fatal("a corrupt file must not read as empty: the next save would drop it")
	}
	if _, err := Create(p, "", "A", "q"); err == nil {
		t.Fatal("create over a corrupt file must fail")
	}
	if raw, _ := os.ReadFile(p); string(raw) != "{not json" {
		t.Fatalf("corrupt file was overwritten: %s", raw)
	}
}

func TestNewerVersionIsRefused(t *testing.T) {
	p := plainPath(t)
	if err := os.WriteFile(p, []byte(`{"version":99,"collections":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(p, "", "A", "q"); !errors.Is(err, ErrVersion) {
		t.Fatalf("newer file version: %v", err)
	}
}

func TestConcurrentCreatesKeepEveryCollection(t *testing.T) {
	p := plainPath(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := Create(p, "", "c"+strings.Repeat("x", i), "q"); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if got, _ := List(p, ""); len(got) != 20 {
		t.Fatalf("kept %d of 20", len(got))
	}
}

func TestSaveFailureSurfaces(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "collections.json")
	if err := os.WriteFile(filepath.Join(dir, "sub"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(p, "", "A", "q"); err == nil {
		t.Fatal("expected a write error")
	}
}

func sealedRoot(t *testing.T) (string, crypt.Key) {
	t.Helper()
	root := t.TempDir()
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{5}, 32))
	crypt.Keys.Unlock(root, k)
	t.Cleanup(func() { crypt.Keys.Disable(root) })
	return root, k
}

// An encrypted notebook's collections name and query its content: sealed.
func TestSealedFileHidesNamesAndQueries(t *testing.T) {
	root, _ := sealedRoot(t)
	p := plainPath(t)
	c, err := Create(p, root, "zebra-name", "zebra-query")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("zebra")) {
		t.Fatal("the collections file is readable")
	}
	got, err := List(p, root)
	if err != nil || len(got) != 1 || got[0].Query != "zebra-query" {
		t.Fatalf("List = %+v %v", got, err)
	}
	n := "zebra-two"
	if _, err := Update(p, root, c.ID, &n, nil); err != nil {
		t.Fatal(err)
	}
	if err := Delete(p, root, c.ID); err != nil {
		t.Fatal(err)
	}
}

func TestLockedNotebookNeverReadsTheSealedFileAsEmpty(t *testing.T) {
	root, _ := sealedRoot(t)
	p := plainPath(t)
	if _, err := Create(p, root, "keep", "q"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(p)
	crypt.Keys.Lock(root)
	if _, err := List(p, root); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("List while locked: %v", err)
	}
	if _, err := Create(p, root, "new", "q"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("Create while locked: %v", err)
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(before, after) {
		t.Fatal("a locked write changed the file")
	}
}

func TestUnreadablePathIsAnError(t *testing.T) {
	p := t.TempDir() // a directory where the file should be
	if _, err := List(p, ""); err == nil {
		t.Fatal("List over a directory must fail")
	}
	if _, err := Get(p, "", "x"); err == nil {
		t.Fatal("Get over a directory must fail")
	}
	n := "n"
	if _, err := Update(p, "", "x", &n, nil); err == nil {
		t.Fatal("Update over a directory must fail")
	}
	if err := Delete(p, "", "x"); err == nil {
		t.Fatal("Delete over a directory must fail")
	}
}

func TestTamperedSealedFileIsAnError(t *testing.T) {
	root, _ := sealedRoot(t)
	p := plainPath(t)
	if _, err := Create(p, root, "a", "q"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := List(p, root); err == nil {
		t.Fatal("a tampered sealed file must not open")
	}
}

func TestUpdateRejectsABadQueryAndUnknownIDKeepsFile(t *testing.T) {
	p := plainPath(t)
	a, _ := Create(p, "", "A", "q")
	bad := "bad\x00"
	if _, err := Update(p, "", a.ID, nil, &bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad query: %v", err)
	}
	q := "ok"
	if _, err := Update(p, "", "missing", nil, &q); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if got, _ := Get(p, "", a.ID); got.Query != "q" {
		t.Fatalf("query changed to %q", got.Query)
	}
}

func TestInvalidUTF8IsRejected(t *testing.T) {
	if _, err := Create(plainPath(t), "", "bad\xff", "q"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid utf-8: %v", err)
	}
}

func TestSaveFailsWhenTheDirectoryIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if f, err := os.CreateTemp(dir, "probe"); err == nil {
		_ = f.Close()
		t.Skip("directory permissions are not enforced here")
	}
	if _, err := Create(filepath.Join(dir, "collections.json"), "", "A", "q"); err == nil {
		t.Fatal("expected a write error")
	}
}

func TestFirstSaveWhileLockedIsRefused(t *testing.T) {
	root, _ := sealedRoot(t)
	crypt.Keys.Lock(root)
	p := plainPath(t)
	if _, err := Create(p, root, "A", "q"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("Create on a locked notebook: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("a plain file was written for an encrypted notebook")
	}
}
