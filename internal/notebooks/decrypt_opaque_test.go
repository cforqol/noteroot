package notebooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/vault"
)

func decryptKey(t *testing.T, f fixture) crypt.Key {
	t.Helper()
	p, _ := f.nb.Manifest.Encryption.Params()
	k, err := p.Unlock([]byte("correct horse"))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// #210: the offline decrypt restores names and the tree from the sealed
// headers alone: the manifest is a cache and may be gone.
func TestDecryptToWorksWithoutTheManifest(t *testing.T) {
	f := convFixture(t)
	if _, err := ConvertNotebook(context.Background(), f.nb.Layout, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.nb.Layout.Vault(), vault.ManifestFile)); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	if _, err := DecryptTo(context.Background(), f.nb.Layout, decryptKey(t, f), out); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{
		"vault/a.md":     "alpha TOP-SECRET",
		"vault/sub/b.md": "beta TOP-SECRET",
		"trash/old.md":   "trashed TOP-SECRET",
	} {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q %v", rel, got, err)
		}
	}
}

// Two ids for one path (an interrupted conversion) never fail a recovery:
// the second copy keeps a marked name.
func TestDecryptToKeepsDuplicatePaths(t *testing.T) {
	f := convFixture(t)
	if _, err := ConvertNotebook(context.Background(), f.nb.Layout, true, nil); err != nil {
		t.Fatal(err)
	}
	k := decryptKey(t, f)
	dup := vault.NewID()
	ct, _ := crypt.SealMeta(k, []byte("older copy"), crypt.Meta{Path: "a.md", MTime: time.Now().Add(-time.Hour)})
	p := filepath.Join(f.nb.Layout.Vault(), vault.FileFor(dup))
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, ct, 0o644)

	out := filepath.Join(t.TempDir(), "out")
	if _, err := DecryptTo(context.Background(), f.nb.Layout, k, out); err != nil {
		t.Fatalf("a duplicate path aborted the recovery: %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(out, "vault"))
	var plain, marked int
	for _, e := range ents {
		switch {
		case e.Name() == "a.md":
			plain++
		case strings.HasPrefix(e.Name(), "a.md.conflict-"):
			marked++
		}
	}
	if plain != 1 || marked != 1 {
		t.Fatalf("vault output = %v", ents)
	}
}

// Files that are not valid opaque files fall through to the plain handling.
func TestOpaqueTargetFallsBackForOtherFiles(t *testing.T) {
	var k crypt.Key
	out := t.TempDir()
	dir := t.TempDir()
	cases := map[string]struct{ part, name string }{
		"not an id":    {"vault", "note.md"},
		"unknown part": {"resources", vault.NewID()},
	}
	for name, c := range cases {
		if _, _, ok := opaqueTarget(c.part, filepath.Join(dir, "ab", c.name), c.name, out, k); ok {
			t.Errorf("%s: treated as opaque", name)
		}
	}
	id := vault.NewID()
	// Right shape, wrong fan-out folder.
	wrong := filepath.Join(dir, "zz", id)
	_ = os.MkdirAll(filepath.Dir(wrong), 0o755)
	_ = os.WriteFile(wrong, []byte("x"), 0o644)
	if _, _, ok := opaqueTarget("vault", wrong, id, out, k); ok {
		t.Error("a misplaced file was treated as opaque")
	}
	// Right place, not sealed.
	right := filepath.Join(dir, id[:2], id)
	_ = os.MkdirAll(filepath.Dir(right), 0o755)
	_ = os.WriteFile(right, []byte("plain"), 0o644)
	if _, _, ok := opaqueTarget("vault", right, id, out, k); ok {
		t.Error("an unsealed file was treated as opaque")
	}
	if _, _, ok := opaqueTarget("vault", filepath.Join(dir, id[:2], "gone"+id[4:]), id, out, k); ok {
		t.Error("a missing file was treated as opaque")
	}
	// A trash entry with no record falls back to the id.
	tp := filepath.Join(dir, id)
	_ = os.WriteFile(tp, []byte("x"), 0o644)
	if dst, _, ok := opaqueTarget("trash", tp, id, out, k); ok {
		t.Errorf("a trash file without a record was mapped to %s", dst)
	}
}

// A decrypt of a notebook that never got the opaque layout still works
// in place, like before.
func TestDecryptNotebookWithoutTheOpaqueLayout(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	k := decryptKey(t, f)
	for _, rel := range []string{"a.md", "sub/b.md"} {
		if _, err := crypt.ConvertFile(filepath.Join(l.Vault(), filepath.FromSlash(rel)), k, true); err != nil {
			t.Fatal(err)
		}
	}
	if vault.IsOpaque(l.Vault()) {
		t.Fatal("precondition: plain-named encrypted notebook")
	}
	if _, err := ConvertNotebook(context.Background(), l, false, nil); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"a.md": "alpha TOP-SECRET", "sub/b.md": "beta TOP-SECRET"} {
		got, err := os.ReadFile(filepath.Join(l.Vault(), filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q %v", rel, got, err)
		}
	}
}

// Notes written between conversion passes (a plugin write that raced the
// pause) are picked up by the next pass.
func TestConvertNotebookPicksUpLateNotes(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	if _, err := ConvertNotebook(context.Background(), l, true, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.Vault(), "late.md"), []byte("late TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := ConvertNotebook(context.Background(), l, true, nil)
	if err != nil || res.Changed != 1 {
		t.Fatalf("second pass = %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(l.Vault(), "late.md")); err == nil {
		t.Fatal("the late note stayed plain")
	}
	if got, _ := vault.Open(l.Vault()).Read("late.md"); string(got) != "late TOP-SECRET" {
		t.Fatalf("late note = %q", got)
	}
}
