package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/vault"
)

// Why a drill check failed. These are the only failure details a report
// carries: reasons are codes, never text from git, SQLite or the notes.
const (
	ReasonFileMissing        = "file_missing"
	ReasonManifestIncomplete = "manifest_incomplete"
	ReasonHashMismatch       = "hash_mismatch"
	ReasonNeedsKey           = "needs_key"
	ReasonDecryptFailed      = "decrypt_failed"
	ReasonBundleInvalid      = "bundle_invalid"
	ReasonCloneFailed        = "clone_failed"
	ReasonFsckFailed         = "fsck_failed"
	ReasonNamesUnrecoverable = "names_unrecoverable"
	ReasonStateInvalid       = "state_invalid"
	// ReasonSignatureMismatch: the manifest's HMAC does not verify. It
	// covers a changed manifest, a changed HMAC and a wrong key alike, and
	// says no more than that.
	ReasonSignatureMismatch = "signature_mismatch"
	// ReasonSignatureMissing: a signing key is configured but the manifest
	// carries no signature. Stripping the HMAC would otherwise turn a forged
	// manifest into an "unauthenticated" pass, so with a key it fails.
	ReasonSignatureMissing = "signature_missing"
)

// Check is one step of a drill.
type Check struct {
	Name   string
	Pass   bool
	Reason string // empty when the check passed
	Millis int64
}

// Report is the outcome of a drill: counts and timings only, so it can be
// printed and logged without revealing note names, content paths or keys.
type Report struct {
	Checks []Check
	Auth   string // signed, unauthenticated, unverified or mismatch (see Auth constants)
	Source string // which copy was checked: SourceLocal or SourceOffsite
	Backup string // the manifest file of an offsite backup that was drilled
	Files  int    // files in the restored vault
	Names  int    // note names recovered from an encrypted vault
	Millis int64
}

// OK reports whether every check passed.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if !c.Pass {
			return false
		}
	}
	return len(r.Checks) > 0
}

// DrillOptions describe one drill.
type DrillOptions struct {
	Dir      string       // directory holding the backup files
	Manifest Manifest     // what the backup claims to contain
	Key      *crypt.Key   // for sealed backups of encrypted notebooks; may be nil
	Signer   *Signer      // verifies a signed manifest; may be nil (none configured)
	Log      *slog.Logger // defaults to slog.Default()
}

type drill struct {
	ctx    context.Context
	opts   DrillOptions
	tmp    string
	log    *slog.Logger
	report Report
}

