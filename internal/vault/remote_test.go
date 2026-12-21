package vault

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
	"noteroot/internal/objstore/s3"
	"noteroot/internal/resources"
)

// spyStore wraps a Store and lets a test fail, observe or block Put.
type spyStore struct {
	objstore.Store
	err      error
	block    bool
	onPut    func(key string)
	afterPut func(key string)
	puts     []string
	dels     []string
}

func (s *spyStore) Put(ctx context.Context, key string, r io.Reader, n int64) error {
	s.puts = append(s.puts, key)
	if s.onPut != nil {
		s.onPut(key)
	}
	if s.block {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.err != nil {
		return s.err
	}
	if err := s.Store.Put(ctx, key, r, n); err != nil {
		return err
	}
	if s.afterPut != nil {
		s.afterPut(key)
	}
	return nil
}

func (s *spyStore) Delete(ctx context.Context, key string) error {
	s.dels = append(s.dels, key)
	return s.Store.Delete(ctx, key)
}

// captureLogLevel is captureLog with DEBUG records included.
func captureLogLevel(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { SetLogger(nil) })
	return &buf
}

func testKeys(t *testing.T) objstore.Keyspace {
	t.Helper()
	ks, err := objstore.NewKeyspace("s", "nb")
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

func withSpy(t *testing.T, v *Vault) (*Vault, *spyStore, objstore.Keyspace) {
	t.Helper()
	ks := testKeys(t)
	spy := &spyStore{Store: objstore.NewMem()}
	return v.WithRemote(context.Background(), &Remote{Store: spy, Keys: ks}), spy, ks
}

func remoteBytes(t *testing.T, st objstore.Store, key string) []byte {
	t.Helper()
	rc, err := st.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer func() { _ = rc.Close() }()
	b, _ := io.ReadAll(rc)
	return b
}

func remoteKeys(t *testing.T, st objstore.Store, ks objstore.Keyspace) []string {
	t.Helper()
	var out []string
	tok := ""
	for {
		pg, err := st.List(context.Background(), ks.VaultPrefix(), tok, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range pg.Items {
			out = append(out, it.Key)
		}
		if pg.Next == "" {
			return out
		}
		tok = pg.Next
	}
}

func TestRemote_plainWriteIsInS3BeforeItReturns(t *testing.T) {
	root := t.TempDir()
	v, spy, ks := withSpy(t, Open(root))
	if _, err := v.Write("My Notes/a b.md", []byte("hello"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	key, _ := ks.VaultPath("My Notes/a b.md")
	if key != "s/nb/vault/My%20Notes/a%20b.md" {
		t.Fatalf("key = %s", key)
	}
	if got := remoteBytes(t, spy.Store, key); string(got) != "hello" {
		t.Fatalf("S3 holds %q", got)
	}
	if got, err := os.ReadFile(filepath.Join(root, "My Notes", "a b.md")); err != nil || string(got) != "hello" {
		t.Fatalf("local copy: %q %v", got, err)
	}
}

func TestRemote_opaqueWriteUploadsTheSealedFileUnchanged(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	const name = "clients/acme/q4-layoffs.md"
	if _, err := v.Write(name, []byte("TOP-SECRET-PLAN"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	idx, _ := v.index()
	id, ok := idx.Lookup(name)
	if !ok {
		t.Fatal("note not indexed")
	}
	keys := remoteKeys(t, spy.Store, ks)
	if len(keys) != 1 || !regexp.MustCompile(`^s/nb/vault/[0-9a-f]{2}/[0-9a-f]{32}$`).MatchString(keys[0]) {
		t.Fatalf("keys = %v", keys)
	}
	if keys[0] != ks.Vault(id[:2], id) {
		t.Fatalf("key %s is not the note's id key", keys[0])
	}
	if strings.Contains(keys[0], "clients") || strings.Contains(keys[0], "q4") {
		t.Fatalf("key reveals the name: %s", keys[0])
	}
	local, err := os.ReadFile(filepath.Join(root, id[:2], id))
	if err != nil {
		t.Fatal(err)
	}
	up := remoteBytes(t, spy.Store, keys[0])
	if !bytes.Equal(up, local) {
		t.Fatal("uploaded object differs from the sealed local file")
	}
	if bytes.Contains(up, []byte("TOP-SECRET")) || bytes.Contains(up, []byte("acme")) {
		t.Fatal("object carries plaintext")
	}
}

func TestRemote_contentIsStoredBeforeLocalFileAndManifest(t *testing.T) {
	v0, root, _ := opaqueVault(t)
	v, spy, _ := withSpy(t, v0)
	manifest := filepath.Join(root, ManifestFile)
	before, _ := os.ReadFile(manifest)
	spy.onPut = func(key string) {
		id := key[strings.LastIndex(key, "/")+1:]
		if _, err := os.Stat(filepath.Join(root, id[:2], id)); err == nil {
			t.Error("local file exists before S3 accepted the object")
		}
		if now, _ := os.ReadFile(manifest); !bytes.Equal(now, before) {
			t.Error("manifest saved before S3 accepted the object")
		}
	}
	if _, err := v.Write("a.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(spy.puts) != 1 {
		t.Fatalf("puts = %v", spy.puts)
	}
	if now, _ := os.ReadFile(manifest); bytes.Equal(now, before) {
		t.Fatal("manifest was not saved after the new note")
	}
}

func TestRemote_failedPutLeavesNothingAndKeepsTheOldVersion(t *testing.T) {
	for _, cause := range []error{objstore.ErrUnavailable, objstore.ErrTimeout, objstore.ErrAccessDenied} {
		t.Run(cause.Error(), func(t *testing.T) {
			// plain
			root := t.TempDir()
			v, spy, _ := withSpy(t, Open(root))
			if _, err := v.Write("a.md", []byte("old"), WriteOpts{}); err != nil {
				t.Fatal(err)
			}
			spy.err = cause
			if _, err := v.Write("a.md", []byte("new"), WriteOpts{}); !errors.Is(err, cause) {
				t.Fatalf("plain overwrite: %v", err)
			}
			if got, err := v.Read("a.md"); err != nil || string(got) != "old" {
				t.Fatalf("old version lost: %q %v", got, err)
			}
			if _, err := v.Write("b.md", []byte("new"), WriteOpts{}); !errors.Is(err, cause) {
				t.Fatalf("plain create: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "b.md")); !os.IsNotExist(err) {
				t.Fatalf("local file for a note S3 never accepted: %v", err)
			}

			// opaque
			ov0, oroot, _ := opaqueVault(t)
			ov, ospy, _ := withSpy(t, ov0)
			if _, err := ov.Write("keep.md", []byte("old"), WriteOpts{}); err != nil {
				t.Fatal(err)
			}
			manifest, _ := os.ReadFile(filepath.Join(oroot, ManifestFile))
			names := diskNames(t, oroot)
			ospy.err = cause
			if _, err := ov.Write("keep.md", []byte("new"), WriteOpts{}); !errors.Is(err, cause) {
				t.Fatalf("opaque overwrite: %v", err)
			}
			if got, err := ov.Read("keep.md"); err != nil || string(got) != "old" {
				t.Fatalf("old version lost: %q %v", got, err)
			}
			if _, err := ov.Write("fresh.md", []byte("n"), WriteOpts{}); !errors.Is(err, cause) {
				t.Fatalf("opaque create: %v", err)
			}
			idx, _ := ov.index()
			if _, ok := idx.Lookup("fresh.md"); ok {
				t.Fatal("manifest entry for a note S3 never accepted")
			}
			if now, _ := os.ReadFile(filepath.Join(oroot, ManifestFile)); !bytes.Equal(now, manifest) {
				t.Fatal("manifest changed by a failed save")
			}
			if got := diskNames(t, oroot); strings.Join(got, ",") != strings.Join(names, ",") {
				t.Fatalf("files left behind: %v vs %v", got, names)
			}
		})
	}
}

func TestRemote_localFailureAfterS3AcceptedIsReportedAndRetrySucceeds(t *testing.T) {
	t.Run("opaque new note leaves no orphan object", func(t *testing.T) {
		v0, root, _ := opaqueVault(t)
		v, spy, ks := withSpy(t, v0)
		var blocked string
		spy.afterPut = func(key string) {
			id := key[strings.LastIndex(key, "/")+1:]
			blocked = filepath.Join(root, id[:2], id)
			if err := os.MkdirAll(blocked, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := v.Write("n.md", []byte("x"), WriteOpts{}); err == nil {
			t.Fatal("local failure not reported")
		}
		if keys := remoteKeys(t, spy.Store, ks); len(keys) != 0 {
			t.Fatalf("orphan object after a failed save: %v", keys)
		}
		spy.afterPut = nil
		_ = os.RemoveAll(blocked)
		if _, err := v.Write("n.md", []byte("x"), WriteOpts{}); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if keys := remoteKeys(t, spy.Store, ks); len(keys) != 1 {
			t.Fatalf("retry duplicated objects: %v", keys)
		}
	})
	t.Run("plain note retry reuses the key", func(t *testing.T) {
		root := t.TempDir()
		v, spy, ks := withSpy(t, Open(root))
		spy.afterPut = func(string) { _ = os.MkdirAll(filepath.Join(root, "n.md"), 0o755) }
		if _, err := v.Write("n.md", []byte("x"), WriteOpts{}); err == nil {
			t.Fatal("local failure not reported")
		}
		spy.afterPut = nil
		_ = os.RemoveAll(filepath.Join(root, "n.md"))
		if _, err := v.Write("n.md", []byte("x"), WriteOpts{}); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if keys := remoteKeys(t, spy.Store, ks); len(keys) != 1 {
			t.Fatalf("retry duplicated objects: %v", keys)
		}
	})
}

func TestRemote_manifestRebuiltFromS3MatchesTheLocalOne(t *testing.T) {
	v0, _, k := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	for _, p := range []string{"a.md", "work/b.md", "work/deep/c.md", "ünï/d e.md"} {
		if _, err := v.Write(p, []byte("body of "+p), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	idx, _ := v.index()
	want := map[string]string{}
	for _, e := range idx.List() {
		want[e.ID] = e.Path
	}

	fresh := t.TempDir()
	for _, key := range remoteKeys(t, spy.Store, ks) {
		rel := strings.TrimPrefix(key, ks.VaultPrefix())
		dst := filepath.Join(fresh, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, remoteBytes(t, spy.Store, key), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rebuilt, err := OpenNames(fresh, k)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range rebuilt.List() {
		got[e.ID] = e.Path
	}
	if len(got) != len(want) {
		t.Fatalf("rebuilt %v, local %v", got, want)
	}
	for id, p := range want {
		if got[id] != p {
			t.Errorf("id %s: rebuilt %q, local %q", id, got[id], p)
		}
	}
}

func TestRemote_unsetLeavesTheVaultAlone(t *testing.T) {
	root := t.TempDir()
	v := Open(root)
	if v.WithRemote(context.Background(), nil) != v {
		t.Fatal("a nil remote must return the same vault")
	}
	if _, err := v.WithRemote(context.Background(), nil).Write("a.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
}

func TestRemote_deadlineBecomesTimeout(t *testing.T) {
	root := t.TempDir()
	ks := testKeys(t)
	spy := &spyStore{Store: objstore.NewMem(), block: true}
	v := Open(root).WithRemote(context.Background(), &Remote{Store: spy, Keys: ks, Timeout: 20 * time.Millisecond})
	start := time.Now()
	_, err := v.Write("a.md", []byte("x"), WriteOpts{})
	if !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("did not fail fast")
	}
	if _, err := os.Stat(filepath.Join(root, "a.md")); !os.IsNotExist(err) {
		t.Fatalf("local file after a timed out put: %v", err)
	}
}

func TestRemote_callerCancelIsNotRewritten(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	spy := &spyStore{Store: objstore.NewMem(), block: true}
	v := Open(t.TempDir()).WithRemote(ctx, &Remote{Store: spy, Keys: testKeys(t)})
	if _, err := v.Write("a.md", []byte("x"), WriteOpts{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestRemote_failureIsReportedWithoutNamesOrRemoteText(t *testing.T) {
	buf := captureLog(t)
	v, spy, _ := withSpy(t, Open(t.TempDir()))
	spy.err = errors.New("PUT https://h/b/s/nb/vault/private/plan.md?X-Amz-Signature=SIGSECRET: EOF")
	_, err := v.Write("private/plan.md", []byte("x"), WriteOpts{})
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	wantLog(t, buf, `"level":"WARN"`, "vault: durable put failed", `"reason":"unavailable"`)
	for _, s := range []string{"SIGSECRET", "X-Amz", "private", "plan.md"} {
		if strings.Contains(buf.String(), s) || strings.Contains(err.Error(), s) {
			t.Errorf("%q leaked: log %s err %v", s, buf, err)
		}
	}
}

func TestRemote_successIsLoggedAtDebugWithoutNames(t *testing.T) {
	buf := captureLogLevel(t)
	v, _, _ := withSpy(t, Open(t.TempDir()))
	if _, err := v.Write("private/plan.md", []byte("x"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	wantLog(t, buf, `"level":"DEBUG"`, "vault: durable put", `"bytes":1`)
	if strings.Contains(buf.String(), "plan.md") {
		t.Errorf("name leaked: %s", buf)
	}
}

func newFakeS3Store(t *testing.T, f *objstoretest.FakeS3) objstore.Store {
	t.Helper()
	st, err := resources.NewS3Store(resources.S3Config{
		Endpoint: f.URL, Bucket: f.Bucket, Region: "us-east-1",
		AccessKey: "AKIDEXAMPLE", SecretKey: "secret-do-not-leak", PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s3.New(st)
}

func TestRemote_againstFakeS3WithInjectedFailures(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	t.Cleanup(f.Close)
	st := newFakeS3Store(t, f)
	root := t.TempDir()
	v := Open(root).WithRemote(context.Background(), &Remote{Store: st, Keys: testKeys(t)})

	if _, err := v.Write("a.md", []byte("one"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	for status, want := range map[int]error{
		http.StatusServiceUnavailable: objstore.ErrUnavailable,
		http.StatusForbidden:          objstore.ErrAccessDenied,
	} {
		code := status
		f.Inject = func(r *http.Request) int {
			if r.Method == http.MethodPut {
				return code
			}
			return 0
		}
		if _, err := v.Write("a.md", []byte("two"), WriteOpts{}); !errors.Is(err, want) {
			t.Fatalf("status %d: got %v", status, err)
		}
		if strings.Contains(err2s(v.Read("a.md")), "two") {
			t.Fatal("local copy is ahead of S3")
		}
	}
	f.Inject = nil
	if _, err := v.Write("a.md", []byte("two"), WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	if got := remoteBytes(t, st, "s/nb/vault/a.md"); string(got) != "two" {
		t.Fatalf("S3 holds %q", got)
	}
}

func err2s(b []byte, err error) string {
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// #370: a note path with spaces, unicode, "%" and reserved characters is
// stored by the S3 server under exactly its vault-path key and reads back
// from a fresh local copy.
func TestRemote_againstFakeS3NotesWithSpacesAndUnicodeKeepTheirExactKey(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	t.Cleanup(f.Close)
	st := newFakeS3Store(t, f)
	ks := testKeys(t)
	v := Open(t.TempDir()).WithRemote(context.Background(), &Remote{Store: st, Keys: ks})
	for _, rel := range []string{"sub dir/my note.md", "ünï/é 100%.md", "x#y?z+w.md", "a%20b.md"} {
		if _, err := v.Write(rel, []byte("body "+rel), WriteOpts{}); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		key, _ := ks.VaultPath(rel)
		if got, ok := f.Object(key); !ok || string(got) != "body "+rel {
			t.Errorf("%s not stored as %s: %q", rel, key, f.Keys())
		}
		if got := remoteBytes(t, st, key); string(got) != "body "+rel {
			t.Errorf("%s reads %q", rel, got)
		}
	}
	if got := len(remoteKeys(t, st, ks)); got != 4 {
		t.Errorf("listing has %d keys, want 4: %q", got, f.Keys())
	}
}
