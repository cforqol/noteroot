package notebooks

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"noteroot/internal/backup"
	"noteroot/internal/crypt"
	"noteroot/internal/resources"
	"noteroot/internal/state"
	"noteroot/internal/vault"
)

// Progress is reported after each file a conversion visits.
type Progress struct {
	Done  int
	Total int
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
func conversionUnits(l Layout, encrypt bool, signer *backup.Signer) ([]convUnit, error) {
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
	v := vault.Open(l.Vault())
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
		for _, rel := range idx {
			rel := rel
			if plain[rel] {
				continue
			}
			units = append(units, convUnit{"vault/" + rel, func(bool) (bool, error) {
				changed, err := oc.Decrypt(rel)
				if err != nil {
					return false, err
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
	units, err := conversionUnits(l, encrypt, signer)
	if err != nil {
		return ConvertResult{}, err
	}
	res := ConvertResult{Total: len(units)}
	done := 0
	for _, u := range units {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		changed, err := u.run(encrypt)
		if err != nil {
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
