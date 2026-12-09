package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// Which copy a drill checked.
const (
	SourceLocal   = "local"
	SourceOffsite = "offsite"
)

// Reasons only an offsite drill gives, next to the ones of the local drill.
const (
	// ReasonOffsiteNone: the remote holds no backup of this notebook.
	ReasonOffsiteNone = "no_offsite_backup"
	// ReasonOffsiteManifestMissing: the newest remote backup has files but no
	// manifest (a shipment that did not finish). It is never a pass.
	ReasonOffsiteManifestMissing = "offsite_manifest_missing"
	// ReasonOffsiteObjectMissing: the manifest names a file the remote lacks.
	ReasonOffsiteObjectMissing = "offsite_object_missing"
	// ReasonRemoteError: the remote did not answer (unavailable, timeout).
	ReasonRemoteError = "remote_error"
	// ReasonAccessDenied: the remote refused the credentials.
	ReasonAccessDenied = "access_denied"
)

// ErrDrillTooLarge is a backup over the size the caller allows to download.
var ErrDrillTooLarge = errors.New("restore drill: the offsite backup is too large")

// maxRemoteManifest bounds the manifest read from the remote.
const maxRemoteManifest = 1 << 20

// OffsiteDrillOptions describe a drill of the newest offsite backup.
type OffsiteDrillOptions struct {
	Store  objstore.Store    // only read: List, Head and Get are the only calls
	Keys   objstore.Keyspace // the notebook's own keyspace
	Key    *crypt.Key        // for the backup of an encrypted notebook; may be nil
	Signer *Signer           // verifies a signed manifest; may be nil
	Log    *slog.Logger      // defaults to slog.Default()
	// MaxBytes refuses a backup (bundle plus state) larger than this before
	// downloading anything; <= 0 means no limit.
	MaxBytes int64
}

// OffsiteDrill fetches the newest offsite backup of the notebook into a new
// temporary directory and runs the restore drill on it: the manifest
// signature, the file hashes, the bundle (verify, clone, fsck), the state
// integrity and, for an encrypted notebook, the names. The remote is only
// read, and everything downloaded is removed on every path. The copy is
// ciphertext exactly as stored; it is decrypted only with the key given.
//
// A failed step is a failed check in the report (offsite specific reasons
// are the Reason constants above), never an error, so an unreachable remote
// or an incomplete shipment cannot read as a pass. The error is for what
// stops the drill itself: cancellation, no temporary directory,
// ErrDrillTooLarge. Reasons are codes: no key, URL, bucket or credential
// ever reaches the report or the log.
func OffsiteDrill(ctx context.Context, o OffsiteDrillOptions) (Report, error) {
	start := time.Now()
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	d := &offsiteDrill{ctx: ctx, o: o, log: log, rep: Report{Source: SourceOffsite}, budget: o.MaxBytes}
	rep, err := d.run()
	rep.Source = SourceOffsite
	rep.Millis = time.Since(start).Milliseconds()
	return rep, err
}

type offsiteDrill struct {
	ctx context.Context
	o   OffsiteDrillOptions
	log *slog.Logger
	rep Report
	// budget is what may still be downloaded (MaxBytes > 0); the cap holds
	// whatever the remote says an object weighs.
	budget int64
}

// check records one step; a failure is logged by reason only.
func (d *offsiteDrill) check(name, reason string, since time.Time) bool {
	c := Check{Name: name, Pass: reason == "", Reason: reason, Millis: time.Since(since).Milliseconds()}
	d.rep.Checks = append(d.rep.Checks, c)
	if c.Pass {
		d.log.DebugContext(d.ctx, "offsite restore drill check passed", "check", name, "duration_ms", c.Millis)
	} else {
		d.log.WarnContext(d.ctx, "offsite restore drill check failed", "check", name, "reason", reason, "duration_ms", c.Millis)
	}
	return c.Pass
}

// remoteReason is the reason code of a remote failure; notFound is what a
// missing object means at this step.
func remoteReason(err, notFound error, missing string) string {
	switch {
	case notFound != nil && errors.Is(err, notFound):
		return missing
	case errors.Is(err, objstore.ErrAccessDenied):
		return ReasonAccessDenied
	}
	return ReasonRemoteError
}

