package index

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"noteroot/internal/vault"
)

const (
	cidA = "01ARZ3NDEKTSV4RRFFQ69G5FAV01"
	cidB = "01ARZ3NDEKTSV4RRFFQ69G5FAV02"
	cidC = "01ARZ3NDEKTSV4RRFFQ69G5FAV03"
)

func commentNote(id, quote string) string {
	return fmt.Sprintf("---\nid: %s\ntitle: \"Comment: %s\"\ntype: comment\nquote: %s\n---\n\nbody of %s\n", id, quote, quote, id)
}

func buildComments(t *testing.T, files map[string]string) (*Index, context.Context) {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	for p, c := range files {
		writeNote(t, root, p, c)
	}
	idx := openTestIndex(t)
	if _, err := idx.Build(ctx, vault.Open(root)); err != nil {
		t.Fatal(err)
	}
	return idx, ctx
}

func TestComments_listsCommentNotesWithLinkingNotesAndOrphans(t *testing.T) {
	idx, ctx := buildComments(t, map[string]string{
		"a/n.md":                      "---\ntitle: N\n---\nsome [[" + cidA + "|quoted]] text and [[" + cidB + "|more]]\n",
		"a/other.md":                  "---\ntitle: Other\n---\nagain [[" + cidA + "|quoted]]\n",
		"a/_comments/" + cidA + ".md": commentNote(cidA, "quoted"),
		"a/_comments/" + cidB + ".md": commentNote(cidB, "more"),
		"_comments/" + cidC + ".md":   commentNote(cidC, "lonely"),
		"plain.md":                    "not a comment\n",
		"a/_comments/sub/deep.md":     "---\ntitle: deeper\n---\nnot direct\n",
		"x_comments/y.md":             "---\ntitle: lookalike\n---\n",
	})
	got, err := idx.Comments(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	want := []Comment{
		{Path: "_comments/" + cidC + ".md", ID: cidC, Title: "Comment: lonely", LinkedFrom: []string{}, Orphan: true},
		{Path: "a/_comments/" + cidA + ".md", ID: cidA, Title: "Comment: quoted", LinkedFrom: []string{"a/n.md", "a/other.md"}},
		{Path: "a/_comments/" + cidB + ".md", ID: cidB, Title: "Comment: more", LinkedFrom: []string{"a/n.md"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Comments =\n%+v\nwant\n%+v", got, want)
	}
}

func TestComments_limitCutsTheListNotTheLinks(t *testing.T) {
	idx, ctx := buildComments(t, map[string]string{
		"n.md":                      "[[" + cidA + "|a]] [[" + cidA + "|b]]\n",
		"o.md":                      "[[" + cidA + "|a]]\n",
		"_comments/" + cidA + ".md": commentNote(cidA, "a"),
		"_comments/" + cidB + ".md": commentNote(cidB, "b"),
		"_comments/" + cidC + ".md": commentNote(cidC, "c"),
	})
	got, err := idx.Comments(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != cidA || got[1].ID != cidB {
		t.Fatalf("limit 2 = %+v", got)
	}
	if !reflect.DeepEqual(got[0].LinkedFrom, []string{"n.md", "o.md"}) {
		t.Errorf("links of the first = %v", got[0].LinkedFrom)
	}
	if def, _ := idx.Comments(ctx, 0); len(def) != 3 {
		t.Errorf("limit 0 should use the default, got %d", len(def))
	}
}

func TestComments_noneIsAnEmptyList(t *testing.T) {
	idx, ctx := buildComments(t, map[string]string{"a.md": "x\n"})
	got, err := idx.Comments(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("Comments = %#v, want empty non-nil", got)
	}
}

func TestComments_closedIndexIsAnError(t *testing.T) {
	idx := openTestIndex(t)
	_ = idx.Close()
	if _, err := idx.Comments(context.Background(), 10); err == nil {
		t.Fatal("want an error from a closed index")
	}
}

func TestIsCommentPath(t *testing.T) {
	for p, want := range map[string]bool{
		"_comments/x.md":     true,
		"a/b/_comments/x.md": true,
		"_comments/x.txt":    false,
		"_comments/s/x.md":   false,
		"x_comments/x.md":    false,
		"_comments.md":       false,
		"":                   false,
	} {
		if got := IsCommentPath(p); got != want {
			t.Errorf("IsCommentPath(%q) = %v, want %v", p, got, want)
		}
	}
}
