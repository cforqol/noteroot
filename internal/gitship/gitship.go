// Package gitship ships a notebook's git history to the object store as
// incremental git bundles and restores it on an empty disk (ticket #229).
//
// Git history stays a local cache under the S3-primary design (ADR 0007): the
// notes themselves are durable through write-through, the history is what
// this package keeps. The layout under the notebook's prefix is
//
//	git/<seq>-<head>.bundle   the commits after the previous bundle's head
//	git/manifest              the ordered chain, written last
//
// so a crash leaves orphan bundles, never a manifest that points at a
// missing object. A chain longer than Options.MaxChain is replaced by one
// full bundle, and the old bundles are deleted only after the manifest that
// no longer names them is in place. An encrypted notebook's commits hold
// sealed files, so its bundles are ciphertext; the manifest holds only
// commit ids, sizes and hashes.
//
// Logs carry reason codes and counts, never error text, commit messages or
// paths.
package gitship

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"noteroot/internal/git"
	"noteroot/internal/objstore"
)

const (
	// DefaultMaxChain is how many bundles a chain holds before it is
	// replaced by a full one.
	DefaultMaxChain = 20

	defaultAttempts = 3
	defaultBackoff  = 2 * time.Second

	manifestVersion = 1
	// manifestLimit bounds what is read from the store as a manifest.
	manifestLimit = 4 << 20
	// chainLimit bounds a manifest's chain, whatever MaxChain says.
	chainLimit = 1000
	// bundleLimit bounds the size a manifest may declare for one bundle, so
	// a hostile store cannot make a restore fill the disk.
	bundleLimit = 1 << 36
)

var (
	// ErrNoHistory means the repository has no commit to ship.
	ErrNoHistory = errors.New("gitship: no git history")
	// ErrDiverged means the local history does not contain what was shipped
	// (a rebuilt repository); the store is left alone unless the caller asks
	// for a rebase.
	ErrDiverged = errors.New("gitship: local history does not continue the shipped history")
	// ErrManifest means the manifest in the store cannot be used.
	ErrManifest = errors.New("gitship: bad manifest")
	// ErrNoManifest means the store holds no shipped history.
	ErrNoManifest = errors.New("gitship: no shipped history")
	// ErrLocalExists means restore refused to replace local history.
	ErrLocalExists = errors.New("gitship: local git history exists")
	// ErrCorrupt means a bundle is missing or does not match the manifest.
	ErrCorrupt = errors.New("gitship: shipped history is damaged")

	errVerify = errors.New("gitship: uploaded object does not match")

	commitRE = regexp.MustCompile(`^[0-9a-f]{40}$|^[0-9a-f]{64}$`)
	sumRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	branchRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
)