func (d *offsiteDrill) run() (Report, error) {
	if err := d.ctx.Err(); err != nil {
		return d.rep, fmt.Errorf("restore drill: %w", err)
	}
	g, ok, err := d.newest()
	if !ok || err != nil {
		return d.rep, err
	}
	staging, err := os.MkdirTemp("", "noteroot-offsite-drill-")
	if err != nil {
		return d.rep, fmt.Errorf("restore drill: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	m, ok, err := d.manifest(g, staging)
	if !ok || err != nil {
		return d.rep, err
	}
	if err := d.sizeLimit(m); err != nil {
		return d.rep, err
	}
	for _, f := range []struct{ kind, name, suffix string }{
		{"bundle", m.BundlePath, "vault.bundle"},
		{"state", m.StatePath, "state.db"},
	} {
		if f.name == "" {
			continue // the local drill reports a manifest without it
		}
		if ok, err := d.download(g, f.kind, f.name, f.suffix, staging); !ok || err != nil {
			if err == nil {
				err = d.cancelled() // a canceled download is not a failed backup
			}
			return d.rep, err
		}
	}
	local, err := Drill(d.ctx, DrillOptions{Dir: staging, Manifest: m, Key: d.o.Key, Signer: d.o.Signer, Log: d.log})
	d.rep.Checks = append(d.rep.Checks, local.Checks...)
	d.rep.Auth, d.rep.Files, d.rep.Names = local.Auth, local.Files, local.Names
	return d.rep, err
}

func (d *offsiteDrill) cancelled() error {
	if err := d.ctx.Err(); err != nil {
		return fmt.Errorf("restore drill: %w", err)
	}
	return nil
}

// newest lists the notebook's backup prefix and picks the newest backup,
// complete or not: an incomplete newest one is a finding, not something to
// step around.
func (d *offsiteDrill) newest() (*offsiteGroup, bool, error) {
	t := time.Now()
	groups, err := OffsiteOptions{Store: d.o.Store, Keys: d.o.Keys}.listGroups(d.ctx)
	if err != nil {
		if cerr := d.cancelled(); cerr != nil {
			return nil, false, cerr
		}
		d.check("offsite-list", remoteReason(err, nil, ""), t)
		return nil, false, nil
	}
	var newest *offsiteGroup
	for _, g := range groups {
		if newest == nil || newest.olderThan(g) {
			newest = g
		}
	}
	if newest == nil {
		d.check("offsite-list", ReasonOffsiteNone, t)
		return nil, false, nil
	}
	d.check("offsite-list", "", t)
	return newest, true, nil
}

func (d *offsiteDrill) manifest(g *offsiteGroup, staging string) (Manifest, bool, error) {
	t := time.Now()
	name := g.names["manifest.json"]
	if name == "" {
		d.check("offsite-manifest", ReasonOffsiteManifestMissing, t)
		return Manifest{}, false, nil
	}
	path := filepath.Join(staging, name)
	if _, err := d.get(name, path, maxRemoteManifest); err != nil {
		if cerr := d.cancelled(); cerr != nil {
			return Manifest{}, false, cerr
		}
		reason := remoteReason(err, objstore.ErrNotFound, ReasonOffsiteManifestMissing)
		if errors.Is(err, errTooBig) {
			reason = ReasonManifestIncomplete
		}
		d.check("offsite-manifest", reason, t)
		return Manifest{}, false, nil
	}
	raw, err := os.ReadFile(path)
	var m Manifest
	if err != nil || json.Unmarshal(raw, &m) != nil || !d.namesOK(g, m) {
		d.check("offsite-manifest", ReasonManifestIncomplete, t)
		return Manifest{}, false, nil
	}
	d.rep.Backup = name
	d.check("offsite-manifest", "", t)
	return m, true, nil
}

// namesOK holds the manifest to the backup's own files: a name that is not
// a file of this backup under this notebook's prefix is never fetched.
func (d *offsiteDrill) namesOK(g *offsiteGroup, m Manifest) bool {
	for _, f := range []struct{ name, suffix string }{{m.BundlePath, "vault.bundle"}, {m.StatePath, "state.db"}} {
		if f.name == "" {
			continue
		}
		match := offsiteName.FindStringSubmatch(f.name)
		if match == nil || match[3] != f.suffix || groupID(match) != g.id {
			return false
		}
	}
	return true
}

// sizeLimit refuses a backup over MaxBytes before downloading it.
func (d *offsiteDrill) sizeLimit(m Manifest) error {
	if d.o.MaxBytes <= 0 {
		return nil
	}
	var total int64
	for _, name := range []string{m.BundlePath, m.StatePath} {
		if name == "" {
			continue
		}
		cctx, cancel := context.WithTimeout(d.ctx, objstore.DefaultWriteTimeout)
		info, err := d.o.Store.Head(cctx, d.o.Keys.BackupPrefix()+name)
		cancel()
		if err == nil {
			total += info.Size
		}
	}
	if total > d.o.MaxBytes {
		return ErrDrillTooLarge
	}
	return nil
}

func (d *offsiteDrill) download(g *offsiteGroup, kind, name, suffix, staging string) (bool, error) {
	t := time.Now()
	if g.names[suffix] != name {
		// the manifest names a file the remote listing does not have
		d.check("offsite-"+kind, ReasonOffsiteObjectMissing, t)
		return false, nil
	}
	limit := int64(-1)
	if d.o.MaxBytes > 0 {
		limit = max(d.budget, 0)
	}
	n, err := d.get(name, filepath.Join(staging, name), limit)
	if err != nil {
		if cerr := d.cancelled(); cerr != nil {
			return false, cerr
		}
		if errors.Is(err, errTooBig) {
			return false, ErrDrillTooLarge // whatever the listing or Head said
		}
		d.check("offsite-"+kind, remoteReason(err, objstore.ErrNotFound, ReasonOffsiteObjectMissing), t)
		return false, nil
	}
	d.budget -= n
	d.check("offsite-"+kind, "", t)
	return true, nil
}

var errTooBig = errors.New("backup: remote object larger than allowed")

// get streams one object of the notebook's backup prefix into path (0600)
// and returns its size. limit >= 0 caps the bytes written (errTooBig past
// it, whatever size the remote declared); a negative limit is no cap. The
// key is built from the validated name only.
func (d *offsiteDrill) get(name, path string, limit int64) (int64, error) {
	rc, err := d.o.Store.Get(d.ctx, d.o.Keys.BackupPrefix()+name)
	if err != nil {
		return 0, classify(err)
	}
	defer func() { _ = rc.Close() }()
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("restore drill: %w", err)
	}
	var src io.Reader = rc
	if limit >= 0 {
		src = io.LimitReader(rc, limit+1)
	}
	n, err := io.Copy(out, src)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, classify(err)
	}
	if limit >= 0 && n > limit {
		return n, errTooBig
	}
	return n, nil
}
