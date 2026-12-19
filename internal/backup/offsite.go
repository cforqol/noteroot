package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// ErrRemoteMismatch means the copy read back from the remote store differs
// from the local backup, or is missing: the upload is not trusted.
var ErrRemoteMismatch = errors.New("backup: the remote copy does not match the manifest")

// Retention is how many offsite backups are kept: the newest backup of each
// of the last Daily calendar days (UTC) and of each of the last Weekly
// calendar weeks (ISO, Monday first) that have a backup. A backup that is
// both counts once.
type Retention struct{ Daily, Weekly int }

// DefaultRetention is 7 daily and 4 weekly backups.
var DefaultRetention = Retention{Daily: 7, Weekly: 4}

func (r Retention) orDefault() Retention {
	if r.Daily <= 0 && r.Weekly <= 0 {
		return DefaultRetention
	}
	return r
}

const (
	defaultOffsiteAttempts = 3
	defaultOffsiteBackoff  = 2 * time.Second
)

// OffsiteOptions describe where and how a backup is shipped.
type OffsiteOptions struct {
	// Store is the S3 compatible remote; Keys is the notebook's keyspace in
	// it, built from the store id (#228), so a backup is attributable to one
	// store and one notebook and never mixed with another.
	Store objstore.Store
	Keys  objstore.Keyspace
	// Retention defaults to DefaultRetention.
	Retention Retention
	// Attempts is the tries per file (default 3); Backoff the wait before
	// the second try (default 2s), doubled each time after.
	Attempts int
	Backoff  time.Duration
	// Sleep waits between tries and ends early when ctx is done; nil uses a
	// timer. A test replaces it.
	Sleep func(ctx context.Context, d time.Duration) error
	Log   *slog.Logger
}

// OffsiteResult reports one shipment.
type OffsiteResult struct {
	Uploaded int // files written and verified
	Retries  int // extra tries over all files
	Kept     int // backups left offsite after pruning
	Pruned   int // backups removed by this run
	// PruneErr is why pruning could not finish. The upload itself is good;
	// the leftovers are removed by the next successful upload.
	PruneErr error
}

// offsiteName matches the objects a backup writes: <stamp>[-N]-<kind>. Only
// names of this scheme are ever listed as backups or deleted.
var offsiteName = regexp.MustCompile(`^(\d{8}T\d{6}Z)(?:-(\d+))?-(manifest\.json|vault\.bundle|state\.db)$`)

type shipFile struct{ kind, name, path, sha string }

// ShipOffsite uploads a saved backup (its bundle, state snapshot and, last,
// its manifest) to the remote store and checks each remote copy against the
// manifest hashes. The files are shipped exactly as they sit on disk, so the
// backup of an encrypted notebook leaves as the ciphertext it is. A failed
// try is repeated with a growing wait; after the last try the error is
// returned and nothing is pruned. Only after every file is verified are old
// backups pruned (see Retention); a prune failure is reported in the result,
// never as an upload failure.
//
// Errors and logs name the operation and a reason class only: the remote's
// own error text can hold a URL or a signature and is dropped.
func ShipOffsite(ctx context.Context, o OffsiteOptions, dir string, m Manifest, manifestPath string) (OffsiteResult, error) {
	o = o.withDefaults()
	files, err := planShip(dir, m, manifestPath)
	if err != nil {
		return OffsiteResult{}, err
	}
	var res OffsiteResult
	for _, f := range files {
		retries, err := o.putVerified(ctx, f)
		res.Retries += retries
		if err != nil {
			o.Log.ErrorContext(ctx, "offsite backup failed", "file", f.kind, "retries", retries, "reason", reasonOf(err))
			return res, fmt.Errorf("offsite backup %s: %w", f.kind, err)
		}
		res.Uploaded++
	}
	o.Log.InfoContext(ctx, "offsite backup verified", "files", res.Uploaded, "retries", res.Retries)
	res.Kept, res.Pruned, res.PruneErr = o.prune(ctx, filepath.Base(manifestPath))
	if res.PruneErr != nil {
		o.Log.WarnContext(ctx, "offsite backup prune incomplete", "pruned", res.Pruned, "reason", reasonOf(res.PruneErr))
	}
	return res, nil
}

