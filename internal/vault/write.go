package vault

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"noteroot/internal/crypt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrConflict reports a failed write precondition: the note changed (or
// appeared) underneath the base version the write was based on.
var ErrConflict = errors.New("precondition failed")

// WriteOpts tunes a single Write call.
type WriteOpts struct {
	// BaseSha is the hex sha256 the write is based on. "" disables the
	// check (unconditional write). A sha for a missing file never matches.
	BaseSha string
	// Actor records who made the change; used for git blame lines.
	Actor string
}

// WriteResult describes what a Write did.
type WriteResult struct {
	Sha     string // hex sha256 of the written bytes
	Size    int64
	ModTime time.Time
	Created bool
}

// stripeSets holds one set of path locks per vault root. A write holds its
// path's lock across the object store call, so a hung store must only delay
// the notebook it belongs to, never another one (#273). In-memory is
// sufficient: one notebook is served by one process.
var stripeSets sync.Map // vault root -> *[64]sync.Mutex

// stripeIndex is the position of clean's lock in the vault's set.
func stripeIndex(clean string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(clean))
	return int(h.Sum32() % 64)
}

// stripe returns the lock that serializes writes to clean in this vault.
func (v *Vault) stripe(clean string) *sync.Mutex {
	set, ok := stripeSets.Load(v.root)
	if !ok {
		set, _ = stripeSets.LoadOrStore(v.root, new([64]sync.Mutex))
	}
	return &set.(*[64]sync.Mutex)[stripeIndex(clean)]
}

// pairOrder returns the locks of a and b in the order they must be taken:
// by position in the set, whatever the paths are. Two renames that touch the
// same two locks in opposite path order then still agree, so they cannot
// wait on each other. Equal positions give one lock and nil.
func (v *Vault) pairOrder(a, b string) (first, second *sync.Mutex) {
	ia, ib := stripeIndex(a), stripeIndex(b)
	switch {
	case ia == ib:
		return v.stripe(a), nil
	case ia < ib:
		return v.stripe(a), v.stripe(b)
	}
	return v.stripe(b), v.stripe(a)
}

// lockPair locks the stripes of a and b in pairOrder and returns the unlock.
func (v *Vault) lockPair(a, b string) func() {
	first, second := v.pairOrder(a, b)
	first.Lock()
	if second == nil {
		return first.Unlock
	}
	second.Lock()
	return func() {
		second.Unlock()
		first.Unlock()
	}
}

