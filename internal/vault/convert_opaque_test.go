package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

func writePlain(t *testing.T, root, rel, body string, mtime time.Time) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// opaqueConverter is an encrypted vault with the opaque layout just
// switched on and a converter over it.
func opaqueConverter(t *testing.T) (*Vault, string, crypt.Key, *OpaqueConverter) {
	t.Helper()
	v, root, k := encVault(t)
	if err := InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	c, err := v.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	return v, root, k, c
}

func idFiles(t *testing.T, root string) int {
	t.Helper()
	n := 0
	for _, name := range diskNames(t, root) {
		if validID(filepath.Base(name)) {
			n++
		}
	}
	return n
}

func TestEncryptMovesNotesIntoIDsAndKeepsTheirTimes(t *testing.T) {
	v, root, k, c := opaqueConverter(t)
	when := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	writePlain(t, root, "clients/acme/q4.md", "TOP-SECRET plan", when)
	// A note an older version encrypted in place (format v1, plain name).
	ct, _ := crypt.Seal(k, []byte("v1 body"))
	if err := os.WriteFile(filepath.Join(root, "old.md"), ct, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"clients/acme/q4.md", "old.md"} {
		if changed, err := c.Encrypt(rel); err != nil || !changed {
			t.Fatalf("Encrypt(%s) = %v %v", rel, changed, err)
		}
	}
	// Until the manifest is saved the plain files stay: a crash loses nothing.
	if _, err := os.Stat(filepath.Join(root, "old.md")); err != nil {
		t.Fatal("the plain file was removed before the manifest was saved")
	}
	if err := c.Finish(true); err != nil {
		t.Fatal(err)
	}
	for _, n := range diskNames(t, root) {
		if strings.Contains(n, "acme") || strings.Contains(n, "q4") || strings.HasSuffix(n, ".md") || strings.Contains(n, "clients") {
			t.Fatalf("disk still shows a name: %q", n)
		}
	}
	if got, err := v.Read("clients/acme/q4.md"); err != nil || string(got) != "TOP-SECRET plan" {
		t.Fatalf("Read = %q %v", got, err)
	}
	if got, _ := v.Read("old.md"); string(got) != "v1 body" {
		t.Fatalf("v1 note = %q", got)
	}
	if _, mtime, err := v.Stat("clients/acme/q4.md"); err != nil || !mtime.Equal(when) {
		t.Fatalf("mtime = %v (%v), want %v", mtime, err, when)
	}
}

func TestEncryptAfterACrashDoesNotDuplicateOrLoseNotes(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	now := time.Now()
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		writePlain(t, root, n, "body "+n, now)
	}
	// "Crash" after converting two notes, before the manifest was saved:
	// the converted copies exist on disk, the manifest does not know them.
	_, _ = c.Encrypt("a.md")
	_, _ = c.Encrypt("b.md")
	dropNames(root)
	forgetPending(c)
	if idFiles(t, root) != 2 {
		t.Fatalf("precondition: %d id files", idFiles(t, root))
	}

	// The retry converts everything again and sweeps what the crash left.
	c2, err := v.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		if _, err := c2.Encrypt(n); err != nil {
			t.Fatal(err)
		}
	}
	if err := c2.Finish(true); err != nil {
		t.Fatal(err)
	}
	if idFiles(t, root) != 3 {
		t.Fatalf("id files after retry = %d, want 3 (orphans swept)", idFiles(t, root))
	}
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		if got, err := v.Read(n); err != nil || string(got) != "body "+n {
			t.Fatalf("Read(%s) = %q %v", n, got, err)
		}
	}
}