func (o OffsiteOptions) withDefaults() OffsiteOptions {
	o.Retention = o.Retention.orDefault()
	if o.Attempts <= 0 {
		o.Attempts = defaultOffsiteAttempts
	}
	if o.Backoff <= 0 {
		o.Backoff = defaultOffsiteBackoff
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

// planShip checks the names and the local files first, so a bad manifest
// fails before anything leaves the machine. The manifest goes last: a backup
// exists offsite only once its manifest does.
func planShip(dir string, m Manifest, manifestPath string) ([]shipFile, error) {
	var files []shipFile
	add := func(kind, name, sha, suffix string) error {
		if name == "" {
			return nil
		}
		g := offsiteName.FindStringSubmatch(name)
		if g == nil || g[3] != suffix || sha == "" {
			return fmt.Errorf("offsite backup: the %s is not named or hashed like a backup file", kind)
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("offsite backup: the %s is missing", kind)
		}
		files = append(files, shipFile{kind: kind, name: name, path: p, sha: sha})
		return nil
	}
	if err := add("bundle", m.BundlePath, m.BundleSHA, "vault.bundle"); err != nil {
		return nil, err
	}
	if err := add("state", m.StatePath, m.StateSHA, "state.db"); err != nil {
		return nil, err
	}
	sum, err := sha256File(manifestPath)
	if err != nil {
		return nil, errors.New("offsite backup: the manifest is missing")
	}
	if err := add("manifest", filepath.Base(manifestPath), sum, "manifest.json"); err != nil {
		return nil, err
	}
	if len(files) < 2 {
		return nil, errors.New("offsite backup: nothing to ship")
	}
	return files, nil
}

// putVerified writes one file and reads it back, trying again on a failure
// that trying again can fix. It returns the number of retries used.
func (o OffsiteOptions) putVerified(ctx context.Context, f shipFile) (int, error) {
	delay := o.Backoff
	for attempt := 1; ; attempt++ {
		err := o.putOnce(ctx, f)
		if err == nil {
			return attempt - 1, nil
		}
		if !retryable(err) || attempt >= o.Attempts {
			return attempt - 1, err
		}
		o.Log.WarnContext(ctx, "offsite backup try failed, will retry",
			"file", f.kind, "attempt", attempt, "of", o.Attempts, "reason", reasonOf(err), "wait", delay)
		if err := o.Sleep(ctx, delay); err != nil {
			return attempt - 1, classify(err)
		}
		delay *= 2
	}
}

func (o OffsiteOptions) putOnce(ctx context.Context, f shipFile) error {
	key, err := o.Keys.Backup(f.name)
	if err != nil {
		return err
	}
	in, err := os.Open(f.path)
	if err != nil {
		return errLocal
	}
	defer func() { _ = in.Close() }()
	fi, err := in.Stat()
	if err != nil {
		return errLocal
	}
	if err := o.Store.Put(ctx, key, in, fi.Size()); err != nil {
		return classify(err)
	}
	rc, err := o.Store.Get(ctx, key)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return ErrRemoteMismatch
		}
		return classify(err)
	}
	defer func() { _ = rc.Close() }()
	got, err := sha256Reader(rc)
	if err != nil {
		return classify(err)
	}
	if got != f.sha {
		return ErrRemoteMismatch
	}
	o.Log.DebugContext(ctx, "offsite backup file verified", "file", f.kind, "bytes", fi.Size())
	return nil
}

// errLocal is a failure on this machine (the file vanished): trying the
// remote again cannot help.
var errLocal = errors.New("backup: the local file cannot be read")

