package storecfg

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMode_aNotebookIdMustHaveTheRealFormat(t *testing.T) {
	for _, id := range []string{"nb", "a/b", strings.Repeat("A", 29), strings.Repeat("A", 27), strings.ToLower(bkA), "00000000000000000000000000U!", "0000000000000000000000000ILO"} {
		if err := WriteMode(t.TempDir(), Mode{Books: map[string]string{id: ModeLocal}}); err == nil {
			t.Errorf("WriteMode took the id %q", id)
		}
		dir := t.TempDir()
		raw, _ := json.Marshal(map[string]any{"books": map[string]string{id: ModeExternal}})
		if err := os.WriteFile(filepath.Join(dir, ModeFile), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := ReadMode(dir)
		if err == nil || !strings.Contains(err.Error(), "notebook id") {
			t.Errorf("ReadMode of the id %q: %v", id, err)
		}
		bad := Pending{Location: loc, StoreID: strings.Repeat("cd", 16), Choice: ChoiceMigrate, Books: map[string]string{id: ModeExternal}}
		if err := WritePending(t.TempDir(), bad); err == nil {
			t.Errorf("WritePending took the id %q", id)
		}
	}
}

func TestPruneBooks_dropsTheEntriesOfNotebooksThatAreGoneAndOnlyThose(t *testing.T) {
	dir := t.TempDir()
	if n, err := PruneBooks(dir, func(string) bool { return false }); n != 0 || err != nil {
		t.Fatalf("no file: %d %v", n, err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	_ = WriteMode(dir, Mode{Mode: ModeLocal, DeclinedAt: at, Books: map[string]string{bkA: ModeExternal, bkB: ModeLocal}})
	if n, err := PruneBooks(dir, func(string) bool { return true }); n != 0 || err != nil {
		t.Fatalf("all known: %d %v", n, err)
	}
	n, err := PruneBooks(dir, func(id string) bool { return id == bkB })
	if n != 1 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
	m, _, _ := ReadMode(dir)
	if len(m.Books) != 1 || m.Books[bkB] != ModeLocal || m.Mode != ModeLocal || !m.DeclinedAt.Equal(at) {
		t.Fatalf("%+v", m)
	}
	// idempotent
	if n, err := PruneBooks(dir, func(id string) bool { return id == bkB }); n != 0 || err != nil {
		t.Fatalf("again: %d %v", n, err)
	}
	// the last external entry goes: the offer ends with it when nothing else is in the store
	_ = WriteMode(dir, Mode{Books: map[string]string{bkA: ModeExternal}, CleanupOffer: &CleanupOffer{At: at}})
	if _, err := PruneBooks(dir, func(string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	m, _, _ = ReadMode(dir)
	if len(m.Books) != 0 || m.CleanupOffer != nil {
		t.Fatalf("%+v", m)
	}
}

func TestPruneBooks_aBrokenFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ModeFile), []byte("{"), 0o600)
	if _, err := PruneBooks(dir, func(string) bool { return false }); err == nil {
		t.Fatal("a broken file must not be rewritten")
	}
}
