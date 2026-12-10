package notebooks

import (
	"bytes"
	"context"
	"os"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/state"
)

func stateFileHas(t *testing.T, l Layout, marker string) bool {
	t.Helper()
	b, _ := os.ReadFile(l.StateDB())
	w, _ := os.ReadFile(l.StateDB() + "-wal")
	return bytes.Contains(append(b, w...), []byte(marker))
}

// #212: a conversion seals the names in state.db and a decrypt restores
// them, with the rest of the run unchanged.
func TestConvertNotebookSealsAndRestoresStateNames(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	ctx := context.Background()

	// Written while the notebook is still addressed in plain form.
	crypt.Keys.Disable(l.Vault())
	plain, _, err := state.OpenFor(ctx, l.StateDB(), l.Vault())
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.UpsertIdentity(ctx, "clients/acme/q4.md", "01ARZ3NDEKTSV4RRFFQ69G5FAV21"); err != nil {
		t.Fatal(err)
	}
	_ = plain.Close()
	if !stateFileHas(t, l, "acme") {
		t.Fatal("precondition: plain state.db names the folder")
	}
	if err := f.reg.Unlock("work", []byte("correct horse")); err != nil {
		t.Fatal(err)
	}

	if _, err := ConvertNotebook(ctx, l, true, nil); err != nil {
		t.Fatal(err)
	}
	if stateFileHas(t, l, "acme") {
		t.Fatal("state.db still names the folder after encrypting")
	}
	db, _, _ := state.OpenFor(ctx, l.StateDB(), l.Vault())
	if uid, ok, _ := db.UIDByPath(ctx, "clients/acme/q4.md"); !ok || uid != "01ARZ3NDEKTSV4RRFFQ69G5FAV21" {
		t.Fatalf("identity lost: %q %v", uid, ok)
	}
	_ = db.Close()

	if _, err := ConvertNotebook(ctx, l, false, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(l.StateDB()); bytes.Contains(b, []byte("nrn1:")) {
		t.Fatal("sealed names left after decrypting")
	}
	crypt.Keys.Disable(l.Vault())
	plain, _, _ = state.OpenFor(ctx, l.StateDB(), l.Vault())
	defer func() { _ = plain.Close() }()
	if _, ok, _ := plain.UIDByPath(ctx, "clients/acme/q4.md"); !ok {
		t.Fatal("identity lost across decrypt")
	}
}

func TestConvertNotebookWithoutStateDBStillWorks(t *testing.T) {
	f := convFixture(t)
	_ = os.Remove(f.nb.Layout.StateDB())
	if _, err := ConvertNotebook(context.Background(), f.nb.Layout, true, nil); err != nil {
		t.Fatal(err)
	}
}
