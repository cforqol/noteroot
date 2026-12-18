package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/resources"
)

func testCryptKey(b byte) crypt.Key {
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{b}, 32))
	return k
}

func TestCachedTransformKeyedEncryptsEntries(t *testing.T) {
	dir := t.TempDir()
	k := testCryptKey(1)
	calls := 0
	gen := func() ([]byte, error) { calls++; return []byte("JPEG-PIXELS-TOP-SECRET"), nil }

	out, hit, err := cachedTransformKeyed(context.Background(), dir, "k.jpg", &k, gen)
	if err != nil || hit || string(out) != "JPEG-PIXELS-TOP-SECRET" {
		t.Fatalf("miss: %q %v %v", out, hit, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "k.jpg"))
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("cache entry is not ciphertext")
	}
	out, hit, err = cachedTransformKeyed(context.Background(), dir, "k.jpg", &k, gen)
	if err != nil || !hit || string(out) != "JPEG-PIXELS-TOP-SECRET" || calls != 1 {
		t.Fatalf("hit: %q %v %v calls=%d", out, hit, err, calls)
	}

	// A different key cannot read it: treated as a miss and regenerated.
	other := testCryptKey(2)
	if _, hit, _ := cachedTransformKeyed(context.Background(), dir, "k.jpg", &other, gen); hit || calls != 2 {
		t.Fatalf("foreign key served a hit (calls=%d)", calls)
	}
	// A plaintext leftover is never served from an encrypted notebook.
	_ = os.WriteFile(filepath.Join(dir, "p.jpg"), []byte("PLAIN-LEFTOVER"), 0o644)
	out, hit, _ = cachedTransformKeyed(context.Background(), dir, "p.jpg", &k, gen)
	if hit || string(out) == "PLAIN-LEFTOVER" {
		t.Fatal("plaintext cache entry served from an encrypted notebook")
	}
}

func TestReadTransformCache(t *testing.T) {
	dir := t.TempDir()
	k := testCryptKey(1)
	if _, ok := readTransformCache(dir, "none.jpg", &k); ok {
		t.Fatal("missing entry reported as hit")
	}
	_ = os.WriteFile(filepath.Join(dir, "plain.jpg"), []byte("jpeg"), 0o644)
	if b, ok := readTransformCache(dir, "plain.jpg", nil); !ok || string(b) != "jpeg" {
		t.Fatalf("plain read: %q %v", b, ok)
	}
	_ = os.WriteFile(filepath.Join(dir, "empty.jpg"), nil, 0o644)
	if _, ok := readTransformCache(dir, "empty.jpg", nil); ok {
		t.Fatal("empty file is not a hit")
	}
}

func TestLockedNotebookRefusesAttachmentReadsWithEncryptionCode(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	rec := postResource(t, srv, "work", "a.txt", "text/plain", []byte("ATTACHMENT-TOP-SECRET"))
	var up struct{ Sha string }
	decodeJSON(t, rec, &up)
	enableEnc(t, srv)
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	for _, p := range []string{"", "/thumb?w=64&h=64"} {
		rec := get(t, srv, "/n/work/resources/"+up.Sha+p, nil)
		if rec.Code != http.StatusLocked || !strings.Contains(rec.Body.String(), "encryption_locked") ||
			strings.Contains(rec.Body.String(), "TOP-SECRET") {
			t.Errorf("GET resource%s while locked: %d %s", p, rec.Code, rec.Body)
		}
	}
}

// Range requests on an encrypted notebook's attachment must be served
// without spooling plaintext to the system temp directory: with TMPDIR
// pointing nowhere, a temp-file implementation would lose Range support.
func TestEncryptedAttachmentServedFromMemoryWithRanges(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	body := []byte("0123456789-ATTACHMENT-TOP-SECRET")
	rec := postResource(t, srv, "work", "a.txt", "text/plain", body)
	var up struct{ Sha string }
	decodeJSON(t, rec, &up)
	enableEnc(t, srv)

	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "does-not-exist"))
	req := httptest.NewRequest(http.MethodGet, "/n/work/resources/"+up.Sha, nil)
	req.Header.Set("Range", "bytes=3-9")
	w := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(w, req)
	if w.Code != http.StatusPartialContent || w.Body.String() != "3456789" {
		t.Fatalf("range: %d %q", w.Code, w.Body.String())
	}
}

