package vault

import (
	"errors"
	"testing"
)

func TestRenameRemote_opaqueRenameOntoAnExistingNameRestoresTheStoreHeader(t *testing.T) {
	v0, _, _ := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	for _, p := range []string{"a.md", "b.md"} {
		if _, err := v.Write(p, []byte("x"), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("a.md")
	if err := v.Rename("a.md", "b.md"); err == nil || errors.Is(err, nil) {
		t.Fatalf("a taken name must fail: %v", err)
	}
	if got := pathInStore(t, v, spy.Store, ks.Vault(id[:2], id)); got != "a.md" {
		t.Fatalf("the store header was left at %q", got)
	}
}

func TestRenameDirRemote_opaqueFolderOntoAnExistingFolderRestoresTheStoreHeaders(t *testing.T) {
	v0, _, _ := opaqueVault(t)
	v, spy, ks := withSpy(t, v0)
	for _, p := range []string{"f/a.md", "g/b.md"} {
		if _, err := v.Write(p, []byte("x"), WriteOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	idx, _ := v.index()
	id, _ := idx.Lookup("f/a.md")
	if err := v.RenameDir("f", "g"); err == nil {
		t.Fatal("a taken folder must fail")
	}
	if got := pathInStore(t, v, spy.Store, ks.Vault(id[:2], id)); got != "f/a.md" {
		t.Fatalf("the store header was left at %q", got)
	}
}
