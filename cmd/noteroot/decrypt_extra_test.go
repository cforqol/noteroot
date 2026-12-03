package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/notebooks"
)

func TestDecryptCLI_outputProblemsAreReported(t *testing.T) {
	nbDir := encryptedNotebook(t)
	noEnv := func(string) string { return "" }

	// Non-empty output directory.
	busy := t.TempDir()
	_ = os.WriteFile(filepath.Join(busy, "x"), []byte("x"), 0o644)
	var so, se bytes.Buffer
	if code := runDecrypt([]string{nbDir, "--out", busy}, strings.NewReader(cliPW), noEnv, &so, &se); code == 0 || !strings.Contains(se.String(), "not empty") {
		t.Fatalf("%d %q", code, se.String())
	}

	// A corrupt file is named, relative to the notebook, with no absolute path.
	p := filepath.Join(nbDir, notebooks.VaultDir, "a.md")
	b, _ := os.ReadFile(p)
	b[len(b)-1] ^= 1
	_ = os.WriteFile(p, b, 0o644)
	se.Reset()
	out := filepath.Join(t.TempDir(), "o")
	if code := runDecrypt([]string{nbDir, "--out", out}, strings.NewReader(cliPW), noEnv, &so, &se); code == 0 ||
		!strings.Contains(se.String(), "vault/a.md") || strings.Contains(se.String(), nbDir) {
		t.Fatalf("%d %q", code, se.String())
	}
	if _, err := os.Stat(filepath.Join(out, "vault", "a.md")); err == nil {
		t.Fatal("partial plaintext left behind")
	}
}

func TestDecryptCLI_flagsAfterDirectoryAndExtraArgs(t *testing.T) {
	nbDir := encryptedNotebook(t)
	noEnv := func(string) string { return "" }
	var so, se bytes.Buffer
	// directory given after the flags
	out := filepath.Join(t.TempDir(), "o")
	if code := runDecrypt([]string{"--out", out, nbDir}, strings.NewReader(cliPW), noEnv, &so, &se); code != 0 {
		t.Fatalf("dir after flags: %d %s", code, se.String())
	}
	// two positional arguments
	if code := runDecrypt([]string{nbDir, "--out", out, "extra"}, strings.NewReader(cliPW), noEnv, &so, &se); code != 2 {
		t.Fatalf("extra arg: %d", code)
	}
}

func TestDecryptCLI_invalidEncryptionTable(t *testing.T) {
	data := t.TempDir()
	reg, _ := notebooks.Open(data)
	nb, _ := reg.Create("bad", "Bad")
	e := &notebooks.Encryption{Enabled: true, Salt: "!!", Check: "!!"}
	if _, err := reg.SetEncryption("bad", e); err != nil {
		t.Fatal(err)
	}
	var so, se bytes.Buffer
	code := runDecrypt([]string{nb.Layout.Root(), "--out", filepath.Join(t.TempDir(), "o")}, strings.NewReader(cliPW), func(string) string { return "" }, &so, &se)
	if code == 0 || !strings.Contains(se.String(), "invalid") {
		t.Fatalf("%d %q", code, se.String())
	}
}
