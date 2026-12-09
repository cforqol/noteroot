package notebooks

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"noteroot/internal/backup"
	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
	"noteroot/internal/resources"
	"noteroot/internal/state"
	"noteroot/internal/vault"
)

// Progress is reported after each file a conversion visits.
type Progress struct {
	Done  int
	Total int
	// Paused is set while the run waits for the object store to come back;
	// the next report without it means the run resumed.
	Paused bool
}

// ConvertResult summarises a conversion run.
type ConvertResult struct {
	Total   int // files visited
	Changed int // files actually rewritten
}

// ConvertError names the file (relative to the notebook root, never its
// contents) a conversion stopped at.
type ConvertError struct {
	Path string
	Err  error
}

func (e *ConvertError) Error() string { return fmt.Sprintf("convert %s: %v", e.Path, e.Err) }
func (e *ConvertError) Unwrap() error { return e.Err }

// flushEvery is how many converted notes share one manifest save.
const flushEvery = 64

type convUnit struct {
	display string
	run     func(encrypt bool) (bool, error)
}

// conversionUnits lists every file a conversion rewrites: vault notes,
// trashed notes and resource blobs. The notebook's key must already be
// unlocked in the keyring. Blobs on a remote (S3) store are not local
// files and are out of scope.
func conversionUnits(ctx context.Context, l Layout, encrypt bool, signer *backup.Signer, remote *vault.Remote) ([]convUnit, error) {
	var units []convUnit
	// state.db first: its sealed paths are looked up in both forms until
	// the pass reaches them, so no content lock is missed meanwhile.
	if _, err := os.Stat(l.StateDB()); err == nil {
		units = append(units, convUnit{"state.db", func(enc bool) (bool, error) {
			ctx := context.Background()
			db, _, err := state.OpenFor(ctx, l.StateDB(), l.Vault())
			if err != nil {
				return false, err
			}
			defer func() { _ = db.Close() }()
			n, err := db.ConvertNames(ctx, enc)
			return n > 0, err
		}})
	}
	// The folder preferences name folders: sealed with the notebook key.
	if _, err := os.Stat(l.FolderPrefs()); err == nil {
		units = append(units, convUnit{"folder-prefs", func(enc bool) (bool, error) {
			k, err := crypt.Keys.Lookup(l.Vault()).Require()
			if err != nil {
				return false, err
			}
			defer k.Zero()
			return crypt.ConvertFile(l.FolderPrefs(), k, enc)
		}})
	}
	// The collections name and query the notebook's content: sealed too.
	if _, err := os.Stat(l.Collections()); err == nil {
		units = append(units, convUnit{"collections", func(enc bool) (bool, error) {
			k, err := crypt.Keys.Lookup(l.Vault()).Require()
			if err != nil {
				return false, err
			}
			defer k.Zero()
			return crypt.ConvertFile(l.Collections(), k, enc)
		}})
	}
	v := vault.Open(l.Vault()).WithRemote(ctx, remote)
	// Notes. Encrypting moves each plain-named note to an opaque id; a
	// decrypt moves the indexed notes back to their names. Both batch the
	// manifest save, and the last unit finishes the run. A plain-named file
	// the opaque layout does not own (a note an older version encrypted in
	// place) is converted in place when decrypting.
	var oc *vault.OpaqueConverter
	if vault.IsOpaque(l.Vault()) {
		var err error
		if oc, err = v.NewOpaqueConverter(); err != nil {
			return nil, err
		}
	}
	files, err := v.ConvertFiles()
	if err != nil {
		return nil, err
	}
	pending := 0
	flush := func(force bool) error {
		pending++
		if oc != nil && (force || pending%flushEvery == 0) {
			return oc.Flush()
		}
		return nil
	}
	for _, rel := range files {
		rel := rel
		units = append(units, convUnit{"vault/" + rel, func(enc bool) (bool, error) {
			if oc == nil {
				return v.Convert(rel, enc)
			}
			if !enc {
				return v.Convert(rel, false)
			}
			changed, err := oc.Encrypt(rel)
			if err != nil {
				return false, err
			}
			return changed, flush(false)
		}})
	}
	if oc != nil && !encrypt {
		idx, err := v.AllFiles()
		if err != nil {
			return nil, err
		}
		plain := map[string]bool{}
		for _, rel := range files {
			plain[rel] = true
		}
		seen := map[string]bool{}
		for _, rel := range idx {
			rel := rel
			if seen[rel] || (plain[rel] && !oc.Owns(rel)) {
				continue // listed twice, or a plain file the index does not own
			}
			seen[rel] = true
			// A note both indexed and plain is a decrypt a killed run did not
			// finish: the sealed copy is still the source, so it is run again.
			decrypted, changed := false, false
			units = append(units, convUnit{"vault/" + rel, func(bool) (bool, error) {
				// A retry after a failed flush must not decrypt twice: the index
				// entry is gone by then.
				if !decrypted {
					var err error
					if changed, err = oc.Decrypt(rel); err != nil {
						return false, err
					}
					decrypted = true
				}
				return changed, flush(false)
			}})
		}
	}
	tr := vault.OpenTrash(v, l.Trash())
	names, err := tr.ConvertNames()
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		n := n
		units = append(units, convUnit{"trash/" + n, func(enc bool) (bool, error) {
			if enc && oc != nil {
				return tr.EncryptEntry(n)
			}
			if !enc && oc != nil {
				if changed, err := tr.DecryptEntry(n); err != nil || changed {
					return changed, err
				}
			}
			return tr.Convert(n, enc)
		}})
	}
	if oc != nil {
		units = append(units, convUnit{"vault layout", func(enc bool) (bool, error) {
			_ = flush(true)
			return false, oc.Finish(enc)
		}})
	}
	// Backups hold the vault's whole git history and a state.db copy.
	if ents, err := os.ReadDir(l.Backups()); err == nil {
		for _, e := range ents {
			// A manifest names backup files and their hashes, nothing else:
			// it stays readable so a restore drill can check the backup.
			if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") || backup.IsManifestFile(e.Name()) {
				continue
			}
			name := e.Name()
			p := filepath.Join(l.Backups(), name)
			units = append(units, convUnit{"backups/" + name, func(enc bool) (bool, error) {
				k, err := crypt.Keys.Lookup(l.Vault()).Require()
				if err != nil {
					return false, err
				}
				defer k.Zero()
				changed, err := crypt.ConvertFile(p, k, enc)
				if err != nil || !changed {
					return changed, err
				}
				// The file changed on disk: its recorded hash follows.
				return true, backup.RefreshManifestFor(l.Backups(), name, signer)
			}})
		}
	}
	if _, err := os.Stat(l.Resources()); err == nil {
		st, err := resources.NewLocalStore(l.Resources())
		if err != nil {
			return nil, err
		}
		shas, err := st.ConvertSHAs()
		if err != nil {
			return nil, err
		}
		for _, sha := range shas {
			sha := sha
			units = append(units, convUnit{"resources/" + sha[:2] + "/" + sha, func(enc bool) (bool, error) { return st.Convert(sha, enc) }})
		}
	}
	return units, nil
}