func TestSecureTempDir(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	nb, _ := srv.reg.Get("work")
	if dir, ok := secureTempDir(nb); !ok || dir != "" {
		t.Fatalf("plain notebook: %q %v", dir, ok)
	}
	enableEnc(t, srv)
	nb, _ = srv.reg.Get("work")

	shm := t.TempDir()
	old := secureTmpRoot
	secureTmpRoot = shm
	defer func() { secureTmpRoot = old }()
	if dir, ok := secureTempDir(nb); !ok || dir != shm {
		t.Fatalf("encrypted with RAM dir: %q %v", dir, ok)
	}
	secureTmpRoot = filepath.Join(shm, "missing")
	if _, ok := secureTempDir(nb); ok {
		t.Fatal("encrypted notebook must not fall back to a disk temp dir")
	}
}

func TestMaterializeSourceUsesGivenDirectory(t *testing.T) {
	st, err := resources.NewLocalStore(filepath.Join(t.TempDir(), "res"))
	if err != nil {
		t.Fatal(err)
	}
	sha, _, _, _ := st.Put(strings.NewReader("pixels"))
	dir := t.TempDir()
	p, cleanup, err := materializeSourceIn(dir, st, sha)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p) != dir {
		t.Fatalf("temp file in %s, want %s", filepath.Dir(p), dir)
	}
	cleanup()
	if _, err := os.Stat(p); err == nil {
		t.Fatal("cleanup left the plaintext file behind")
	}
}

func TestEnableWipesTransformCacheAndTransfers(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	nb, _ := srv.reg.Get("work")
	cache := transformCacheDir(nb)
	staged := filepath.Join(nb.Layout.Transfers(), "upload", "u1")
	imported := filepath.Join(nb.Layout.Import(), "import-killed")
	for _, d := range []string{cache, staged, imported} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(filepath.Join(cache, "old.jpg"), []byte("PLAIN-THUMB"), 0o644)
	_ = os.WriteFile(filepath.Join(staged, "data"), []byte("PLAIN-STAGED"), 0o644)
	_ = os.WriteFile(filepath.Join(imported, "x.md"), []byte("PLAIN-IMPORT"), 0o644)

	enableEnc(t, srv)
	for _, p := range []string{filepath.Join(cache, "old.jpg"), filepath.Join(staged, "data"), filepath.Join(imported, "x.md")} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("plaintext leftover survived enable: %s", p)
		}
	}
}

func TestLockWipesStagedTransfers(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	nb, _ := srv.reg.Get("work")
	staged := filepath.Join(nb.Layout.Transfers(), "import", "j1")
	imported := filepath.Join(nb.Layout.Import(), "import-killed")
	_ = os.MkdirAll(staged, 0o755)
	_ = os.MkdirAll(imported, 0o755)
	_ = os.WriteFile(filepath.Join(staged, "data"), []byte("STAGED"), 0o644)
	_ = os.WriteFile(filepath.Join(imported, "x.md"), []byte("STAGED"), 0o644)
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	for _, p := range []string{staged, imported} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("staged data survived lock: %s", p)
		}
	}
}

func TestHistoryBundleImportSkippedForEncryptedNotebook(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	nb, _ := srv.reg.Get("work")
	if err := srv.applyHistoryBundle(context.Background(), nb, []byte("# v2 git bundle\n")); err != nil {
		t.Fatalf("must be a quiet no-op, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), ".git")); err == nil {
		t.Fatal("imported history would put plaintext objects into the encrypted notebook's repo")
	}
}