// classify reduces a remote error to its bare class, dropping any text the
// remote or the transport put around it.
func classify(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, objstore.ErrAccessDenied):
		return objstore.ErrAccessDenied
	case errors.Is(err, objstore.ErrBadKey):
		return objstore.ErrBadKey
	case errors.Is(err, objstore.ErrNotFound):
		return objstore.ErrNotFound
	case errors.Is(err, objstore.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return objstore.ErrTimeout
	case errors.Is(err, ErrRemoteMismatch):
		return ErrRemoteMismatch
	case errors.Is(err, errLocal):
		return errLocal
	}
	return objstore.ErrUnavailable
}

func retryable(err error) bool {
	for _, no := range []error{context.Canceled, objstore.ErrAccessDenied, objstore.ErrBadKey, errLocal} {
		if errors.Is(err, no) {
			return false
		}
	}
	return true
}

func reasonOf(err error) string {
	switch classify(err) {
	case context.Canceled:
		return "canceled"
	case objstore.ErrAccessDenied:
		return "access denied"
	case objstore.ErrBadKey:
		return "bad key"
	case objstore.ErrNotFound:
		return "not found"
	case objstore.ErrTimeout:
		return "timeout"
	case ErrRemoteMismatch:
		return "remote copy mismatch"
	case errLocal:
		return "local file unreadable"
	}
	return "unavailable"
}

// offsiteGroup is the objects of one backup in the remote listing.
type offsiteGroup struct {
	id    string // <stamp>[-N]
	at    time.Time
	seq   int // N of a same-second suffix; 0 for none
	names map[string]string
}

func (g *offsiteGroup) complete() bool { return g.names["manifest.json"] != "" }

func (g *offsiteGroup) olderThan(o *offsiteGroup) bool {
	if !g.at.Equal(o.at) {
		return g.at.Before(o.at)
	}
	return g.seq < o.seq
}

// prune lists this notebook's backup objects and removes the ones outside
// the retention, only those named like backups under this notebook's own
// backup prefix. The backup just shipped is always kept; an incomplete older
// backup (an upload that died before its manifest) is a leftover and goes.
func (o OffsiteOptions) prune(ctx context.Context, shippedManifest string) (kept, pruned int, err error) {
	groups, err := o.listGroups(ctx)
	if err != nil {
		return 0, 0, err
	}
	shipped := offsiteName.FindStringSubmatch(shippedManifest)
	var all []*offsiteGroup
	for _, g := range groups {
		all = append(all, g)
	}
	sort.Slice(all, func(i, j int) bool { return all[j].olderThan(all[i]) }) // newest first

	keep := map[string]bool{}
	if shipped != nil {
		keep[groupID(shipped)] = true
	}
	days, weeks := map[string]bool{}, map[string]bool{}
	for _, g := range all {
		if !g.complete() {
			continue
		}
		day := g.at.Format("2006-01-02")
		if !days[day] && len(days) < o.Retention.Daily {
			days[day] = true
			keep[g.id] = true
		}
		y, w := g.at.ISOWeek()
		week := strconv.Itoa(y) + "-" + strconv.Itoa(w)
		if !weeks[week] && len(weeks) < o.Retention.Weekly {
			weeks[week] = true
			keep[g.id] = true
		}
	}

	var errs []error
	for _, g := range all {
		switch {
		case keep[g.id]:
			kept++
			continue
		case !g.complete() && !o.olderThanShipped(g, groups, shipped):
			continue // not ours to judge
		}
		if derr := o.deleteGroup(ctx, g); derr != nil {
			errs = append(errs, derr)
			continue
		}
		pruned++
	}
	o.Log.InfoContext(ctx, "offsite backup retention applied", "kept", kept, "pruned", pruned, "failed", len(errs))
	return kept, pruned, errors.Join(errs...)
}

func (o OffsiteOptions) olderThanShipped(g *offsiteGroup, groups map[string]*offsiteGroup, shipped []string) bool {
	if shipped == nil {
		return false
	}
	s := groups[groupID(shipped)]
	return s != nil && g.olderThan(s)
}

func groupID(match []string) string {
	if match[2] == "" {
		return match[1]
	}
	return match[1] + "-" + match[2]
}

