package vault

import "testing"

func TestIsOpaqueObject_matchesTheLayoutHydrateRestores(t *testing.T) {
	id := "ab0123456789abcdef0123456789abcd"
	for rel, want := range map[string]bool{
		"ab/" + id:         true,
		"cd/" + id:         false, // fan-out folder is not the id's start
		"ab/" + id + "x":   false,
		"ab/" + id[:30]:    false,
		"a/" + id:          false,
		"x/ab/" + id:       false,
		"ab/" + id + ".md": false,
		"AB/" + id:         false,
		"note.md":          false,
		"":                 false,
	} {
		if got := IsOpaqueObject(rel); got != want {
			t.Errorf("%q: %v, want %v", rel, got, want)
		}
	}
}

func TestIsTrashName_matchesTheEntriesTheTrashLists(t *testing.T) {
	for name, want := range map[string]bool{
		"a.md": true, "a.md-3": true, "ab0123456789abcdef0123456789abcd": true,
		"a.txt": false, "": false, "a.md-x": false,
	} {
		if got := IsTrashName(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}
