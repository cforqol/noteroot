package archiveimport

import (
	"reflect"
	"strings"
	"testing"
)

func TestIsNoteFile(t *testing.T) {
	for _, n := range []string{"a.md", "a.MD", "a.markdown", "a.txt", "a.html", "x/a.HTM"} {
		if !IsNoteFile(n) {
			t.Errorf("%q should be a note", n)
		}
	}
	for _, n := range []string{"a.png", "a.pdf", "a", "a.md.bak"} {
		if IsNoteFile(n) {
			t.Errorf("%q should not be a note", n)
		}
	}
	if !IsMarkdown("x.markdown") || IsMarkdown("x.txt") {
		t.Fatal("IsMarkdown wrong")
	}
}

func TestNotePath(t *testing.T) {
	cases := []struct{ dest, member, want string }{
		{"", "a.md", "a.md"},
		{"", "Dir/b.txt", "Dir/b.md"},
		{"Imported", "Dir/c.html", "Imported/Dir/c.md"},
		{"Imported", "d.markdown", "Imported/d.md"},
	}
	for _, c := range cases {
		if got := NotePath(c.dest, c.member); got != c.want {
			t.Errorf("NotePath(%q,%q) = %q, want %q", c.dest, c.member, got, c.want)
		}
	}
}

func TestToMarkdown(t *testing.T) {
	if got := ToMarkdown("a.md", []byte("# Mine\ntext")); got != "# Mine\ntext" {
		t.Fatalf("markdown must be verbatim, got %q", got)
	}
	got := ToMarkdown("dir/Shopping list.txt", []byte("milk\neggs\n"))
	if got != "# Shopping list\n\nmilk\neggs\n" {
		t.Fatalf("got %q", got)
	}
	html := ToMarkdown("p.html", []byte("\ufeff<p>hi</p>"))
	if html != "# p\n\n<p>hi</p>" {
		t.Fatalf("html got %q", html)
	}
}

func TestIsLocalRef(t *testing.T) {
	for _, r := range []string{"a.png", "res/a.png", "../a.png", "./a.png", "a%20b.png"} {
		if !IsLocalRef(r) {
			t.Errorf("%q should be local", r)
		}
	}
	for _, r := range []string{"", "#top", "http://x/y.png", "https://x", "data:image/png;base64,AA", "mailto:a@b", "//cdn/x.png"} {
		if IsLocalRef(r) {
			t.Errorf("%q should not be local", r)
		}
	}
}

func TestRefsAndRewrite(t *testing.T) {
	text := "![a](res/a.png) [doc](files/d.pdf \"title\") <img src=\"res/b.png\" alt=x>\n" +
		"![remote](https://x/y.png) [top](#h) ![a again](res/a.png)"
	want := []string{"res/a.png", "files/d.pdf", "res/b.png"}
	if got := Refs(text); !reflect.DeepEqual(got, want) {
		t.Fatalf("Refs = %v, want %v", got, want)
	}
	out := RewriteRefs(text, func(t string) (string, bool) {
		if t == "files/d.pdf" {
			return "", false // unresolved: must stay untouched
		}
		return "/n/s/resources/" + strings.ReplaceAll(t, "/", "_"), true
	})
	for _, frag := range []string{
		"![a](/n/s/resources/res_a.png)",
		`[doc](files/d.pdf "title")`,
		`<img src="/n/s/resources/res_b.png" alt=x>`,
		"![remote](https://x/y.png)",
		"[top](#h)",
		"![a again](/n/s/resources/res_a.png)",
	} {
		if !strings.Contains(out, frag) {
			t.Errorf("missing %q in\n%s", frag, out)
		}
	}
}

func TestIndexResolve(t *testing.T) {
	files := []string{
		"Notes/a.md", "Notes/files/pic.png", "Notes/files/My Doc.pdf",
		"assets/logo.svg", "x/dup.png", "y/dup.png", "y/z/dup.png",
	}
	files = append(files, "n/work/resources/aaa", "n/other/resources/aaa")
	ix := NewIndex(files)
	cases := []struct {
		member, target, want string
		ok                   bool
	}{
		// A site-absolute link names the entry from the archive root even
		// when another entry shares its basename (noteroot's own export).
		{"Notes/a.md", "/n/work/resources/aaa", "n/work/resources/aaa", true},
		{"Notes/a.md", "/n/other/resources/aaa", "n/other/resources/aaa", true},
	}
	for _, c := range cases {
		if got, ok := ix.Resolve(c.member, c.target); got != c.want || ok != c.ok {
			t.Errorf("Resolve(%q,%q) = %q,%v want %q,%v", c.member, c.target, got, ok, c.want, c.ok)
		}
	}
	cases = []struct {
		member, target, want string
		ok                   bool
	}{
		{"Notes/a.md", "files/pic.png", "Notes/files/pic.png", true},          // relative to the note
		{"Notes/a.md", "assets/logo.svg", "assets/logo.svg", true},            // relative to the root
		{"Notes/a.md", "../assets/logo.svg", "assets/logo.svg", true},         // parent hop
		{"Notes/a.md", "files/My%20Doc.pdf", "Notes/files/My Doc.pdf", true},  // url-decoded
		{"Notes/a.md", "files/pic.png?raw=1#x", "Notes/files/pic.png", true},  // query/fragment
		{"Notes/a.md", "somewhere/else/PIC.PNG", "Notes/files/pic.png", true}, // unique basename, any folder name
		{"Notes/a.md", `files\pic.png`, "Notes/files/pic.png", true},          // windows separators
		{"Notes/a.md", "missing.png", "", false},
		{"Notes/a.md", "a.md", "", false}, // notes are not attachments
		{"Notes/a.md", "", "", false},
		{"Notes/a.md", "q/y/dup.png", "y/dup.png", true},  // suffix match among duplicates
		{"y/n.md", "nope/dup.png", "y/dup.png", true},     // same dir as note preferred
		{"Notes/a.md", "nope/dup.png", "x/dup.png", true}, // fallback: first sorted
	}
	for _, c := range cases {
		got, ok := ix.Resolve(c.member, c.target)
		if got != c.want || ok != c.ok {
			t.Errorf("Resolve(%q,%q) = %q,%v want %q,%v", c.member, c.target, got, ok, c.want, c.ok)
		}
	}
}
