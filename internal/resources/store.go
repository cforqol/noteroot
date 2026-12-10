package resources

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"noteroot/internal/crypt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Store is the interface every resource backend implements. LocalStore is
// the v1 implementation; a future S3/MinIO store will satisfy the same
// interface so the journal and HTTP layers never change.
type Store interface {
	// Put streams content into the store, returning the hex sha256 of the
	// bytes written, the size, and whether the blob was newly created
	// (false = dedup hit, already present).
	Put(r io.Reader) (sha string, size int64, created bool, err error)
	// Get opens a reader for the blob. Caller closes it.
	Get(sha string) (io.ReadCloser, error)
	// Has reports whether the blob exists.
	Has(sha string) bool
	// Size returns the blob size in bytes. Errors if missing.
	Size(sha string) (int64, error)
	// Delete removes the blob. Missing blobs are not an error.
	Delete(sha string) error
	// GC removes blobs that are NOT in keep and whose last-access time
	// is older than grace, returning the number removed. keep is the
	// reachability set from the upload journal (Journal.LiveSHAs): a
	// blob in keep is referenced by a committed upload and is never
	// removed, however old it is. Passing nil or an empty map means
	// "nothing is reachable" — callers must only do that after
	// confirming the journal really holds no committed blobs.
	GC(grace time.Duration, keep map[string]bool) (int, error)
	// Touch updates the last-access time (called on every Get).
	Touch(sha string)
}

// ErrNotFound is returned by Get/Size for a missing blob.
var ErrNotFound = errors.New("resource not found")

// LocalStore is a content-addressed blob store on the local filesystem.
// Blobs are stored at <root>/<aa>/<sha> where <aa> is the first two hex
// characters of the sha256 — a two-level fan-out that keeps directory
// sizes reasonable for millions of blobs.
//
// Writes are atomic: a temp file in the target directory, fsync, rename,
// directory fsync. A crash mid-write leaves only a temp file that a later
// GC pass reaps; it never leaves a partial blob that looks valid.
type LocalStore struct {
	root string
}

// NewLocalStore creates the store root if missing and returns the store.
func NewLocalStore(root string) (*LocalStore, error) {
	if root == "" {
		return nil, errors.New("resources: empty root")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("resources: mkdir root: %w", err)
	}
	return &LocalStore{root: root}, nil
}

// Root returns the filesystem root of the store.
func (s *LocalStore) Root() string { return s.root }

// pathFor returns the absolute path for a blob sha. The sha must be a
// 64-character lowercase hex string (sha256).
func (s *LocalStore) pathFor(sha string) (string, error) {
	if !validSHA(sha) {
		return "", fmt.Errorf("resources: invalid sha %q", sha)
	}
	return filepath.Join(s.root, sha[:2], sha), nil
}

func validSHA(sha string) bool {
	if len(sha) != 64 {
		return false
	}
	for _, c := range sha {
		if c < '0' || (c > '9' && c < 'a') || c > 'f' {
			return false
		}
	}
	return true
}

// ValidSHA reports whether s is a 64-character lowercase hex digest.
// Exported so handlers can validate client-supplied shas before they
// reach store keys or presigned URLs.
func ValidSHA(s string) bool { return validSHA(s) }

// Put streams r into the store, hashing as it writes. If the blob already
// exists the temp file is discarded (dedup hit, created=false). Delegates
// to PutBuffered — the streaming temp-file path is the only implementation.
func (s *LocalStore) Put(r io.Reader) (string, int64, bool, error) {
	return s.PutBuffered(r)
}

