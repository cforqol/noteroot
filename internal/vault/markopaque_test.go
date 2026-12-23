package vault

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMarkOpaque_writesAnEmptyManifestOnceAndNeverFollowsALink(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vault")
	if err := MarkOpaque(root); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(root, ManifestFile))
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != 0 {
		t.Fatalf("%v %v", fi, err)
	}
	if ents, _ := os.ReadDir(root); len(ents) != 1 {
		t.Fatalf("a temp file stays: %v", ents)
	}
	// a manifest that is there stays as it is
	if err := os.WriteFile(filepath.Join(root, ManifestFile), []byte("index"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MarkOpaque(root); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ManifestFile)); string(b) != "index" {
		t.Fatalf("%q", b)
	}
}

func TestMarkOpaque_aLinkAtTheManifestsNameIsRefusedNotWrittenThrough(t *testing.T) {
	for name, target := range map[string]func(string) string{
		"dangling": func(d string) string { return filepath.Join(d, "victim") },
		"live": func(d string) string {
			p := filepath.Join(d, "victim")
			_ = os.WriteFile(p, []byte("keep"), 0o600)
			return p
		},
	} {
		t.Run(name, func(t *testing.T) {
			outside := t.TempDir()
			victim := target(outside)
			root := t.TempDir()
			if err := os.Symlink(victim, filepath.Join(root, ManifestFile)); err != nil {
				t.Fatal(err)
			}
			if err := MarkOpaque(root); err == nil {
				t.Fatal("a link was accepted")
			}
			if b, err := os.ReadFile(victim); err == nil && string(b) != "keep" {
				t.Fatalf("written through the link: %q", b)
			}
			if name == "dangling" {
				if _, err := os.Lstat(victim); err == nil {
					t.Fatal("the link's target was created")
				}
			}
		})
	}
}

func TestMarkOpaque_aDirectoryOrAnUnwritableRootIsAnError(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ManifestFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := MarkOpaque(root); err == nil {
		t.Fatal("a directory was accepted")
	}
	if os.Geteuid() == 0 {
		return
	}
	ro := t.TempDir()
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
	if err := MarkOpaque(ro); err == nil {
		t.Fatal("a read-only root took the manifest")
	}
	// a path below a plain file cannot be made
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MarkOpaque(filepath.Join(f, "vault")); err == nil {
		t.Fatal("a root below a file was made")
	}
}
