// Package platsnap snapshots a notebook's platform.db to the object store and
// restores it on a fresh disk (ticket #230).
//
// platform.db holds the plugin key-value store, secrets, the audit log and
// tokens. Unlike index.db and state.db it cannot be rebuilt (ADR 0002), so
// under the S3-primary design it is shipped as sealed snapshots:
//
//   - the copy is made with VACUUM INTO, which is consistent for a live WAL
//     database (a raw file copy is not);
//   - the copy is sealed with a server-held key before it leaves the machine,
//     because secrets sit in platform.db in plain text;
//   - an upload is read back and compared before older snapshots are pruned,
//     so a failed upload leaves the previous snapshots untouched;
//   - restore only ever fills a missing platform.db and skips a snapshot that
//     does not decrypt or does not pass an integrity check.
//
// Logs carry reason codes and counts, never error text, keys or content.
package platsnap

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"noteroot/internal/backup"
	"noteroot/internal/crypt"
	"noteroot/internal/objstore"

	_ "modernc.org/sqlite"
)

const (
	// DefaultKeep is how many snapshots are kept when Options.Keep is unset.
	DefaultKeep = 8

	defaultAttempts = 3
	defaultBackoff  = 2 * time.Second

	namePrefix  = "snapshot-"
	nameSuffix  = ".db"
	stampLayout = "20060102T150405.000Z"

	keyInfo = "noteroot platform.db snapshot v1"
)

// maxRestoreBytes caps what one snapshot may decrypt to on restore, so a
// hostile or damaged store cannot fill the disk. A platform.db is key-value
// data, audit rows and tokens, far under this. A variable only for tests.
var maxRestoreBytes int64 = 2 << 30

var (
	// ErrNoSource means there is no platform.db to snapshot.
	ErrNoSource = errors.New("platsnap: no platform.db to snapshot")
	// ErrLocalExists means restore refused to replace an existing platform.db.
	ErrLocalExists = errors.New("platsnap: platform.db exists locally")
	// ErrNoSnapshot means the store holds no snapshot.
	ErrNoSnapshot = errors.New("platsnap: no snapshot in the store")
	// ErrNoValidSnapshot means the store holds snapshots but none decrypts
	// and passes the integrity check.
	ErrNoValidSnapshot = errors.New("platsnap: no valid snapshot in the store")

	errVerify = errors.New("platsnap: uploaded snapshot does not match")
)

// Options configures Snapshot and Restore.
type Options struct {
	Store objstore.Store
	Keys  objstore.Keyspace
	Key   crypt.Key
	// Keep is the number of snapshots kept; <= 0 means DefaultKeep.
	Keep int
	// Attempts and Backoff bound the retries of one upload (defaults 3, 2s).
	Attempts int
	Backoff  time.Duration
	Now      func() time.Time
	// Sleep waits between tries and ends early when ctx is done.
	Sleep func(ctx context.Context, d time.Duration) error
	Log   *slog.Logger
}

// Result describes one Snapshot or Restore.
type Result struct {
	Key      string // the object written or restored
	Size     int64  // the sealed size
	Retries  int
	Kept     int   // snapshots left after pruning
	Pruned   int   // snapshots removed
	PruneErr error // pruning failed; the snapshot itself is good
	Skipped  int   // restore: newer snapshots passed over as unusable
}

// DeriveKey derives the snapshot sealing key from a server-held secret. The
// purpose label keeps it separate from every other use of the secret.
func DeriveKey(secret []byte) (crypt.Key, error) {
	var k crypt.Key
	b, err := hkdf.Key(sha256.New, secret, nil, keyInfo, len(k))
	if err != nil {
		return crypt.Key{}, fmt.Errorf("platsnap: derive key: %w", err)
	}
	copy(k[:], b)
	for i := range b {
		b[i] = 0
	}
	return k, nil
}

