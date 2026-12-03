package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
)

const cliPW = "correct horse battery"

// encryptedNotebook builds a notebook directory with one encrypted note.
func encryptedNotebook(t *testing.T) string {
	t.Helper()
	data := t.TempDir()
	reg, _ := notebooks.Open(data)
	nb, err := reg.Create("work", "Work")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := crypt.NewParams()
	p.Time, p.MemoryKiB, p.Threads = 1, 8, 1
	k, p, _ := crypt.Setup([]byte(cliPW), p)
	ct, _ := crypt.Seal(k, []byte("hello TOP-SECRET"))
	if err := os.WriteFile(filepath.Join(nb.Layout.Vault(), "a.md"), ct, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SetEncryption("work", notebooks.NewEncryption(p)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	return nb.Layout.Root()
}

func TestDecryptCLI_passwordFromStdin(t *testing.T) {
	nbDir := encryptedNotebook(t)
	out := filepath.Join(t.TempDir(), "plain")
	var so, se bytes.Buffer
	code := runDecrypt([]string{nbDir, "--out", out}, strings.NewReader(cliPW+"\n"), func(string) string { return "" }, &so, &se)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	got, err := os.ReadFile(filepath.Join(out, "vault", "a.md"))
	if err != nil || string(got) != "hello TOP-SECRET" {
		t.Fatalf("%q %v", got, err)
	}
	if !strings.Contains(so.String(), "1 file") {
		t.Fatalf("stdout: %q", so.String())
	}
	if strings.Contains(so.String()+se.String(), cliPW) {
		t.Fatal("password echoed")
	}
}

func TestDecryptCLI_passwordSources(t *testing.T) {
	nbDir := encryptedNotebook(t)
	// env var
	out := filepath.Join(t.TempDir(), "o1")
	env := func(k string) string {
		if k == "NOTEROOT_ENCRYPTION_PASSWORD" {
			return cliPW
		}
		return ""
	}
	var so, se bytes.Buffer
	if code := runDecrypt([]string{nbDir, "--out", out}, strings.NewReader(""), env, &so, &se); code != 0 {
		t.Fatalf("env: %d %s", code, se.String())
	}
	// password file
	pf := filepath.Join(t.TempDir(), "pw")
	_ = os.WriteFile(pf, []byte(cliPW+"\n"), 0o600)
	out2 := filepath.Join(t.TempDir(), "o2")
	if code := runDecrypt([]string{nbDir, "--out", out2, "--password-file", pf}, strings.NewReader(""), func(string) string { return "" }, &so, &se); code != 0 {
		t.Fatalf("file: %d %s", code, se.String())
	}
}

func TestDecryptCLI_failures(t *testing.T) {
	nbDir := encryptedNotebook(t)
	noEnv := func(string) string { return "" }
	for name, tc := range map[string]struct {
		args  []string
		stdin string
		want  string
	}{
		"no args":         {nil, "", "usage"},
		"no out":          {[]string{nbDir}, cliPW, "--out"},
		"wrong password":  {[]string{nbDir, "--out", filepath.Join(t.TempDir(), "x")}, "wrong password!\n", "wrong password"},
		"empty password":  {[]string{nbDir, "--out", filepath.Join(t.TempDir(), "x")}, "\n", "password"},
		"not a notebook":  {[]string{t.TempDir(), "--out", filepath.Join(t.TempDir(), "x")}, cliPW, "notebook.toml"},
		"unknown flag":    {[]string{nbDir, "--bogus"}, "", "usage"},
		"missing pw file": {[]string{nbDir, "--out", filepath.Join(t.TempDir(), "x"), "--password-file", "/nonexistent/pw"}, "", "password file"},
	} {
		var so, se bytes.Buffer
		code := runDecrypt(tc.args, strings.NewReader(tc.stdin), noEnv, &so, &se)
		if code == 0 || !strings.Contains(strings.ToLower(se.String()), strings.ToLower(tc.want)) {
			t.Errorf("%s: exit %d stderr %q", name, code, se.String())
		}
		if strings.Contains(se.String()+so.String(), "wrong password!") {
			t.Errorf("%s: password echoed", name)
		}
	}
}

func TestDecryptCLI_plainNotebook(t *testing.T) {
	data := t.TempDir()
	reg, _ := notebooks.Open(data)
	nb, _ := reg.Create("plain", "Plain")
	var so, se bytes.Buffer
	code := runDecrypt([]string{nb.Layout.Root(), "--out", filepath.Join(t.TempDir(), "o")}, strings.NewReader(cliPW), func(string) string { return "" }, &so, &se)
	if code == 0 || !strings.Contains(se.String(), "not encrypted") {
		t.Fatalf("%d %s", code, se.String())
	}
}

func TestMain_decryptSubcommandIsDispatched(t *testing.T) {
	if os.Getenv("NOTEROOT_TEST_DECRYPT") == "1" {
		os.Args = []string{"noteroot", "decrypt"}
		main()
		return
	}
	// Covered via runDecrypt; here only check dispatch exits non-zero with usage.
	cmd := newSelfCmd(t, "NOTEROOT_TEST_DECRYPT=1", "-test.run=^TestMain_decryptSubcommandIsDispatched$")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "usage") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func newSelfCmd(t *testing.T, env string, args ...string) *exec.Cmd {
	t.Helper()
	c := exec.Command(os.Args[0], args...)
	c.Env = append(os.Environ(), env)
	return c
}
