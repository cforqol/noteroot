package notebooks

import (
	"bytes"
	"context"
	"os"
	"testing"

	"noteroot/internal/crypt"
)

// #211: the folder preferences file names folders, so a conversion seals it
// and a decrypt restores it.
func TestConvertNotebookSealsAndRestoresFolderPrefs(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	plain := []byte(`{"zebra-folder":{"emoji":"Z","color":"#ff0000"}}`)
	if err := os.WriteFile(l.FolderPrefs(), plain, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConvertNotebook(context.Background(), l, true, nil); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(l.FolderPrefs())
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("zebra")) {
		t.Fatal("the preferences file was not sealed")
	}
	if _, err := ConvertNotebook(context.Background(), l, false, nil); err != nil {
		t.Fatal(err)
	}
	if back, _ := os.ReadFile(l.FolderPrefs()); !bytes.Equal(back, plain) {
		t.Fatalf("restored = %q", back)
	}
}