// lockPaths locks the stripes of every path, each once, in ascending
// position (the order lockPair takes two), and returns the unlock. An opaque
// folder rename holds the stripes of all the notes it moves.
func (v *Vault) lockPaths(paths []string) func() {
	seen := map[int]bool{}
	var idx []int
	for _, p := range paths {
		if i := stripeIndex(p); !seen[i] {
			seen[i] = true
			idx = append(idx, i)
		}
	}
	sort.Ints(idx)
	set, ok := stripeSets.Load(v.root)
	if !ok {
		set, _ = stripeSets.LoadOrStore(v.root, new([64]sync.Mutex))
	}
	locks := set.(*[64]sync.Mutex)
	for _, i := range idx {
		locks[i].Lock()
	}
	return func() {
		for j := len(idx) - 1; j >= 0; j-- {
			locks[idx[j]].Unlock()
		}
	}
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Write stores content at a vault-relative path atomically: temp file in
// the same directory, fsync, rename, directory fsync. No failure leaves a
// partial file that looks valid.
func (v *Vault) Write(rel string, content []byte, opts WriteOpts) (WriteResult, error) {
	clean, err := Rel(rel)
	if err != nil {
		return WriteResult{}, err
	}
	if len(content) > MaxReadBytes {
		return WriteResult{}, ErrTooLarge
	}

	written := time.Now()
	idx, err := v.index()
	if err != nil {
		return WriteResult{}, err
	}
	sealedPath := ""
	if idx != nil {
		sealedPath = clean
	}
	stored, err := v.encode(content, written, sealedPath)
	if err != nil {
		return WriteResult{}, err
	}

	mu := v.stripe(clean)
	mu.Lock()
	defer mu.Unlock()

	// In the opaque layout the file is named by the note's id; a plain
	// file at the path itself (not converted yet) is replaced by it.
	var parent, target, legacy, noteID string
	var made []string
	minted := false
	if idx != nil {
		id, isNew, err := idx.Ensure(clean)
		if err != nil {
			return WriteResult{}, err
		}
		minted = isNew
		noteID = id
		if parent, made, err = v.resolveParentMade(FileFor(id)); err != nil {
			unmake(made)
			if isNew {
				idx.Remove(clean)
			}
			return WriteResult{}, err
		}
		target = filepath.Join(parent, id)
		if isNew && v.legacyExists(clean) {
			legacy, _ = v.resolve(clean)
		}
	} else {
		if parent, made, err = v.resolveParentMade(clean); err != nil {
			unmake(made)
			return WriteResult{}, err
		}
		target = filepath.Join(parent, path.Base(clean))
	}
	// A failed write must not leave a ghost entry for a note never stored.
	stored0 := false
	if idx != nil && minted {
		defer func() {
			if !stored0 {
				idx.Remove(clean)
			}
		}()
	}

	created := false
	if opts.BaseSha != "" {
		curPath := target
		if legacy != "" {
			curPath = legacy
		}
		cur, err := v.ReadFile(curPath)
		if errors.Is(err, crypt.ErrLocked) {
			return WriteResult{}, err
		}
		if err != nil {
			return WriteResult{}, ErrConflict
		}
		if shaHex(cur) != opts.BaseSha {
			return WriteResult{}, ErrConflict
		}
	} else if _, err := os.Lstat(target); err != nil {
		if !os.IsNotExist(err) {
			return WriteResult{}, err
		}
		created = legacy == ""
	}

	// With an object store the note is durable once S3 has it, so S3 comes
	// first: a failure here changes nothing locally (the old version stays
	// readable, no manifest entry appears), and the local file and the
	// manifest never get ahead of S3.
	if v.remote != nil {
		key, err := v.remote.noteKey(clean, noteID)
		if err != nil {
			unmake(made)
			return WriteResult{}, err
		}
		if err := v.remote.put(key, stored); err != nil {
			unmake(made) // the folders this call made stay out of the tree
			return WriteResult{}, err
		}
		if minted {
			// A new id that never reached the vault would leave an object
			// nothing refers to, and a retry mints another id.
			defer func() {
				if !stored0 {
					v.remote.drop(key)
				}
			}()
		}
	}

	// Named after the target file (an id in the opaque layout), never after
	// the note: a crash must not leave a note name behind.
	tmp, err := os.CreateTemp(parent, "."+filepath.Base(target)+".tmp.*")
	if err != nil {
		return WriteResult{}, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(stored); err != nil {
		_ = tmp.Close()
		return WriteResult{}, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return WriteResult{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return WriteResult{}, err
	}
	if err := tmp.Close(); err != nil {
		return WriteResult{}, err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return WriteResult{}, err
	}
	syncDir(parent)
	stored0 = true
	if legacy != "" {
		_ = os.Remove(legacy)
	}
	if idx != nil && minted {
		if err := idx.Save(); err != nil {
			return WriteResult{}, err
		}
	}

	modTime := written
	if v.state().Enabled {
		// The real time is sealed in the file; the disk shows none (#208).
		if err := os.Chtimes(target, crypt.NormalizedTime, crypt.NormalizedTime); err != nil {
			return WriteResult{}, err
		}
	} else {
		fi, err := os.Stat(target)
		if err != nil {
			return WriteResult{}, err
		}
		modTime = fi.ModTime()
	}
	return WriteResult{
		Sha:     shaHex(content),
		Size:    int64(len(content)),
		ModTime: modTime,
		Created: created,
	}, nil
}

// Rename atomically moves a vault-relative file from src to dst. dst must
// not already exist; its parent directories are created if needed.
// Returns ErrNotFound if src is absent, ErrConflict if dst exists, and
// ErrEscapes / an error from Rel if either path is invalid.
func (v *Vault) Rename(src, dst string) error {
	cleanSrc, err := Rel(src)
	if err != nil {
		return fmt.Errorf("src: %w", err)
	}
	cleanDst, err := Rel(dst)
	if err != nil {
		return fmt.Errorf("dst: %w", err)
	}
	if cleanSrc == cleanDst {
		return nil
	}

	if v.remote != nil {
		// A name taken only in the store must count as taken: fill a cache
		// that is not yet complete before looking (no request when it is).
		if err := v.WarmFromRemote(); err != nil {
			return err
		}
	}
	idx, err := v.index()
	if err != nil {
		return err
	}
	if idx != nil {
		if _, ok := idx.Lookup(cleanSrc); ok {
			return v.renameOpaque(idx, cleanSrc, cleanDst)
		}
	}

	// Resolve src (must exist inside vault).
	srcAbs, err := v.resolve(cleanSrc)
	if errors.Is(err, ErrNotFound) && v.remote != nil {
		// The note may only be in the store: bring it into the cache first.
		if srcAbs, err = v.refill(cleanSrc, nil, false); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	fi, err := os.Stat(srcAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNotFound
		}
		return err
	}
	if fi.IsDir() {
		return ErrNotFile
	}

	// Dst parent directory (creates missing levels; stays inside vault
	// because cleanDst has no ".." components after Rel validation).
	dstParent, made, err := v.resolveParentMade(cleanDst)
	if err != nil {
		unmake(made)
		return err
	}
	renamed := false
	defer func() {
		if !renamed { // a failed rename leaves no empty folders of its own
			unmake(made)
		}
	}()
	dstAbs := filepath.Join(dstParent, path.Base(cleanDst))

	// Lock both stripes in one global order so the dst-exists check
	// and the rename below are atomic against concurrent renames/writes
	// to dst.
	defer v.lockPair(cleanSrc, cleanDst)()

	// Fail if dst already exists.
	if _, err := os.Lstat(dstAbs); err == nil {
		return ErrConflict
	} else if !os.IsNotExist(err) {
		return err
	}

	// With an object store the new object is stored first, the local rename
	// follows, and the old object goes last: a failure before the rename
	// leaves the old state, and a failure after it leaves only an orphan.
	var moved *movedObjects
	if v.remote != nil {
		moved = &movedObjects{r: v.remote}
		if err := moved.copy(srcAbs, cleanSrc, cleanDst); err != nil {
			return err
		}
	}
	if err := os.Rename(srcAbs, dstAbs); err != nil {
		moved.rollback()
		return err
	}
	renamed = true
	moved.retire()
	// Sync the parent dirs on both sides so the change is visible after a
	// crash (best-effort, errors are non-fatal).
	syncDir(dstParent)
	srcParent := filepath.Dir(srcAbs)
	if srcParent != dstParent {
		syncDir(srcParent)
	}
	return nil
}

// resolveParent returns the absolute parent directory for a cleaned
// vault-relative path, creating missing levels. Every level is checked, so
// a symlink inside the vault can never divert the write outside it.
func (v *Vault) resolveParent(clean string) (string, error) {
	dir, _, err := v.resolveParentMade(clean)
	return dir, err
}

// unmake removes folders resolveParentMade created, deepest first. Only
// empty ones go: a folder another write has since filled stays.
func unmake(made []string) {
	for i := len(made) - 1; i >= 0; i-- {
		_ = os.Remove(made[i])
	}
}

// resolveParentMade is resolveParent that also reports the folders this
// call created, deepest last, so a write that fails afterwards can take
// back the empty folders it made.
func (v *Vault) resolveParentMade(clean string) (string, []string, error) {
	var made []string
	root, err := filepath.EvalSymlinks(v.root)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil, ErrNotFound
		}
		return "", nil, err
	}
	dir := path.Dir(clean)
	if dir == "." {
		return root, nil, nil
	}
	cur := root
	for _, seg := range strings.Split(dir, "/") {
		next := filepath.Join(cur, seg)
		fi, err := os.Lstat(next)
		switch {
		case err == nil:
			if fi.Mode()&os.ModeSymlink != 0 {
				next, err = filepath.EvalSymlinks(next)
				if err != nil {
					if os.IsNotExist(err) {
						return "", made, ErrNotFound
					}
					return "", made, err
				}
			} else if !fi.IsDir() {
				return "", made, errors.New("parent is not a directory")
			}
		case os.IsNotExist(err):
			// A concurrent write may create the same folder between the
			// Lstat and here; that is not a failure, as long as what is
			// there is a directory.
			if err := os.Mkdir(next, 0o755); err != nil {
				if !os.IsExist(err) {
					return "", made, err
				}
				if fi, serr := os.Lstat(next); serr != nil || !fi.IsDir() {
					return "", made, err
				}
			} else {
				made = append(made, next)
			}
		default:
			return "", made, err
		}
		if next != root && !strings.HasPrefix(next, root+string(filepath.Separator)) {
			return "", made, ErrEscapes
		}
		cur = next
	}
	return cur, made, nil
}