func (o OffsiteOptions) listGroups(ctx context.Context) (map[string]*offsiteGroup, error) {
	prefix := o.Keys.BackupPrefix()
	groups := map[string]*offsiteGroup{}
	token := ""
	for {
		page, err := o.Store.List(ctx, prefix, token, 1000)
		if err != nil {
			return nil, classify(err)
		}
		for _, it := range page.Items {
			if o.Keys.Owns(it.Key) != nil || len(it.Key) <= len(prefix) {
				continue
			}
			name := it.Key[len(prefix):]
			g := offsiteName.FindStringSubmatch(name)
			if g == nil {
				continue // not a backup object: never touched
			}
			at, err := time.Parse("20060102T150405Z", g[1])
			if err != nil {
				continue
			}
			id := groupID(g)
			grp := groups[id]
			if grp == nil {
				seq := 0
				if g[2] != "" {
					seq, _ = strconv.Atoi(g[2])
				}
				grp = &offsiteGroup{id: id, at: at, seq: seq, names: map[string]string{}}
				groups[id] = grp
			}
			grp.names[g[3]] = name
		}
		if page.Next == "" {
			return groups, nil
		}
		token = page.Next
	}
}

// deleteGroup removes the manifest first, so a half deleted backup never
// looks complete, then the files.
func (o OffsiteOptions) deleteGroup(ctx context.Context, g *offsiteGroup) error {
	var errs []error
	for _, kind := range []string{"manifest.json", "vault.bundle", "state.db"} {
		name := g.names[kind]
		if name == "" {
			continue
		}
		// The name matched offsiteName when listed, so it is one segment of
		// the backup scheme under this notebook's own prefix.
		if err := o.Store.Delete(ctx, o.Keys.BackupPrefix()+name); err != nil {
			errs = append(errs, classify(err))
			if kind == "manifest.json" {
				break // leave the files: the backup is still whole
			}
		}
	}
	return errors.Join(errs...)
}

// PurgePlaintext removes every offsite backup of the notebook that holds a
// data file which is not ciphertext, whatever its age and whatever the
// retention says. It is for a notebook that was just encrypted: the backups
// taken while it was plain stay readable in the store otherwise. A backup is
// judged by the first bytes of its objects, so the clock plays no part.
// A backup that cannot be read is kept and reported: the caller retries.
func PurgePlaintext(ctx context.Context, o OffsiteOptions) (pruned int, err error) {
	o = o.withDefaults()
	groups, err := o.listGroups(ctx)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, g := range groups {
		plain, perr := o.holdsPlaintext(ctx, g)
		if perr != nil {
			errs = append(errs, perr)
			continue
		}
		if !plain {
			continue
		}
		if derr := o.deleteGroup(ctx, g); derr != nil {
			errs = append(errs, derr)
			continue
		}
		pruned++
	}
	o.Log.InfoContext(ctx, "offsite plaintext backups purged", "pruned", pruned, "failed", len(errs))
	return pruned, errors.Join(errs...)
}

// holdsPlaintext reports whether a data object of g is not ciphertext.
func (o OffsiteOptions) holdsPlaintext(ctx context.Context, g *offsiteGroup) (bool, error) {
	for _, kind := range []string{"vault.bundle", "state.db"} {
		name := g.names[kind]
		if name == "" {
			continue
		}
		rc, err := o.Store.Get(ctx, o.Keys.BackupPrefix()+name)
		if err != nil {
			if errors.Is(err, objstore.ErrNotFound) {
				continue // gone meanwhile
			}
			return false, classify(err)
		}
		head := make([]byte, 16)
		n, rerr := io.ReadFull(rc, head)
		_ = rc.Close()
		if rerr != nil && !errors.Is(rerr, io.ErrUnexpectedEOF) && !errors.Is(rerr, io.EOF) {
			return false, classify(rerr)
		}
		if !crypt.IsEncrypted(head[:n]) {
			return true, nil
		}
	}
	return false, nil
}
