package notebooks

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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

type convUnit struct {
	display string
	run     func(encrypt bool) (bool, error)
}

// conversionUnits lists every file a conversion rewrites: vault notes,
// trashed notes and resource blobs. The notebook's key must already be
// unlocked in the keyring. Blobs on a remote (S3) store are not local
// files and are out of scope.
func conversionUnits(l Layout) ([]convUnit, error) {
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
	v := vault.Open(l.Vault())
	files, err := v.ConvertFiles()
	if err != nil {
		return nil, err
	}
	for _, rel := range files {
		rel := rel
		units = append(units, convUnit{"vault/" + rel, func(enc bool) (bool, error) { return v.Convert(rel, enc) }})
	}
	tr := vault.OpenTrash(v, l.Trash())
	names, err := tr.ConvertNames()
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		n := n
		units = append(units, convUnit{"trash/" + n, func(enc bool) (bool, error) { return tr.Convert(n, enc) }})
	}
	// Backups hold the vault's whole git history and a state.db copy.
	if ents, err := os.ReadDir(l.Backups()); err == nil {
		for _, e := range ents {
			if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			p := filepath.Join(l.Backups(), e.Name())
			units = append(units, convUnit{"backups/" + e.Name(), func(enc bool) (bool, error) {
				k, err := crypt.Keys.Lookup(l.Vault()).Require()
				if err != nil {
					return false, err
				}
				defer k.Zero()
				return crypt.ConvertFile(p, k, enc)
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
	if st := crypt.Keys.Lookup(l.Vault()); st.Key == nil {
		return ConvertResult{}, crypt.ErrLocked
	}
	units, err := conversionUnits(l)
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
	files, err := v.ConvertFiles()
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
