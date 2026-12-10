package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"noteroot/internal/backup"
	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
)

func gitInVault(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// takeBackup backs up the notebook at nbDir and saves its manifest, sealing
// it with key when one is given.
func takeBackup(t *testing.T, nbDir string, key *crypt.Key) string {
	t.Helper()
	l := notebooks.NewLayout(nbDir)
	gitInVault(t, l.Vault())
	_ = os.MkdirAll(filepath.Dir(l.StateDB()), 0o755)
	db, err := sql.Open("sqlite", "file:"+l.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE kv (k TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	m, err := backup.Create(context.Background(), l.Vault(), l.StateDB(), l.Backups())
	if err != nil || len(m.Errors) != 0 {
		t.Fatalf("create: %v %v", err, m.Errors)
	}
	if key != nil {
		if err := backup.Seal(&m, l.Backups(), *key); err != nil {
			t.Fatal(err)
		}
	}
	p, err := backup.SaveManifest(l.Backups(), m)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func plainNotebook(t *testing.T) string {
	t.Helper()
	reg, _ := notebooks.Open(t.TempDir())
	nb, err := reg.Create("work", "Work")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nb.Layout.Vault(), "SECRET-NAME.md"), []byte("hello TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	return nb.Layout.Root()
}

func runDrillCLI(args []string, stdin string, env map[string]string) (int, string, string) {
	var so, se bytes.Buffer
	code := runBackupDrill(args, strings.NewReader(stdin), func(k string) string { return env[k] }, &so, &se)
	return code, so.String(), se.String()
}

func TestBackupDrillCLI_validPlainBackupExitsZeroAndPrintsCountsOnly(t *testing.T) {
	nbDir := plainNotebook(t)
	takeBackup(t, nbDir, nil)
	code, so, se := runDrillCLI([]string{nbDir}, "", nil)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, so, se)
	}
	for _, want := range []string{"bundle-verify", "fsck", "state-integrity", "pass", "restore drill passed", "files"} {
		if !strings.Contains(so, want) {
			t.Errorf("stdout lacks %q:\n%s", want, so)
		}
	}
	for _, leak := range []string{"SECRET-NAME", "TOP-SECRET", nbDir} {
		if strings.Contains(so+se, leak) {
			t.Errorf("output leaks %q:\n%s%s", leak, so, se)
		}
	}
}

func TestBackupDrillCLI_damageExitsOneWithADistinctReason(t *testing.T) {
	for name, tc := range map[string]struct {
		damage func(t *testing.T, mp string)
		reason string
	}{
		"missing bundle": {func(t *testing.T, mp string) {
			m, _ := backup.LoadManifest(mp)
			_ = os.Remove(filepath.Join(filepath.Dir(mp), m.BundlePath))
		}, "file_missing"},
		"changed state": {func(t *testing.T, mp string) {
			m, _ := backup.LoadManifest(mp)
			f, _ := os.OpenFile(filepath.Join(filepath.Dir(mp), m.StatePath), os.O_APPEND|os.O_WRONLY, 0)
			_, _ = f.Write([]byte{1})
			_ = f.Close()
		}, "hash_mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			nbDir := plainNotebook(t)
			mp := takeBackup(t, nbDir, nil)
			tc.damage(t, mp)
			code, so, _ := runDrillCLI([]string{nbDir}, "", nil)
			if code != 1 || !strings.Contains(so, tc.reason) || !strings.Contains(so, "restore drill FAILED") {
				t.Fatalf("exit %d:\n%s", code, so)
			}
		})
	}
}

func TestBackupDrillCLI_explicitManifestAndUsageErrors(t *testing.T) {
	nbDir := plainNotebook(t)
	mp := takeBackup(t, nbDir, nil)
	if code, _, se := runDrillCLI([]string{nbDir, "--manifest", filepath.Base(mp)}, "", nil); code != 0 {
		t.Fatalf("by name: %d %s", code, se)
	}
	if code, _, se := runDrillCLI([]string{nbDir, "--manifest", mp}, "", nil); code != 0 {
		t.Fatalf("by path: %d %s", code, se)
	}
	for name, args := range map[string][]string{
		"no arguments":     {},
		"unknown flag":     {nbDir, "--nope"},
		"stray argument":   {nbDir, "extra"},
		"missing manifest": {nbDir, "--manifest", "nope-manifest.json"},
		"not a notebook":   {t.TempDir()},
	} {
		code, _, se := runDrillCLI(args, "", nil)
		if code == 0 || se == "" {
			t.Errorf("%s: exit %d, stderr %q", name, code, se)
		}
	}
	if code, _, _ := runDrillCLI(nil, "", nil); code != 2 {
		t.Errorf("usage exit = %d, want 2", code)
	}
}

func TestBackupDrillCLI_encryptedNotebookNeedsThePasswordAndNeverPrintsIt(t *testing.T) {
	nbDir := encryptedNotebook(t)
	l := notebooks.NewLayout(nbDir)
	var m notebooks.Manifest
	if _, err := toml.DecodeFile(l.Manifest(), &m); err != nil {
		t.Fatal(err)
	}
	params, _ := m.Encryption.Params()
	key, err := params.Unlock([]byte(cliPW))
	if err != nil {
		t.Fatal(err)
	}
	takeBackup(t, nbDir, &key)

	if code, so, se := runDrillCLI([]string{nbDir}, cliPW+"\n", nil); code != 0 || !strings.Contains(so, "bundle-decrypt") {
		t.Fatalf("stdin password: %d\n%s\n%s", code, so, se)
	}
	if code, _, se := runDrillCLI([]string{nbDir}, "", map[string]string{"NOTEROOT_ENCRYPTION_PASSWORD": cliPW}); code != 0 {
		t.Fatalf("env password: %d %s", code, se)
	}
	pf := filepath.Join(t.TempDir(), "pw")
	_ = os.WriteFile(pf, []byte(cliPW+"\n"), 0o600)
	if code, _, se := runDrillCLI([]string{nbDir, "--password-file", pf}, "", nil); code != 0 {
		t.Fatalf("file password: %d %s", code, se)
	}

	code, so, se := runDrillCLI([]string{nbDir}, "not the password\n", nil)
	if code != 1 || !strings.Contains(se, "wrong password") {
		t.Fatalf("wrong password: %d %s", code, se)
	}
	if strings.Contains(so+se, cliPW) || strings.Contains(so+se, "not the password") {
		t.Fatal("a password was echoed")
	}
	if code, _, se := runDrillCLI([]string{nbDir}, "", nil); code != 1 || !strings.Contains(se, "no password") {
		t.Fatalf("no password: %d %s", code, se)
	}
}

func TestBackupDrillCLI_unreadableManifestAndBrokenNotebookSettings(t *testing.T) {
	nbDir := plainNotebook(t)
	l := notebooks.NewLayout(nbDir)
	_ = os.MkdirAll(l.Backups(), 0o755)
	bad := filepath.Join(l.Backups(), "20260101T000000Z-manifest.json")
	_ = os.WriteFile(bad, []byte("{broken"), 0o600)
	if code, _, se := runDrillCLI([]string{nbDir}, "", nil); code != 1 || !strings.Contains(se, "cannot read the backup manifest") {
		t.Fatalf("%d %s", code, se)
	}
	enc := encryptedNotebook(t)
	el := notebooks.NewLayout(enc)
	var m notebooks.Manifest
	if _, err := toml.DecodeFile(el.Manifest(), &m); err != nil {
		t.Fatal(err)
	}
	m.Encryption.Salt = "!!not base64!!"
	f, _ := os.Create(el.Manifest())
	_ = toml.NewEncoder(f).Encode(m)
	_ = f.Close()
	_ = os.MkdirAll(el.Backups(), 0o755)
	_ = os.WriteFile(filepath.Join(el.Backups(), "20260101T000000Z-manifest.json"), []byte("{}"), 0o600)
	if code, _, se := runDrillCLI([]string{enc}, cliPW+"\n", nil); code != 1 || !strings.Contains(se, "encryption settings are invalid") {
		t.Fatalf("%d %s", code, se)
	}
}