// PutBuffered is the streaming variant: it writes to a temp file while
// hashing, then renames into place. It returns the sha, size, and created
// flag. This is the path the HTTP upload handler uses.
func (s *LocalStore) PutBuffered(r io.Reader) (string, int64, bool, error) {
	st := crypt.Keys.Lookup(s.root)
	var key crypt.Key
	if st.Enabled {
		k, err := st.Require()
		if err != nil {
			return "", 0, false, err
		}
		key = k
		defer key.Zero()
	}

	// Write to a temp file in the store root, hashing as we go.
	tmp, err := os.CreateTemp(s.root, ".upload-*")
	if err != nil {
		return "", 0, false, fmt.Errorf("resources: temp: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op if renamed

	// The sha is always of the plaintext so content addressing and dedup
	// behave the same whether or not the notebook is encrypted.
	h := sha256.New()
	var sink io.Writer = tmp
	var ew *crypt.Writer
	if st.Enabled {
		ew, err = crypt.NewWriter(tmp, key)
		if err != nil {
			_ = tmp.Close()
			return "", 0, false, fmt.Errorf("resources: encrypt: %w", err)
		}
		sink = ew
	}
	n, err := io.Copy(io.MultiWriter(sink, h), r)
	if err == nil && ew != nil {
		err = ew.Close()
	}
	if err != nil {
		_ = tmp.Close()
		return "", 0, false, fmt.Errorf("resources: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", 0, false, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, false, err
	}

	sha := hex.EncodeToString(h.Sum(nil))
	target, err := s.pathFor(sha)
	if err != nil {
		return "", 0, false, err
	}
	if _, err := os.Stat(target); err == nil {
		// Dedup hit.
		s.Touch(sha)
		return sha, n, false, nil
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", 0, false, err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return "", 0, false, fmt.Errorf("resources: rename: %w", err)
	}
	if st.Enabled {
		// The upload time is sealed in the header; the disk shows none.
		_ = os.Chtimes(target, crypt.NormalizedTime, crypt.NormalizedTime)
	}
	// fsync the fan-out directory so the rename is durable.
	if d, err := os.Open(filepath.Dir(target)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return sha, n, true, nil
}

// Get opens the blob for reading and updates its access time.
func (s *LocalStore) Get(sha string) (io.ReadCloser, error) {
	p, err := s.pathFor(sha)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	s.Touch(sha)

	var hdr [7]byte
	hn, _ := io.ReadFull(f, hdr[:])
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}
	if !crypt.IsEncrypted(hdr[:hn]) {
		return f, nil
	}
	k, err := crypt.Keys.Lookup(s.root).Require()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	defer k.Zero()
	dr, err := crypt.NewReader(f, k)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &decryptedBlob{Reader: dr, f: f}, nil
}

// decryptedBlob streams plaintext from an encrypted blob file.
type decryptedBlob struct {
	io.Reader
	f *os.File
}

func (d *decryptedBlob) Close() error { return d.f.Close() }

// Has reports whether the blob exists on disk.
func (s *LocalStore) Has(sha string) bool {
	p, err := s.pathFor(sha)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

// Size returns the blob size, or ErrNotFound.
func (s *LocalStore) Size(sha string) (int64, error) {
	p, err := s.pathFor(sha)
	if err != nil {
		return 0, err
	}
	fi, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	if !crypt.Keys.Lookup(s.root).Enabled {
		return fi.Size(), nil
	}
	if info, ok := crypt.Keys.Lookup(s.root).InspectFile(p, fi.Size()); ok {
		return info.PlainSize, nil
	}
	return fi.Size(), nil
}

// Delete removes the blob and prunes its empty fan-out directory.
func (s *LocalStore) Delete(sha string) error {
	p, err := s.pathFor(sha)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	// Prune the two-char fan-out dir if empty.
	dir := filepath.Dir(p)
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		_ = os.Remove(dir)
	}
	return nil
}

// Touch updates the file's access time to now. Best-effort; failures are
// ignored (some filesystems mount with noatime).
func (s *LocalStore) Touch(sha string) {
	p, err := s.pathFor(sha)
	if err != nil {
		return
	}
	now := time.Now()
	if crypt.Keys.Lookup(s.root).Enabled {
		// An encrypted blob's disk mtime must stay normalized, so the use is
		// remembered in memory only; the sweep honours it (see blobOlderThan).
		touched.Store(p, now)
		return
	}
	_ = os.Chtimes(p, now, now)
}

// touched remembers, per encrypted blob path, when it was last used. The
// grace period of a deduplicated re-upload would otherwise be lost, since
// the disk mtime cannot carry it.
var touched sync.Map

// blobOlderThan reports whether the blob at p is older than cutoff. A plain
// blob ages by its disk mtime. An encrypted one ages by the upload time
// sealed in its header, or by its last use if later; one that cannot be
// dated (store locked, header unreadable) is never reported old, so a sweep
// cannot delete what it cannot read.
func (s *LocalStore) blobOlderThan(p string, info os.FileInfo, cutoff time.Time) bool {
	st := crypt.Keys.Lookup(s.root)
	if !st.Enabled {
		return info.ModTime().Before(cutoff)
	}
	if st.Key == nil {
		return false
	}
	defer st.Key.Zero()
	ci, ok := st.InspectFile(p, info.Size())
	if !ok {
		// A plain file inside an encrypted store: the disk is the truth.
		if f, err := os.Open(p); err == nil {
			var hdr [6]byte
			n, _ := io.ReadFull(f, hdr[:])
			_ = f.Close()
			if !crypt.IsEncrypted(hdr[:n]) {
				return info.ModTime().Before(cutoff)
			}
		}
		return false
	}
	t := ci.Meta.MTime
	if t.IsZero() { // version 1: the disk still has the truth
		t = info.ModTime()
	}
	if u, ok := touched.Load(p); ok && u.(time.Time).After(t) {
		t = u.(time.Time)
	}
	return t.Before(cutoff)
}

// GC walks the store and removes blobs that are not in keep and whose
// mtime is older than grace — reachable blobs (keep) are never touched
// regardless of age. It also removes orphan temp files (".upload-*")
// older than one hour. Returns the number of blobs removed.
func (s *LocalStore) GC(grace time.Duration, keep map[string]bool) (int, error) {
	cutoff := time.Now().Add(-grace)
	removed := 0

	entries, err := os.ReadDir(s.root)
	if err != nil {
		return 0, fmt.Errorf("resources: gc root: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			// Orphan temp file at the root (from a crashed PutBuffered).
			if strings.HasPrefix(e.Name(), ".upload-") {
				if info, err := e.Info(); err == nil && info.ModTime().Before(time.Now().Add(-time.Hour)) {
					_ = os.Remove(filepath.Join(s.root, e.Name()))
				}
			}
			continue
		}
		// Each two-char fan-out directory.
		sub := filepath.Join(s.root, e.Name())
		blobs, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, b := range blobs {
			if b.IsDir() {
				continue
			}
			// Referenced by a committed upload: keep it, however old.
			if keep[b.Name()] {
				continue
			}
			bp := filepath.Join(sub, b.Name())
			info, err := b.Info()
			if err != nil {
				continue
			}
			if s.blobOlderThan(bp, info, cutoff) {
				if err := os.Remove(bp); err == nil {
					touched.Delete(bp)
					removed++
				}
			}
		}
		// Prune empty fan-out dirs.
		if left, err := os.ReadDir(sub); err == nil && len(left) == 0 {
			_ = os.Remove(sub)
		}
	}
	return removed, nil
}

// NewStore returns the appropriate Store backend. When s3Cfg.Enabled()
// is true it returns an S3Store; otherwise a LocalStore rooted at
// localRoot. This is the single factory the HTTP layer uses so store
// selection lives in one place.
func NewStore(localRoot string, s3Cfg S3Config) (Store, error) {
	if s3Cfg.Enabled() {
		return NewS3Store(s3Cfg)
	}
	return NewLocalStore(localRoot)
}

// Convert rewrites one blob in place as ciphertext (encrypt) or plaintext
// (!encrypt) using the store's loaded key. The blob's sha, which is of
// the plaintext, does not change. It is a no-op when already converted.
func (s *LocalStore) Convert(sha string, encrypt bool) (bool, error) {
	p, err := s.pathFor(sha)
	if err != nil {
		return false, err
	}
	k, err := crypt.Keys.Lookup(s.root).Require()
	if err != nil {
		return false, err
	}
	defer k.Zero()
	changed, err := crypt.ConvertFile(p, k, encrypt)
	if os.IsNotExist(err) {
		return false, ErrNotFound
	}
	return changed, err
}

// ConvertSHAs lists every blob Convert applies to.
func (s *LocalStore) ConvertSHAs() ([]string, error) {
	var out []string
	dirs, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		blobs, err := os.ReadDir(filepath.Join(s.root, d.Name()))
		if err != nil {
			return nil, err
		}
		for _, b := range blobs {
			if b.Type().IsRegular() && validSHA(b.Name()) {
				out = append(out, b.Name())
			}
		}
	}
	return out, nil
}
