package objstore

import (
	"errors"
	"strings"
	"testing"
)

const sha64 = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

func TestKeyspaceScheme(t *testing.T) {
	ks, err := NewKeyspace("store1", "nb1")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		ks.Blob(sha64):              "store1/nb1/blobs/" + sha64,
		ks.Vault("ab", "abcd"):      "store1/nb1/vault/ab/abcd",
		ks.Trash("abcd"):            "store1/nb1/trash/abcd",
		ks.GitBundle(3, "deadbeef"): "store1/nb1/git/000003-deadbeef.bundle",
		ks.GitManifest():            "store1/nb1/git/manifest",
		ks.GitPrefix():              "store1/nb1/git/",
		ks.Prefix():                 "store1/nb1/",
		ks.BlobPrefix():             "store1/nb1/blobs/",
		LegacyBlobKey(sha64):        sha64,
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}

func TestKeyspaceBackupKeys(t *testing.T) {
	ks, err := NewKeyspace("store1", "nb1")
	if err != nil {
		t.Fatal(err)
	}
	if got := ks.BackupPrefix(); got != "store1/nb1/backups/" {
		t.Errorf("BackupPrefix = %q", got)
	}
	key, err := ks.Backup("20260301T100000Z-manifest.json")
	if err != nil || key != "store1/nb1/backups/20260301T100000Z-manifest.json" {
		t.Errorf("Backup = %q, %v", key, err)
	}
	if err := ks.Owns(key); err != nil {
		t.Errorf("a backup key is not owned by its notebook: %v", err)
	}
	for _, name := range []string{"", "..", "a/b", "../x", "a\\b", "x\n", strings.Repeat("x", 200)} {
		if _, err := ks.Backup(name); !errors.Is(err, ErrBadKey) {
			t.Errorf("Backup(%q) = %v, want ErrBadKey", name, err)
		}
	}
}

func TestKeyspaceRejectsTraversalAndForeignPrefix(t *testing.T) {
	dots := ".."
	bad := []string{"", dots, "a/b", "a\\b", ".", "a b\n", strings.Repeat("x", 200)}
	for _, b := range bad {
		if _, err := NewKeyspace(b, "nb"); !errors.Is(err, ErrBadKey) {
			t.Errorf("store %q: want ErrBadKey, got %v", b, err)
		}
		if _, err := NewKeyspace("s", b); !errors.Is(err, ErrBadKey) {
			t.Errorf("notebook %q: want ErrBadKey, got %v", b, err)
		}
	}
	a, _ := NewKeyspace("s", "nb")
	b, _ := NewKeyspace("s", "nb2")
	if strings.HasPrefix(b.Blob(sha64), a.Prefix()) {
		t.Fatal("prefix of nb must not cover nb2 (trailing slash)")
	}
	if err := a.Owns(b.Blob(sha64)); !errors.Is(err, ErrBadKey) {
		t.Fatalf("Owns foreign key: %v", err)
	}
	if err := a.Owns(a.Blob(sha64)); err != nil {
		t.Fatal(err)
	}
	if err := a.Owns("s/nb/" + dots + "/nb2/blobs/x"); !errors.Is(err, ErrBadKey) {
		t.Fatalf("Owns with dot segments: %v", err)
	}
}

func TestBlobKeyValidatesSHA(t *testing.T) {
	ks, _ := NewKeyspace("s", "n")
	if _, err := ks.BlobKey("x/y"); !errors.Is(err, ErrBadKey) {
		t.Fatalf("want ErrBadKey, got %v", err)
	}
	k, err := ks.BlobKey(sha64)
	if err != nil || k != "s/n/blobs/"+sha64 {
		t.Fatalf("%q %v", k, err)
	}
}

func TestKeyspace_trashKeysAreValidAndEscaped(t *testing.T) {
	ks := mustKeyspace(t)
	for _, bad := range []string{"", "a/b", "..", "x\ny"} {
		if _, err := ks.TrashObject(bad); !errors.Is(err, ErrBadKey) {
			t.Errorf("%q: %v", bad, err)
		}
		if _, err := ks.TrashRecord(bad); !errors.Is(err, ErrBadKey) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	k, err := ks.TrashObject("é b_c.md")
	if err != nil || k != "s/nb/trash/%C3%A9%20b_c.md" {
		t.Fatalf("%q %v", k, err)
	}
	r, _ := ks.TrashRecord("é b_c.md")
	if r != k+".json" {
		t.Fatalf("%q", r)
	}
}

func mustKeyspace(t *testing.T) Keyspace {
	t.Helper()
	ks, err := NewKeyspace("s", "nb")
	if err != nil {
		t.Fatal(err)
	}
	return ks
}
