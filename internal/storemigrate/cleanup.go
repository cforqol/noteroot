package storemigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"noteroot/internal/objstore"
)

// The local cleanup (#358, decision D2): once the notes live in the object
// store, the attachment copies in each notebook's resources directory
// (<ab>/<sha>) may be removed, but only a copy the store is proven to hold.
// Per file the live reader's key (the bare sha) is asked for its size, and the
// bytes of both sides are hashed again: the two hashes must be equal, and only
// then is the file unlinked. Notes, .git, the trash, the databases and
// everything in the store stay.
//
// The proof is "same size, same sha256 of the bytes on both sides", not "the
// bytes hash to the name": the files of an encrypted notebook are sealed, so
// their hash never equals the plaintext sha they are named by, and the store
// holds those very sealed bytes.

var prefixRE = regexp.MustCompile(`^[0-9a-f]{2}$`)

// CleanupDeps is what a cleanup needs. Store is only read (it is wrapped in
// ReadOnly): no code path of the cleanup can write or delete there.
type CleanupDeps struct {
	Store      objstore.Store
	Books      []LocalBook
	ObjTimeout time.Duration
	Log        *slog.Logger
}

// CleanupResult counts what a run did. Skipped files were kept because the
// store does not provably hold the same bytes (or the file is not a plain
// file); Failed counts errors reading the store or the disk. Left is what is
// still on disk after the run, Aborted is set when the run stopped early.
type CleanupResult struct {
	Removed      int64
	RemovedBytes int64
	Skipped      int64
	Failed       int64
	Left         int64
	Aborted      bool
}

type readOnly struct{ objstore.Store }

func (readOnly) Put(context.Context, string, io.Reader, int64) error {
	return objstore.ErrUnsupported
}

func (readOnly) Delete(context.Context, string) error { return objstore.ErrUnsupported }

// ReadOnly is st without its writes: Put and Delete answer ErrUnsupported.
func ReadOnly(st objstore.Store) objstore.Store { return readOnly{st} }

// blobFile is a candidate: its path is rebuilt from the validated sha.
type blobFile struct {
	dir, path, sha string
}

// blobCandidates lists the entries named like an attachment (a 64 hex name in
// its own two-hex prefix directory) under each notebook's resources directory.
// A prefix directory that is a symlink is not entered.
func blobCandidates(ctx context.Context, books []LocalBook) ([]blobFile, error) {
	var out []blobFile
	for _, b := range books {
		root, ok, err := localRoot(b.Resources)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		dirs, err := os.ReadDir(root)
		if err != nil {
			return nil, unreadable()
		}
		for _, d := range dirs {
			if !d.IsDir() || !prefixRE.MatchString(d.Name()) {
				continue
			}
			dir := filepath.Join(root, d.Name())
			files, err := os.ReadDir(dir)
			if err != nil {
				return nil, unreadable()
			}
			for _, f := range files {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				sha := f.Name()
				if !shaRE.MatchString(sha) || sha[:2] != d.Name() {
					continue
				}
				out = append(out, blobFile{dir: dir, path: filepath.Join(dir, sha), sha: sha})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// LocalBlobTotals counts the regular attachment files on disk and their bytes.
func LocalBlobTotals(ctx context.Context, books []LocalBook) (files, size int64, err error) {
	cands, err := blobCandidates(ctx, books)
	if err != nil {
		return 0, 0, err
	}
	for _, c := range cands {
		if fi, err := os.Lstat(c.path); err == nil && fi.Mode().IsRegular() {
			files++
			size += fi.Size()
		}
	}
	return files, size, nil
}

// outcome of one file.
type outcome int

const (
	removed outcome = iota
	kept            // not provably in the store: keep, count
	failed          // an error reading; the store or the disk misbehaves
)

// hashFile hashes the file at path, which must be the regular file fi
// describes, and reports false when it is not or does not hold exactly
// fi.Size() bytes. It never blocks on a FIFO put in the file's place.
func hashFile(path string, fi os.FileInfo) (string, bool) {
	f, err := openRegular(path, fi)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, fi.Size()+1))
	if err != nil || n != fi.Size() {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// verifyAndRemove is the whole rule for one file; the reason is a code, never
// a path or a key.
func verifyAndRemove(ctx context.Context, d CleanupDeps, c blobFile) (outcome, int64, string) {
	fi, err := os.Lstat(c.path)
	if err != nil || !fi.Mode().IsRegular() {
		return kept, 0, "not_regular"
	}
	octx, cancel := context.WithTimeout(ctx, d.ObjTimeout)
	defer cancel()
	info, err := d.Store.Head(octx, c.sha)
	switch {
	case errors.Is(err, objstore.ErrNotFound):
		return kept, 0, "missing"
	case err != nil:
		return failed, 0, reasonOf(objstore.Typed(err))
	case info.Size != fi.Size():
		return kept, 0, "size"
	}
	sum, same := hashFile(c.path, fi)
	if !same {
		return kept, 0, "changed"
	}
	rc, err := d.Store.Get(octx, c.sha)
	if errors.Is(err, objstore.ErrNotFound) {
		return kept, 0, "missing"
	}
	if err != nil {
		return failed, 0, reasonOf(objstore.Typed(err))
	}
	defer func() { _ = rc.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(rc, fi.Size()+1))
	if err != nil {
		return failed, 0, reasonOf(objstore.Typed(err))
	}
	if n != fi.Size() || hex.EncodeToString(h.Sum(nil)) != sum {
		return kept, 0, "remote_hash"
	}
	// the file must still be the one that was hashed
	now, err := os.Lstat(c.path)
	if err != nil || !now.Mode().IsRegular() || !os.SameFile(fi, now) || now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		return kept, 0, "changed"
	}
	if err := os.Remove(c.path); err != nil {
		return failed, 0, "remove"
	}
	return removed, fi.Size(), ""
}

// CleanBlobs removes the local attachment files the store provably holds. It
// stops at the first failure (an error of the store would repeat for every
// file) or when ctx ends; a rerun verifies everything again and carries on.
func CleanBlobs(ctx context.Context, d CleanupDeps) CleanupResult {
	if d.Log == nil {
		d.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	d.Store = ReadOnly(d.Store)
	var r CleanupResult
	reasons := map[string]int64{}
	cands, err := blobCandidates(ctx, d.Books)
	if err != nil {
		r.Failed, r.Aborted = 1, true
		d.Log.Warn("storage cleanup: the attachment directories could not be read", "reason", reasonOf(err))
		return r
	}
	pruned := map[string]bool{}
	for _, c := range cands {
		if ctx.Err() != nil {
			r.Aborted = true
			break
		}
		out, n, reason := verifyAndRemove(ctx, d, c)
		switch out {
		case removed:
			r.Removed++
			r.RemovedBytes += n
			pruned[c.dir] = true
		case kept:
			r.Skipped++
			reasons[reason]++
		case failed:
			r.Failed++
			reasons[reason]++
			r.Aborted = true
		}
		if r.Aborted {
			break
		}
	}
	for dir := range pruned {
		_ = os.Remove(dir) // only an empty directory goes
	}
	r.Left, _, _ = LocalBlobTotals(context.Background(), d.Books)
	attrs := []any{"removed", r.Removed, "bytes", r.RemovedBytes, "skipped", r.Skipped, "failed", r.Failed,
		"left", r.Left, "aborted", r.Aborted}
	for k, v := range reasons {
		attrs = append(attrs, "reason_"+k, v)
	}
	d.Log.Info("storage cleanup finished", attrs...)
	return r
}