// A crash after the manifest was saved but before the plain copy was
// removed: the retry removes the plain copy and mints no second id.
func TestEncryptRemovesTheLeftoverPlainCopy(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	writePlain(t, root, "a.md", "body", time.Now())
	_, _ = c.Encrypt("a.md")
	if err := c.Flush(); err != nil { // saves the manifest and removes the plain file
		t.Fatal(err)
	}
	// Put the plain copy back, as if the removal had not happened.
	writePlain(t, root, "a.md", "body", time.Now())
	before := idFiles(t, root)
	c2, _ := v.NewOpaqueConverter()
	if changed, err := c2.Encrypt("a.md"); err != nil || !changed {
		t.Fatalf("Encrypt = %v %v", changed, err)
	}
	if err := c2.Finish(true); err != nil {
		t.Fatal(err)
	}
	if idFiles(t, root) != before {
		t.Fatalf("a second id was minted: %d -> %d", before, idFiles(t, root))
	}
	if _, err := os.Stat(filepath.Join(root, "a.md")); !os.IsNotExist(err) {
		t.Fatal("the plain copy survived")
	}
}

func TestEncryptLargeFileStreams(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	big := strings.Repeat("0123456789abcdef", (MaxReadBytes+1024)/16)
	writePlain(t, root, "big.bin", big, time.Now())
	if _, err := c.Encrypt("big.bin"); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(true); err != nil {
		t.Fatal(err)
	}
	idx := mustIndex(t, v)
	id, ok := idx.Lookup("big.bin")
	if !ok {
		t.Fatal("not indexed")
	}
	raw, _ := os.ReadFile(filepath.Join(root, FileFor(id)))
	k, _ := v.state().Require()
	pt, err := crypt.Open(k, raw)
	if err != nil || !bytes.Equal(pt, []byte(big)) {
		t.Fatalf("large file did not round trip: %v", err)
	}
}

func TestDecryptRestoresNamesTimesAndFolders(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	when := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	writePlain(t, root, "clients/acme/q4.md", "TOP-SECRET plan", when)
	writePlain(t, root, "top.md", "top", when)
	_, _ = c.Encrypt("clients/acme/q4.md")
	_, _ = c.Encrypt("top.md")
	if err := c.Finish(true); err != nil {
		t.Fatal(err)
	}
	if err := v.Mkdir("ideas/later"); err != nil {
		t.Fatal(err)
	}

	d, err := v.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"clients/acme/q4.md", "top.md"} {
		if changed, err := d.Decrypt(rel); err != nil || !changed {
			t.Fatalf("Decrypt(%s) = %v %v", rel, changed, err)
		}
	}
	if err := d.Finish(false); err != nil {
		t.Fatal(err)
	}
	if IsOpaque(root) {
		t.Fatal("the manifest survived a decrypt")
	}
	raw, err := os.ReadFile(filepath.Join(root, "clients", "acme", "q4.md"))
	if err != nil || string(raw) != "TOP-SECRET plan" {
		t.Fatalf("plain file = %q %v", raw, err)
	}
	fi, _ := os.Stat(filepath.Join(root, "clients", "acme", "q4.md"))
	if !fi.ModTime().Equal(when) {
		t.Fatalf("mtime = %v, want %v", fi.ModTime(), when)
	}
	if _, err := os.Stat(filepath.Join(root, "ideas", "later")); err != nil {
		t.Fatal("an empty folder was lost")
	}
	if idFiles(t, root) != 0 {
		t.Fatalf("id files left: %v", diskNames(t, root))
	}
	for _, n := range diskNames(t, root) {
		if len(n) == 2 {
			t.Fatalf("fan-out folder left behind: %q", n)
		}
	}
	// And the vault reads like any plain one again.
	if got, err := v.Read("top.md"); err != nil || string(got) != "top" {
		t.Fatalf("Read = %q %v", got, err)
	}
}

func TestDecryptResumesAfterAnInterruption(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		writePlain(t, root, n, "body "+n, time.Now())
		_, _ = c.Encrypt(n)
	}
	if err := c.Finish(true); err != nil {
		t.Fatal(err)
	}
	d, _ := v.NewOpaqueConverter()
	_, _ = d.Decrypt("a.md")
	_ = d.Flush()
	_, _ = d.Decrypt("b.md") // interrupted before the flush
	forgetPending(d)
	dropNames(root)

	d2, err := v.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range mustIndex(t, v).List() {
		if _, err := d2.Decrypt(e.Path); err != nil {
			t.Fatal(err)
		}
	}
	if err := d2.Finish(false); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.md", "b.md", "c.md"} {
		raw, err := os.ReadFile(filepath.Join(root, n))
		if err != nil || string(raw) != "body "+n {
			t.Fatalf("%s = %q %v", n, raw, err)
		}
	}
	if idFiles(t, root) != 0 || IsOpaque(root) {
		t.Fatalf("not fully decrypted: %v", diskNames(t, root))
	}
}