// ConvertNotebook encrypts (or, with encrypt=false, decrypts) every file
// of a notebook in place. It is idempotent per file, so a run that was
// cancelled or crashed is resumed by simply running it again; in between,
// the notebook stays fully readable because readers accept either form.
func ConvertNotebook(ctx context.Context, l Layout, encrypt bool, onProgress func(Progress)) (ConvertResult, error) {
	return ConvertNotebookSigned(ctx, l, encrypt, nil, onProgress)
}

// ConvertNotebookSigned is ConvertNotebook for a server with a backup
// signing key: a conversion rewrites backup files, so the signed backup
// manifests that name them are signed again with signer. With a nil signer
// (or another key) those signatures are dropped, not left to fail.
func ConvertNotebookSigned(ctx context.Context, l Layout, encrypt bool, signer *backup.Signer, onProgress func(Progress)) (ConvertResult, error) {
	return ConvertNotebookWith(ctx, l, encrypt, ConvertOptions{Signer: signer}, onProgress)
}

// ConvertOptions are the optional parts of a conversion run.
type ConvertOptions struct {
	// Signer signs the backup manifests again (see ConvertNotebookSigned).
	Signer *backup.Signer
	// Remote, when set, makes the conversion keep the object store in step:
	// every converted note is put under its new key before the local file
	// changes, and the replaced keys go after (#276).
	Remote *vault.Remote
	// Wait pauses between attempts while the store is away; attempt counts
	// from 1. It returns the context's error to stop the run. Nil waits with
	// an increasing delay of at most 30 seconds.
	Wait func(ctx context.Context, attempt int) error
	// Notebook names the notebook in the pause logs (a slug, never a path).
	Notebook string
	// MaxTimeouts is how many timeouts in a row one unit may see before the
	// run stops with that error (a store that accepts but never answers in
	// time must not hold the notebook for ever); <= 0 means 10. An outage
	// (unavailable) has no ceiling: it ends with the store or the server.
	MaxTimeouts int
}

