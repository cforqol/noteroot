package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/objstore"
)

func TestRemote_failedCreateTakesBackTheFoldersItMade(t *testing.T) {
	root := t.TempDir()
	v, spy, _ := withSpy(t, Open(root))
	spy.err = objstore.ErrUnavailable
	if _, err := v.Write("new/deep/folder/a.md", []byte("x"), WriteOpts{}); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if names := diskNames(t, root); len(names) != 0 {
		t.Fatalf("folders left behind: %v", names)
	}

	// A folder that already held something stays.
	write(t, root, "keep/old.md", "old")
	if _, err := v.Write("keep/sub/b.md", []byte("x"), WriteOpts{}); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "keep", "old.md")); err != nil {
		t.Fatalf("existing note touched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "keep", "sub")); !os.IsNotExist(err) {
		t.Fatalf("new subfolder left behind: %v", err)
	}
}

func TestRemote_keyThatCannotBeBuiltFailsBeforeAnyLocalChange(t *testing.T) {
	root := t.TempDir()
	v, spy, _ := withSpy(t, Open(root))
	seg := strings.Repeat("é", 60)
	rel := strings.Join([]string{seg, seg, seg, seg, "a.md"}, "/")
	if _, err := v.Write(rel, []byte("x"), WriteOpts{}); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("got %v", err)
	}
	if len(spy.puts) != 0 || len(diskNames(t, root)) != 0 {
		t.Fatalf("puts %v, disk %v", spy.puts, diskNames(t, root))
	}
}

type delFailStore struct{ spyStore }

func (d *delFailStore) Delete(context.Context, string) error {
	return errors.New("boom https://h?sig=SECRET")
}

func TestRemote_failedCleanupIsReportedNotReturned(t *testing.T) {
	buf := captureLog(t)
	v0, root, _ := opaqueVault(t)
	st := &delFailStore{spyStore{Store: objstore.NewMem()}}
	st.afterPut = func(key string) {
		id := key[strings.LastIndex(key, "/")+1:]
		_ = os.MkdirAll(filepath.Join(root, id[:2], id), 0o755)
	}
	v := v0.WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})
	_, err := v.Write("n.md", []byte("x"), WriteOpts{})
	if err == nil || errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("want the local failure, got %v", err)
	}
	wantLog(t, buf, `"level":"WARN"`, "vault: durable cleanup failed", `"reason":"unavailable"`)
	if strings.Contains(buf.String(), "SECRET") {
		t.Fatalf("remote text leaked: %s", buf)
	}
}

func TestRemote_baseShaConflictNeverReachesS3(t *testing.T) {
	root := t.TempDir()
	v, spy, _ := withSpy(t, Open(root))
	if _, err := v.Write("a.md", []byte("one"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	n := len(spy.puts)
	if _, err := v.Write("a.md", []byte("two"), WriteOpts{BaseSha: shaHex([]byte("stale"))}); !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v", err)
	}
	if len(spy.puts) != n {
		t.Fatal("a conflicting write reached S3")
	}
	if _, err := v.Write("a.md", []byte("two"), WriteOpts{BaseSha: shaHex([]byte("one"))}); err != nil {
		t.Fatal(err)
	}
	key, _ := testKeys(t).VaultPath("a.md")
	if got := remoteBytes(t, spy.Store, key); string(got) != "two" {
		t.Fatalf("S3 holds %q", got)
	}
}