func TestConverterNeedsAnUnlockedOpaqueVault(t *testing.T) {
	v, root, _ := encVault(t)
	if _, err := v.NewOpaqueConverter(); err == nil {
		t.Fatal("converter on a vault without the layout")
	}
	_ = InitOpaque(root)
	crypt.Keys.Lock(root)
	if _, err := v.NewOpaqueConverter(); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked: %v", err)
	}
}

func TestEncryptRefusesWhatIsNotAPlainFile(t *testing.T) {
	_, root, _, c := opaqueConverter(t)
	_ = os.MkdirAll(filepath.Join(root, "dir"), 0o755)
	if _, err := c.Encrypt("dir"); err == nil {
		t.Fatal("a folder was encrypted as a note")
	}
	if _, err := c.Encrypt("missing.md"); err == nil {
		t.Fatal("a missing file was encrypted")
	}
	if _, err := c.Decrypt("missing.md"); err == nil {
		t.Fatal("a missing note was decrypted")
	}
}

func TestConvertFilesSkipsOpaqueFiles(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	writePlain(t, root, "a.md", "x", time.Now())
	_, _ = c.Encrypt("a.md")
	_ = c.Finish(true)
	writePlain(t, root, "late.md", "y", time.Now())
	files, err := v.ConvertFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != "late.md" {
		t.Fatalf("ConvertFiles = %v", files)
	}
}

// forgetPending simulates a crash: whatever a converter had queued for
// removal after the manifest save is simply never done.
func forgetPending(c *OpaqueConverter) { c.legacy, c.ids = nil, nil }

// A crash while a copy was being written leaves its temp file (".<id>.conv.N")
// in the fan-out folder. The retry must sweep it: it is neither a note nor a
// plaintext leak, but nothing else would ever remove it (#184).
func TestEncryptSweepsTempFilesACrashLeft(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	writePlain(t, root, "a.md", "body", time.Now())
	if _, err := c.Encrypt("a.md"); err != nil {
		t.Fatal(err)
	}
	if err := c.Finish(true); err != nil {
		t.Fatal(err)
	}
	var fan string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && validID(d.Name()) {
			fan = filepath.Dir(p)
		}
		return nil
	})
	if fan == "" {
		t.Fatal("no id file found")
	}
	// A real temp file's id starts with its fan-out folder's name.
	leftover := filepath.Join(fan, "."+filepath.Base(fan)+NewID()[2:]+".conv.123456")
	if err := os.WriteFile(leftover, []byte("partial ciphertext"), 0o644); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(fan, ".conv.keepme") // not ours: a name that is not "."+id+".conv.*"
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Look-alikes that must stay: inside a hidden folder (.git), and in a
	// fan-out folder whose name is not the id's first two characters.
	hidden := filepath.Join(root, ".git", "ab", ".ab"+NewID()[2:]+".conv.1")
	if err := os.MkdirAll(filepath.Dir(hidden), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hidden, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := "00"
	if filepath.Base(fan) == other {
		other = "01"
	}
	mismatch := filepath.Join(fan, "."+other+NewID()[2:]+".conv.2")
	if err := os.WriteFile(mismatch, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	c2, err := v.NewOpaqueConverter()
	if err != nil {
		t.Fatal(err)
	}
	if err := c2.Finish(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("crash temp file still there: %v", err)
	}
	for _, p := range []string{hidden, mismatch} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("look-alike %s was removed: %v", p, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("an unrelated file was removed: %v", err)
	}
	if got, err := v.Read("a.md"); err != nil || string(got) != "body" {
		t.Fatalf("note damaged: %q %v", got, err)
	}
}