// storeAway reports a failure that waiting can cure: the store is
// unreachable or slow. A refusal (access denied, bad key) is not one.
func storeAway(err error) bool {
	return errors.Is(err, objstore.ErrUnavailable) || errors.Is(err, objstore.ErrTimeout)
}

// defaultWait sleeps 1, 2, 4 ... 30 seconds, or until ctx ends.
func defaultWait(ctx context.Context, attempt int) error {
	d := time.Second << min(attempt-1, 5)
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ConvertNotebookWith is ConvertNotebook with options. With a Remote, a
// unit that fails because the store is away is retried after a pause, with
// progress reported as paused, until it works or ctx ends; every unit is
// idempotent, so a retry never loses or duplicates a note.
func ConvertNotebookWith(ctx context.Context, l Layout, encrypt bool, opts ConvertOptions, onProgress func(Progress)) (ConvertResult, error) {
	signer := opts.Signer
	if st := crypt.Keys.Lookup(l.Vault()); st.Key == nil {
		return ConvertResult{}, crypt.ErrLocked
	}
	if encrypt {
		// Encrypted notebooks use the opaque layout (ADR 0006): names and
		// tree are not on disk. Switching it on is idempotent.
		if err := vault.InitOpaque(l.Vault()); err != nil {
			return ConvertResult{}, err
		}
	}
	if opts.Remote != nil {
		// A note that only the store holds must be in the cache before the
		// run lists what to convert, or its object would stay as it was.
		warm := convUnit{"storage cache", func(bool) (bool, error) {
			v := vault.Open(l.Vault()).WithRemote(ctx, opts.Remote)
			if err := v.WarmFromRemote(); err != nil {
				return false, err
			}
			return false, vault.OpenTrash(v, l.Trash()).WarmFromRemote()
		}}
		if _, err := runUnit(ctx, warm, encrypt, opts, 0, 0, onProgress); err != nil {
			if cerr := ctx.Err(); cerr != nil && errors.Is(err, cerr) {
				return ConvertResult{}, cerr
			}
			return ConvertResult{}, &ConvertError{Path: warm.display, Err: err}
		}
	}
	units, err := conversionUnits(ctx, l, encrypt, signer, opts.Remote)
	if err != nil {
		return ConvertResult{}, err
	}
	res := ConvertResult{Total: len(units)}
	done := 0
	for _, u := range units {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		changed, err := runUnit(ctx, u, encrypt, opts, done, len(units), onProgress)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil && errors.Is(err, cerr) {
				return res, cerr
			}
			return res, &ConvertError{Path: u.display, Err: err}
		}
		done++
		if changed {
			res.Changed++
		}
		if onProgress != nil {
			onProgress(Progress{Done: done, Total: len(units)})
		}
	}
	return res, nil
}

// runUnit runs one unit; with a store it waits out an outage and tries again.
func runUnit(ctx context.Context, u convUnit, encrypt bool, opts ConvertOptions, done, total int, onProgress func(Progress)) (bool, error) {
	wait := opts.Wait
	if wait == nil {
		wait = defaultWait
	}
	maxTimeouts := opts.MaxTimeouts
	if maxTimeouts <= 0 {
		maxTimeouts = 10
	}
	dir := "decrypt"
	if encrypt {
		dir = "encrypt"
	}
	var since time.Time
	timeouts := 0
	for attempt := 1; ; attempt++ {
		changed, err := u.run(encrypt)
		if err == nil || opts.Remote == nil || !storeAway(err) {
			if !since.IsZero() {
				logPause(slog.LevelInfo, "conversion resumed", opts.Notebook, dir, "attempts", attempt-1, "paused_ms", time.Since(since).Milliseconds())
			}
			return changed, err
		}
		if errors.Is(err, objstore.ErrTimeout) {
			timeouts++
		} else {
			timeouts = 0
		}
		if timeouts >= maxTimeouts {
			logPause(slog.LevelError, "conversion stopped: the object store keeps timing out", opts.Notebook, dir, "attempts", attempt)
			return false, err
		}
		if since.IsZero() {
			since = time.Now()
			if onProgress != nil {
				onProgress(Progress{Done: done, Total: total, Paused: true})
			}
		}
		logPause(slog.LevelWarn, "conversion paused: the object store is away", opts.Notebook, dir, "attempt", attempt, "reason", pauseReason(err))
		if werr := wait(ctx, attempt); werr != nil {
			logPause(slog.LevelInfo, "conversion stopped while paused", opts.Notebook, dir, "paused_ms", time.Since(since).Milliseconds())
			return false, werr
		}
		if cerr := ctx.Err(); cerr != nil {
			logPause(slog.LevelInfo, "conversion stopped while paused", opts.Notebook, dir, "paused_ms", time.Since(since).Milliseconds())
			return false, cerr
		}
	}
}

