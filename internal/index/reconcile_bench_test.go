package index

import (
	"context"
	"fmt"
	"testing"
	"time"

	"noteroot/internal/frontmatter"
	"noteroot/internal/vault"
)

// BenchmarkUpdate_oneNoteEdit measures an Update after one note changed
// in a vault of n notes with three links each (#220): the cost of
// re-resolving links must not grow with the number of links.
func benchOneEdit(b *testing.B, n int, ids bool) {
	newID := func() string {
		if ids {
			return frontmatter.NewID()
		}
		return ""
	}
	idLine := func(id string) string {
		if id == "" {
			return ""
		}
		return "id: " + id + "\n"
	}
	root := b.TempDir()
	for i := 0; i < n; i++ {
		writeNoteTB(b, root, fmt.Sprintf("d%d/n%d.md", i%30, i),
			fmt.Sprintf("---\n%stitle: Note %d\n---\n[[Note %d]] [[Note %d]] [[Note %d]]\n", idLine(newID()), i, (i+1)%n, (i+7)%n, (i+13)%n))
	}
	v := vault.Open(root)
	id7 := newID()
	dir := b.TempDir()
	idx, _, err := Open(context.Background(), dir+"-index.db", dir+"-state.db")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = idx.Close() })
	if _, err := idx.Build(context.Background(), v); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		time.Sleep(2 * time.Millisecond)
		writeNoteTB(b, root, "d7/n7.md", fmt.Sprintf("---\n"+idLine(id7)+"title: Note 7\n---\n[[Note 8]] [[Note 14]] [[Note 20]] rev %d\n", i))
		b.StartTimer()
		if _, err := idx.Update(context.Background(), v); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkUpdate_oneNoteEdit_3000(b *testing.B) { benchOneEdit(b, 3000, true) }
func BenchmarkUpdate_oneNoteEdit_6000(b *testing.B) { benchOneEdit(b, 6000, true) }

// The no-id variant is the vault imported or edited outside the server
// (#255): every Update used to re-read the whole vault for identities.
func BenchmarkUpdate_oneNoteEditNoIDs_3000(b *testing.B) { benchOneEdit(b, 3000, false) }