// Drill restores a backup into a new temporary directory and checks it:
// the manifest hashes, the git bundle (verify, clone, fsck), the state
// snapshot (SQLite integrity check) and, for an encrypted notebook, the
// decryption and the recovery of its note names. The source files are only
// read; the working copies live in the temporary directory, which is removed
// on every path. A failed check is recorded in the report, not returned as
// an error, so one damaged file does not hide another; the error is for
// problems that stop the drill itself (no temp directory, cancellation).
func Drill(ctx context.Context, opts DrillOptions) (Report, error) {
	start := time.Now()
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	tmp, err := os.MkdirTemp("", "noteroot-drill-")
	if err != nil {
		return Report{}, fmt.Errorf("restore drill: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	d := &drill{ctx: ctx, opts: opts, tmp: tmp, log: log, report: Report{Source: SourceLocal}}
	log.DebugContext(ctx, "restore drill started", "sealed", opts.Key != nil)

	if ok, err := d.signature(); !ok || err != nil {
		return d.report, err
	}
	if err := d.bundle(); err != nil {
		return d.report, err
	}
	if err := d.state(); err != nil {
		return d.report, err
	}
	d.report.Millis = time.Since(start).Milliseconds()
	log.InfoContext(ctx, "restore drill finished",
		"ok", d.report.OK(), "auth", d.report.Auth, "checks", len(d.report.Checks),
		"files", d.report.Files, "names", d.report.Names, "duration_ms", d.report.Millis)
	return d.report, nil
}

// step runs one check and records it. It stops the drill (error) when the
// context is done.
func (d *drill) step(name string, fn func() string) (bool, error) {
	if err := d.ctx.Err(); err != nil {
		return false, fmt.Errorf("restore drill: %w", err)
	}
	t := time.Now()
	reason := fn()
	c := Check{Name: name, Pass: reason == "", Reason: reason, Millis: time.Since(t).Milliseconds()}
	d.report.Checks = append(d.report.Checks, c)
	if c.Pass {
		d.log.DebugContext(d.ctx, "restore drill check passed", "check", name, "duration_ms", c.Millis)
	} else {
		d.log.WarnContext(d.ctx, "restore drill check failed", "check", name, "reason", reason, "duration_ms", c.Millis)
	}
	return c.Pass, nil
}

// signature authenticates the manifest before anything it says is trusted.
// With no key configured an unsigned manifest and a signed one are reported
// in Report.Auth and the drill carries on. With a key configured a manifest
// without a signature fails too (an attacker could strip it), and so does a
// signature that does not verify: the hashes it would check the files
// against can no longer be believed.
func (d *drill) signature() (bool, error) {
	d.report.Auth = d.opts.Signer.Verify(d.opts.Manifest)
	switch d.report.Auth {
	case AuthUnauthenticated:
		if d.opts.Signer.Configured() {
			return d.step("manifest-signature", func() string { return ReasonSignatureMissing })
		}
		d.log.DebugContext(d.ctx, "restore drill manifest is unsigned")
	case AuthUnverified:
		d.log.WarnContext(d.ctx, "restore drill cannot verify a signed manifest: no backup signing key configured")
	case AuthMismatch, AuthSigned:
		return d.step("manifest-signature", func() string {
			if d.report.Auth == AuthMismatch {
				return ReasonSignatureMismatch
			}
			return ""
		})
	}
	return true, nil
}

// fetch runs the file, hash and decrypt checks for one backup file and
// returns the path of its working copy in the temporary directory.
func (d *drill) fetch(kind, name, sha string) (string, bool, error) {
	var src string
	if ok, err := d.step(kind+"-file", func() string {
		if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
			return ReasonManifestIncomplete
		}
		src = filepath.Join(d.opts.Dir, name)
		if fi, err := os.Stat(src); err != nil || !fi.Mode().IsRegular() {
			return ReasonFileMissing
		}
		return ""
	}); !ok || err != nil {
		return "", false, err
	}
	// Hash the working copy, not the source: what is checked is what is
	// used, so the file cannot change between the check and the use.
	work := filepath.Join(d.tmp, kind+".copy")
	var copyErr error
	if ok, err := d.step(kind+"-hash", func() string {
		if sha == "" {
			return ReasonManifestIncomplete
		}
		if copyErr = copyFile(src, work); copyErr != nil {
			return ReasonFileMissing
		}
		got, err := sha256File(work)
		if err != nil {
			return ReasonFileMissing
		}
		if got != sha {
			return ReasonHashMismatch
		}
		return ""
	}); !ok || err != nil {
		if err == nil && copyErr != nil && !os.IsNotExist(copyErr) && !errors.Is(copyErr, os.ErrPermission) {
			err = fmt.Errorf("restore drill: copy: %w", copyErr)
		}
		return "", false, err
	}
	head := make([]byte, 16)
	f, err := os.Open(work)
	if err != nil {
		return "", false, fmt.Errorf("restore drill: %w", err)
	}
	n, _ := io.ReadFull(f, head)
	_ = f.Close()
	if crypt.IsEncrypted(head[:n]) {
		ok, err := d.step(kind+"-decrypt", func() string {
			if d.opts.Key == nil {
				return ReasonNeedsKey
			}
			if _, err := crypt.ConvertFile(work, *d.opts.Key, false); err != nil {
				return ReasonDecryptFailed
			}
			return ""
		})
		if !ok || err != nil {
			return "", false, err
		}
	}
	return work, true, nil
}

func (d *drill) bundle() error {
	work, ok, err := d.fetch("bundle", d.opts.Manifest.BundlePath, d.opts.Manifest.BundleSHA)
	if !ok || err != nil {
		return err
	}
	repo := filepath.Join(d.tmp, "verify")
	if ok, err := d.step("bundle-verify", func() string {
		if gitRun(d.ctx, "", "init", "-q", repo) != nil || gitRun(d.ctx, repo, "bundle", "verify", work) != nil {
			return ReasonBundleInvalid
		}
		return ""
	}); !ok || err != nil {
		return err
	}
	clone := filepath.Join(d.tmp, "clone")
	if ok, err := d.step("clone", func() string {
		if gitRun(d.ctx, "", "clone", "-q", work, clone) != nil {
			return ReasonCloneFailed
		}
		return ""
	}); !ok || err != nil {
		return err
	}
	if ok, err := d.step("fsck", func() string {
		if gitRun(d.ctx, clone, "fsck", "--full", "--no-progress") != nil {
			return ReasonFsckFailed
		}
		return ""
	}); !ok || err != nil {
		return err
	}
	d.report.Files = countTracked(d.ctx, clone)
	if !vault.IsOpaque(clone) {
		return nil
	}
	// An encrypted notebook keeps its note names in a sealed manifest;
	// a restore that cannot read it has lost every name.
	_, err = d.step("names", func() string {
		if d.opts.Key == nil {
			return ReasonNeedsKey
		}
		idx, err := vault.OpenNames(clone, *d.opts.Key)
		if err != nil {
			return ReasonNamesUnrecoverable
		}
		d.report.Names = len(idx.List())
		return ""
	})
	return err
}

func (d *drill) state() error {
	work, ok, err := d.fetch("state", d.opts.Manifest.StatePath, d.opts.Manifest.StateSHA)
	if !ok || err != nil {
		return err
	}
	_, err = d.step("state-integrity", func() string {
		db, err := sql.Open("sqlite", "file:"+work+"?mode=ro")
		if err != nil {
			return ReasonStateInvalid
		}
		defer func() { _ = db.Close() }()
		var res string
		if err := db.QueryRowContext(d.ctx, `PRAGMA integrity_check`).Scan(&res); err != nil || res != "ok" {
			return ReasonStateInvalid
		}
		return ""
	})
	return err
}

// gitRun runs git without ever surfacing its output: it can name files.
func gitRun(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return cmd.Run()
}

func countTracked(ctx context.Context, clone string) int {
	cmd := exec.CommandContext(ctx, "git", "ls-files", "-z")
	cmd.Dir = clone
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	n := 0
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			n++
		}
	}
	return n
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