// logPause logs a pause event through the package logger: the notebook slug,
// the direction and counts, never a path, a key or the store's own text.
func logPause(level slog.Level, msg, notebook, dir string, attrs ...any) {
	if lg := pkgLog.Load(); lg != nil {
		lg.Log(context.Background(), level, msg, append([]any{"notebook", notebook, "direction", dir}, attrs...)...)
	}
}

// pauseReason names the outage in a word, never the store's own text.
func pauseReason(err error) string {
	if errors.Is(err, objstore.ErrTimeout) {
		return "timeout"
	}
	return "unavailable"
}

// Estimate is what a conversion would touch, shown before the user
// confirms (decryption in particular).
type Estimate struct {
	NoteFiles        int     `json:"noteFiles"`
	NotesBytes       int64   `json:"notesBytes"`
	ResourceFiles    int     `json:"resourceFiles"`
	ResourcesBytes   int64   `json:"resourcesBytes"`
	EstimatedSeconds float64 `json:"estimatedSeconds"`
}

// EstimateConversion measures plaintext sizes and projects a duration
// from a short in-memory encryption benchmark on this machine.
func EstimateConversion(l Layout) (Estimate, error) {
	var e Estimate
	v := vault.Open(l.Vault())
	files, err := v.AllFiles()
	if err != nil {
		return e, err
	}
	for _, rel := range files {
		if sz, _, err := v.Stat(rel); err == nil {
			e.NoteFiles++
			e.NotesBytes += sz
		}
	}
	names, _ := vault.OpenTrash(v, l.Trash()).ConvertNames()
	for _, n := range names {
		if fi, err := os.Stat(filepath.Join(l.Trash(), n)); err == nil {
			e.NoteFiles++
			e.NotesBytes += plainOrRaw(crypt.Keys.Lookup(l.Vault()), filepath.Join(l.Trash(), n), fi.Size())
		}
	}
	if _, err := os.Stat(l.Resources()); err == nil {
		st, err := resources.NewLocalStore(l.Resources())
		if err != nil {
			return e, err
		}
		shas, err := st.ConvertSHAs()
		if err != nil {
			return e, err
		}
		for _, sha := range shas {
			if sz, err := st.Size(sha); err == nil {
				e.ResourceFiles++
				e.ResourcesBytes += sz
			}
		}
	}
	e.EstimatedSeconds = projectSeconds(e.NotesBytes+e.ResourcesBytes, e.NoteFiles+e.ResourceFiles)
	return e, nil
}

func plainOrRaw(st crypt.State, path string, size int64) int64 {
	if info, ok := st.InspectFile(path, size); ok {
		return info.PlainSize
	}
	return size
}

// projectSeconds benchmarks sealing 4 MiB and scales to the byte count,
// then doubles it for the read+rewrite+fsync round trip and adds a fixed
// per-file cost. It is deliberately a rough, slightly pessimistic number.
func projectSeconds(bytes int64, files int) float64 {
	var k crypt.Key
	buf := make([]byte, 4<<20)
	_, _ = rand.Read(buf)
	start := time.Now()
	_, _ = crypt.Seal(k, buf)
	perByte := time.Since(start).Seconds() / float64(len(buf))
	secs := float64(bytes)*perByte*2 + float64(files)*0.002
	if secs < 1 {
		secs = 1
	}
	return secs
}
