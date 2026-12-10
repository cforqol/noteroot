package notebooks

import (
	"bytes"
	"context"
	"os"
	"testing"

	"noteroot/internal/crypt"
)

// #259: collections name and query a notebook's content, so a conversion
// seals the file and a decrypt restores it.
func TestConvertNotebookSealsAndRestoresCollections(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	plain := []byte(`{"version":1,"collections":[{"id":"1","name":"zebra-name","query":"zebra-query"}]}`)
	if err := os.WriteFile(l.Collections(), plain, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConvertNotebook(context.Background(), l, true, nil); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(l.Collections())
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("zebra")) {
		t.Fatal("the collections file was not sealed")
	}
	if _, err := ConvertNotebook(context.Background(), l, false, nil); err != nil {
		t.Fatal(err)
	}
	if back, _ := os.ReadFile(l.Collections()); !bytes.Equal(back, plain) {
		t.Fatalf("restored = %q", back)
	}
}