// Entry is one bundle of the chain.
type Entry struct {
	Seq  int    `json:"seq"`
	Head string `json:"head"`
	// Base is the commit the bundle needs; empty for a full bundle.
	Base   string `json:"base,omitempty"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is the ordered chain of bundles; applying them in order gives
// the history up to the last entry's head.
type Manifest struct {
	Version int     `json:"version"`
	Branch  string  `json:"branch"`
	Bundles []Entry `json:"bundles"`
}

func (m Manifest) last() (Entry, bool) {
	if len(m.Bundles) == 0 {
		return Entry{}, false
	}
	return m.Bundles[len(m.Bundles)-1], true
}

// validate checks a manifest read from the store: everything in it becomes
// an object key or a git argument.
func (m Manifest) validate() error {
	bad := func(why string) error { return fmt.Errorf("%w: %s", ErrManifest, why) }
	if m.Version != manifestVersion {
		return bad("version")
	}
	if !branchRE.MatchString(m.Branch) || strings.Contains(m.Branch, "..") || strings.HasSuffix(m.Branch, "/") || strings.HasSuffix(m.Branch, ".lock") {
		return bad("branch")
	}
	if len(m.Bundles) == 0 || len(m.Bundles) > chainLimit {
		return bad("chain length")
	}
	prev := Entry{}
	for i, e := range m.Bundles {
		switch {
		case e.Seq < 1 || (i > 0 && e.Seq <= prev.Seq):
			return bad("sequence")
		case !commitRE.MatchString(e.Head) || !sumRE.MatchString(e.SHA256) || e.Size < 0 || e.Size > bundleLimit:
			return bad("entry")
		case i == 0 && e.Base != "":
			return bad("first bundle needs a base")
		case i > 0 && e.Base != prev.Head:
			return bad("chain link")
		}
		prev = e
	}
	return nil
}

// Options configures Ship and Restore.
type Options struct {
	Store objstore.Store
	Keys  objstore.Keyspace
	// TempDir holds the bundle files while they are written, hashed and
	// uploaded; it must be outside the repository.
	TempDir string
	// MaxChain is the chain length that triggers a compaction; <= 0 means
	// DefaultMaxChain.
	MaxChain int
	// Attempts and Backoff bound the retries of one upload (defaults 3, 2s).
	Attempts int
	Backoff  time.Duration
	// Sleep waits between tries and ends early when ctx is done.
	Sleep func(ctx context.Context, d time.Duration) error
	Log   *slog.Logger
}

// Result describes one Ship or Restore.
type Result struct {
	Head     string
	Noop     bool // nothing new to ship
	Full     bool // the bundle shipped is a full one
	Bytes    int64
	Retries  int
	Bundles  int   // bundles in the chain afterwards (restore: applied)
	Pruned   int   // objects removed after the manifest moved
	PruneErr error // removing them failed; the shipped history is good
}

func (o Options) withDefaults() Options {
	if o.MaxChain <= 0 {
		o.MaxChain = DefaultMaxChain
	}
	if o.Attempts <= 0 {
		o.Attempts = defaultAttempts
	}
	if o.Backoff <= 0 {
		o.Backoff = defaultBackoff
	}
	if o.Sleep == nil {
		o.Sleep = sleepCtx
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return o
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Ship uploads the commits made since the last shipped head as one bundle
// and then moves the manifest. dir is the repository. With rebase, a history
// that does not continue the shipped one replaces it (the notebook's history
// was rewritten on purpose, as an encryption does); without it that case is
// ErrDiverged and the store is untouched.
func Ship(ctx context.Context, o Options, dir string, rebase bool) (Result, error) {
	o = o.withDefaults()
	res, err := o.ship(ctx, dir, rebase)
	switch {
	case err == nil && res.Noop:
		o.Log.DebugContext(ctx, "git history up to date")
	case err == nil:
		o.Log.InfoContext(ctx, "git history shipped", "bytes", res.Bytes, "full", res.Full, "bundles", res.Bundles, "retries", res.Retries, "pruned", res.Pruned)
		if res.PruneErr != nil {
			o.Log.WarnContext(ctx, "git history cleanup incomplete", "reason", Reason(res.PruneErr))
		}
	case errors.Is(err, ErrNoHistory):
		o.Log.DebugContext(ctx, "git history not shipped, no commit yet")
	default:
		o.Log.ErrorContext(ctx, "git history ship failed", "reason", Reason(err), "retries", res.Retries)
	}
	return res, err
}

func (o Options) ship(ctx context.Context, dir string, rebase bool) (Result, error) {
	var res Result
	head, branch, err := git.Head(ctx, dir)
	if errors.Is(err, git.ErrNoHistory) {
		return res, ErrNoHistory
	}
	if err != nil {
		return res, err
	}
	res.Head = head
	m, found, err := o.readManifest(ctx)
	if err != nil && (!rebase || !errors.Is(err, ErrManifest)) {
		return res, err
	}
	if err != nil {
		m, found = Manifest{}, false // a rebase replaces an unusable manifest
	}
	base, full := "", true
	if last, ok := m.last(); found && ok {
		switch {
		case last.Head == head && m.Branch == branch:
			res.Noop, res.Bundles = true, len(m.Bundles)
			return res, nil
		case m.Branch == branch && git.IsAncestor(ctx, dir, last.Head, head):
			if len(m.Bundles) < o.MaxChain {
				base, full = last.Head, false
			}
		case !rebase:
			return res, ErrDiverged
		}
	}
	seq := 1
	if last, ok := m.last(); found && ok {
		seq = last.Seq + 1
	}
	tmp, err := os.MkdirTemp(o.TempDir, ".gitship-")
	if err != nil {
		return res, fmt.Errorf("gitship: temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	file := filepath.Join(tmp, "b.bundle")
	sum, size, err := o.writeBundle(ctx, dir, base, file)
	if err != nil {
		return res, err
	}
	e := Entry{Seq: seq, Head: head, Base: base, Size: size, SHA256: hex.EncodeToString(sum[:])}
	key := o.Keys.GitBundle(e.Seq, e.Head)
	if res.Retries, err = o.putVerified(ctx, key, file, sum, size); err != nil {
		return res, err
	}
	next := Manifest{Version: manifestVersion, Branch: branch, Bundles: []Entry{e}}
	if !full {
		next.Bundles = append(append([]Entry(nil), m.Bundles...), e)
	}
	if err := o.writeManifest(ctx, next); err != nil {
		return res, err
	}
	res.Full, res.Bytes, res.Bundles = full, size, len(next.Bundles)
	res.Pruned, res.PruneErr = o.removeOrphans(ctx, next)
	return res, nil
}

// writeBundle writes the bundle of the commits after base to file and returns
// its hash and size.
func (o Options) writeBundle(ctx context.Context, dir, base, file string) (sum [sha256.Size]byte, size int64, err error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return sum, 0, fmt.Errorf("gitship: %w", err)
	}
	if err := git.BundleRange(ctx, dir, base, f); err != nil {
		_ = f.Close()
		if errors.Is(err, git.ErrNoHistory) {
			return sum, 0, ErrNoHistory
		}
		return sum, 0, err
	}
	if err := f.Close(); err != nil {
		return sum, 0, fmt.Errorf("gitship: %w", err)
	}
	return hashFile(file)
}

func hashFile(path string) (sum [sha256.Size]byte, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return sum, 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	size, err = io.Copy(h, f)
	copy(sum[:], h.Sum(nil))
	return sum, size, err
}

func retryable(err error) bool {
	return errors.Is(err, objstore.ErrUnavailable) || errors.Is(err, objstore.ErrTimeout) || errors.Is(err, errVerify)
}

// putVerified uploads the file and reads it back, trying again after a
// failure that trying again can fix. It returns the number of retries used.
func (o Options) putVerified(ctx context.Context, key, path string, sum [sha256.Size]byte, size int64) (int, error) {
	delay := o.Backoff
	for attempt := 1; ; attempt++ {
		err := o.putOnce(ctx, key, path, sum, size)
		if err == nil {
			return attempt - 1, nil
		}
		if !retryable(err) || attempt >= o.Attempts {
			return attempt - 1, err
		}
		o.Log.WarnContext(ctx, "git history upload try failed, will retry",
			"attempt", attempt, "of", o.Attempts, "reason", Reason(err), "wait", delay)
		if err := o.Sleep(ctx, delay); err != nil {
			return attempt - 1, err
		}
		delay *= 2
	}
}

func (o Options) putOnce(ctx context.Context, key, path string, sum [sha256.Size]byte, size int64) error {
	in, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("gitship: %w", err)
	}
	defer func() { _ = in.Close() }()
	if err := o.Store.Put(ctx, key, in, size); err != nil {
		return err
	}
	r, err := o.Store.Get(ctx, key)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return fmt.Errorf("%w: %w", objstore.ErrUnavailable, err)
	}
	if n != size || !bytes.Equal(h.Sum(nil), sum[:]) {
		return errVerify
	}
	return nil
}

// readManifest returns the manifest in the store; found is false when there
// is none. An unusable one is ErrManifest.
func (o Options) readManifest(ctx context.Context) (m Manifest, found bool, err error) {
	r, err := o.Store.Get(ctx, o.Keys.GitManifest())
	if errors.Is(err, objstore.ErrNotFound) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(io.LimitReader(r, manifestLimit+1))
	if err != nil {
		return m, false, fmt.Errorf("%w: %w", objstore.ErrUnavailable, err)
	}
	if len(b) > manifestLimit {
		return m, false, fmt.Errorf("%w: too large", ErrManifest)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, false, fmt.Errorf("%w: unreadable", ErrManifest)
	}
	if err := m.validate(); err != nil {
		return Manifest{}, false, err
	}
	return m, true, nil
}

// writeManifest replaces the manifest. A single Put is atomic in an object
// store, so a reader sees the old chain or the new one, never a part.
func (o Options) writeManifest(ctx context.Context, m Manifest) error {
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("gitship: %w", err)
	}
	delay := o.Backoff
	for attempt := 1; ; attempt++ {
		err := o.Store.Put(ctx, o.Keys.GitManifest(), bytes.NewReader(b), int64(len(b)))
		if err == nil {
			return nil
		}
		if !retryable(err) || attempt >= o.Attempts {
			return err
		}
		o.Log.WarnContext(ctx, "git history manifest try failed, will retry",
			"attempt", attempt, "of", o.Attempts, "reason", Reason(err), "wait", delay)
		if err := o.Sleep(ctx, delay); err != nil {
			return err
		}
		delay *= 2
	}
}

// removeOrphans deletes the bundles the manifest no longer names: the ones a
// compaction replaced and the ones an interrupted ship left. It runs after
// the manifest moved, so a failure here costs space, never history.
func (o Options) removeOrphans(ctx context.Context, m Manifest) (int, error) {
	keep := map[string]bool{o.Keys.GitManifest(): true}
	for _, e := range m.Bundles {
		keep[o.Keys.GitBundle(e.Seq, e.Head)] = true
	}
	var stale []string
	token := ""
	for {
		p, err := o.Store.List(ctx, o.Keys.GitPrefix(), token, 1000)
		if err != nil {
			return 0, err
		}
		for _, it := range p.Items {
			if !keep[it.Key] && strings.HasSuffix(it.Key, ".bundle") {
				stale = append(stale, it.Key)
			}
		}
		if p.Next == "" {
			break
		}
		token = p.Next
	}
	n := 0
	for _, k := range stale {
		if err := o.Store.Delete(ctx, k); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// CleanStale removes the temporary directories a crashed ship or restore
// left in dir.
func CleanStale(dir string) int {
	n := 0
	for _, pat := range []string{".gitship-*", ".gitrestore-*"} {
		matches, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, m := range matches {
			if os.RemoveAll(m) == nil {
				n++
			}
		}
	}
	return n
}

// Restore rebuilds the history in the repository at dir from the shipped
// bundles. It never replaces local history: dir must have no commit yet
// (ErrLocalExists otherwise). The working files are left to the caller.
func Restore(ctx context.Context, o Options, dir string) (Result, error) {
	o = o.withDefaults()
	res, err := o.restore(ctx, dir)
	switch {
	case err == nil:
		o.Log.InfoContext(ctx, "git history restored", "bundles", res.Bundles, "bytes", res.Bytes)
	case errors.Is(err, ErrLocalExists):
		o.Log.DebugContext(ctx, "git history restore not needed, history exists")
	case errors.Is(err, ErrNoManifest):
		o.Log.DebugContext(ctx, "git history restore skipped, nothing shipped")
	default:
		o.Log.ErrorContext(ctx, "git history restore failed", "reason", Reason(err))
	}
	return res, err
}

func (o Options) restore(ctx context.Context, dir string) (Result, error) {
	var res Result
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		if _, _, err := git.Head(ctx, dir); err == nil {
			return res, ErrLocalExists
		} else if !errors.Is(err, git.ErrNoHistory) {
			return res, err
		}
	}
	m, found, err := o.readManifest(ctx)
	if err != nil {
		return res, err
	}
	if !found {
		return res, ErrNoManifest
	}
	tmp, err := os.MkdirTemp(o.TempDir, ".gitrestore-")
	if err != nil {
		return res, fmt.Errorf("gitship: temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	paths := make([]string, 0, len(m.Bundles))
	for i, e := range m.Bundles {
		p := filepath.Join(tmp, fmt.Sprintf("%06d.bundle", i))
		if err := o.fetchChecked(ctx, e, p); err != nil {
			return res, err
		}
		res.Bytes += e.Size
		paths = append(paths, p)
	}
	if err := git.Init(ctx, dir); err != nil {
		return res, fmt.Errorf("gitship: %w", err)
	}
	if err := git.UnbundleChain(ctx, dir, m.Branch, paths); err != nil {
		if errors.Is(err, git.ErrHistoryExists) {
			return res, ErrLocalExists
		}
		return res, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	last, _ := m.last()
	if head, _, err := git.Head(ctx, dir); err != nil || head != last.Head {
		return res, fmt.Errorf("%w: head does not match the manifest", ErrCorrupt)
	}
	res.Head, res.Bundles = last.Head, len(m.Bundles)
	return res, nil
}

// fetchChecked downloads one bundle to path and compares its size and hash
// with the manifest's.
func (o Options) fetchChecked(ctx context.Context, e Entry, path string) error {
	r, err := o.Store.Get(ctx, o.Keys.GitBundle(e.Seq, e.Head))
	if errors.Is(err, objstore.ErrNotFound) {
		return fmt.Errorf("%w: a bundle is missing", ErrCorrupt)
	}
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("gitship: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, e.Size+1))
	cerr := f.Close()
	if err != nil {
		return fmt.Errorf("%w: %w", objstore.ErrUnavailable, err)
	}
	if cerr != nil {
		return fmt.Errorf("gitship: %w", cerr)
	}
	if n != e.Size || hex.EncodeToString(h.Sum(nil)) != e.SHA256 {
		return fmt.Errorf("%w: a bundle does not match the manifest", ErrCorrupt)
	}
	return nil
}

// Reason is the reason code of an error: a class, never its own text.
func Reason(err error) string {
	for _, c := range []struct {
		err  error
		code string
	}{
		{ErrNoHistory, "no_history"},
		{ErrDiverged, "diverged"},
		{ErrManifest, "bad_manifest"},
		{ErrNoManifest, "no_manifest"},
		{ErrLocalExists, "local_exists"},
		{ErrCorrupt, "corrupt"},
		{errVerify, "verify_failed"},
		{objstore.ErrAccessDenied, "access_denied"},
		{objstore.ErrTimeout, "timeout"},
		{context.DeadlineExceeded, "timeout"},
		{objstore.ErrBadKey, "bad_key"},
		{context.Canceled, "canceled"},
		{objstore.ErrUnavailable, "unavailable"},
	} {
		if errors.Is(err, c.err) {
			return c.code
		}
	}
	return "error"
}