func (o Options) withDefaults() Options {
	if o.Keep <= 0 {
		o.Keep = DefaultKeep
	}
	if o.Attempts <= 0 {
		o.Attempts = defaultAttempts
	}
	if o.Backoff <= 0 {
		o.Backoff = defaultBackoff
	}
	if o.Now == nil {
		o.Now = time.Now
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

// Snapshot uploads a sealed, consistent copy of the database at src, then
// prunes snapshots beyond the retention.
func Snapshot(ctx context.Context, o Options, src string) (Result, error) {
	o = o.withDefaults()
	res, err := snapshot(ctx, o, src)
	if err != nil {
		o.Log.ErrorContext(ctx, "platform snapshot failed", "reason", Reason(err), "retries", res.Retries)
		return res, err
	}
	o.Log.InfoContext(ctx, "platform snapshot uploaded", "bytes", res.Size, "retries", res.Retries, "kept", res.Kept, "pruned", res.Pruned)
	if res.PruneErr != nil {
		o.Log.WarnContext(ctx, "platform snapshot prune incomplete", "reason", Reason(res.PruneErr))
	}
	return res, nil
}

func snapshot(ctx context.Context, o Options, src string) (Result, error) {
	var res Result
	if _, err := os.Stat(src); err != nil {
		return res, ErrNoSource
	}
	tmp, err := os.MkdirTemp(filepath.Dir(src), ".platsnap-")
	if err != nil {
		return res, fmt.Errorf("platsnap: temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	plain := filepath.Join(tmp, "copy.db")
	if err := backup.VacuumInto(ctx, src, plain); err != nil {
		return res, fmt.Errorf("platsnap: copy: %w", err)
	}
	if _, err := crypt.ConvertFile(plain, o.Key, true); err != nil {
		return res, fmt.Errorf("platsnap: seal: %w", err)
	}
	sum, size, err := hashFile(plain)
	if err != nil {
		return res, fmt.Errorf("platsnap: read sealed copy: %w", err)
	}
	name := namePrefix + o.Now().UTC().Format(stampLayout) + nameSuffix
	key, err := o.Keys.PlatformSnapshot(name)
	if err != nil {
		return res, err
	}
	res.Key, res.Size = key, size
	if res.Retries, err = o.putVerified(ctx, key, plain, sum, size); err != nil {
		return res, err
	}
	res.Kept, res.Pruned, res.PruneErr = o.prune(ctx, key)
	return res, nil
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
// The sealed copy is streamed, never held in memory.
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
		o.Log.WarnContext(ctx, "platform snapshot try failed, will retry",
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
		return fmt.Errorf("platsnap: %w", err)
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

// names lists the snapshot object keys, oldest first.
func (o Options) names(ctx context.Context) ([]string, error) {
	var keys []string
	token := ""
	for {
		p, err := o.Store.List(ctx, o.Keys.PlatformPrefix(), token, 1000)
		if err != nil {
			return nil, err
		}
		for _, it := range p.Items {
			base := strings.TrimPrefix(it.Key, o.Keys.PlatformPrefix())
			if strings.HasPrefix(base, namePrefix) && strings.HasSuffix(base, nameSuffix) && !strings.Contains(base, "/") {
				keys = append(keys, it.Key)
			}
		}
		if p.Next == "" {
			break
		}
		token = p.Next
	}
	sort.Strings(keys) // the stamp sorts as time
	return keys, nil
}

// prune removes the oldest snapshots beyond the retention, never the one
// just written (protect), whatever the clocks say. It runs only after a
// verified upload, so a failed one never shrinks the set.
func (o Options) prune(ctx context.Context, protect string) (kept, pruned int, err error) {
	keys, err := o.names(ctx)
	if err != nil {
		return 0, 0, err
	}
	kept = len(keys)
	for _, k := range keys {
		if kept <= o.Keep {
			break
		}
		if k == protect {
			continue
		}
		if derr := o.Store.Delete(ctx, k); derr != nil {
			return kept, pruned, derr
		}
		pruned++
		kept--
	}
	return kept, pruned, nil
}

// CleanStale removes the temporary directories a crashed snapshot or restore
// left in dir; they may hold an unsealed copy.
func CleanStale(dir string) int {
	n := 0
	for _, pat := range []string{".platsnap-*", ".platrestore-*"} {
		matches, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, m := range matches {
			if os.RemoveAll(m) == nil {
				n++
			}
		}
	}
	return n
}

// Restore writes the newest valid snapshot to dst. It never replaces an
// existing file: dst must be missing (a fresh disk). A snapshot that does
// not decrypt or fails the integrity check is skipped for the next older one.
func Restore(ctx context.Context, o Options, dst string) (Result, error) {
	o = o.withDefaults()
	res, err := restore(ctx, o, dst)
	switch {
	case err == nil:
		o.Log.InfoContext(ctx, "platform snapshot restored", "bytes", res.Size, "skipped", res.Skipped)
	case errors.Is(err, ErrLocalExists):
		o.Log.DebugContext(ctx, "platform restore not needed, platform.db exists")
	default:
		if errors.Is(err, ErrNoValidSnapshot) {
			// Most often the backup signing key is not the one that sealed them.
			o.Log.ErrorContext(ctx, "platform restore failed: no snapshot opens with this backup signing key or passes the check", "reason", Reason(err), "skipped", res.Skipped)
			break
		}
		o.Log.ErrorContext(ctx, "platform restore failed", "reason", Reason(err), "skipped", res.Skipped)
	}
	return res, err
}

func restore(ctx context.Context, o Options, dst string) (Result, error) {
	var res Result
	if _, err := os.Lstat(dst); err == nil {
		return res, ErrLocalExists
	}
	keys, err := o.names(ctx)
	if err != nil {
		return res, err
	}
	if len(keys) == 0 {
		return res, ErrNoSnapshot
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return res, fmt.Errorf("platsnap: %w", err)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), ".platrestore-")
	if err != nil {
		return res, fmt.Errorf("platsnap: temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	for i := len(keys) - 1; i >= 0; i-- {
		out := filepath.Join(tmp, fmt.Sprintf("restored-%d.db", i))
		size, err := o.fetchValid(ctx, keys[i], out)
		if err != nil {
			if errors.Is(err, objstore.ErrUnavailable) || errors.Is(err, objstore.ErrTimeout) ||
				errors.Is(err, objstore.ErrAccessDenied) || ctx.Err() != nil {
				return res, err // not a bad snapshot: the store could not be read
			}
			res.Skipped++
			o.Log.WarnContext(ctx, "platform snapshot skipped, not usable", "reason", Reason(err))
			continue
		}
		_ = os.Remove(dst + "-wal")
		_ = os.Remove(dst + "-shm")
		if err := os.Rename(out, dst); err != nil {
			return res, fmt.Errorf("platsnap: place restored file: %w", err)
		}
		res.Key, res.Size = keys[i], size
		return res, nil
	}
	return res, ErrNoValidSnapshot
}

var errBadSnapshot = errors.New("platsnap: snapshot is not usable")

// fetchValid downloads one snapshot, decrypts it to out and checks it.
func (o Options) fetchValid(ctx context.Context, key, out string) (int64, error) {
	r, err := o.Store.Get(ctx, key)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return 0, errBadSnapshot
		}
		return 0, err
	}
	defer func() { _ = r.Close() }()
	cr, err := crypt.NewReader(r, o.Key)
	if err != nil {
		return 0, classifyRead(err)
	}
	f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return 0, fmt.Errorf("platsnap: %w", err)
	}
	n, err := io.Copy(f, io.LimitReader(cr, maxRestoreBytes+1))
	cerr := f.Close()
	if err != nil {
		return 0, classifyRead(err)
	}
	if n > maxRestoreBytes {
		return 0, errBadSnapshot
	}
	if cerr != nil {
		return 0, fmt.Errorf("platsnap: %w", cerr)
	}
	if !integrityOK(ctx, out) {
		return 0, errBadSnapshot
	}
	return n, nil
}

// classifyRead maps a failure while reading a snapshot: a store failure
// stays one, anything else (wrong key, corruption, truncation) marks the
// snapshot unusable.
func classifyRead(err error) error {
	if errors.Is(err, objstore.ErrUnavailable) || errors.Is(err, objstore.ErrTimeout) || errors.Is(err, context.Canceled) {
		return err
	}
	return errBadSnapshot
}

func integrityOK(ctx context.Context, path string) bool {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return false
	}
	defer func() { _ = db.Close() }()
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return false
	}
	return res == "ok"
}

// Reason is the reason code of an error: a class, never its own text.
func Reason(err error) string {
	for _, c := range []struct {
		err  error
		code string
	}{
		{ErrNoSource, "no_source"},
		{ErrLocalExists, "local_exists"},
		{ErrNoSnapshot, "no_snapshot"},
		{ErrNoValidSnapshot, "no_valid_snapshot"},
		{errBadSnapshot, "unusable"},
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
