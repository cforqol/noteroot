package objstore

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Key scheme (ADR 0007):
//
//	<store>/<notebook>/vault/<ab>/<id>
//	<store>/<notebook>/trash/<id>
//	<store>/<notebook>/drafts/<id>
//	<store>/<notebook>/blobs/<sha>
//	<store>/<notebook>/git/<seq>-<head>.bundle and git/manifest
//	<store>/<notebook>/backups/<stamp>-{manifest.json,vault.bundle,state.db}
//	<store>/.noteroot-store            (marker, #228)
//
// A Keyspace is the only way to build a key for a notebook, and Owns
// checks a key before it is used, so one notebook cannot address
// another's prefix.

var segmentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

var shaRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Keyspace builds the keys of one notebook in one store.
type Keyspace struct{ store, notebook string }

// NewKeyspace validates both ids (one path segment each) and returns the
// keyspace.
func NewKeyspace(store, notebook string) (Keyspace, error) {
	for _, s := range []string{store, notebook} {
		if !segmentRE.MatchString(s) || strings.Contains(s, "..") {
			return Keyspace{}, fmt.Errorf("%w: invalid id", ErrBadKey)
		}
	}
	return Keyspace{store: store, notebook: notebook}, nil
}

// Prefix is the notebook's prefix, with a trailing slash so that notebook
// "a" never covers notebook "a2".
func (k Keyspace) Prefix() string { return k.store + "/" + k.notebook + "/" }

// BlobPrefix is the prefix every attachment blob of the notebook has.
func (k Keyspace) BlobPrefix() string { return k.Prefix() + "blobs/" }

// Blob returns the key of an attachment by its sha256 (hex). The sha is
// not validated here; use BlobKey for untrusted input.
func (k Keyspace) Blob(sha string) string { return k.BlobPrefix() + sha }

// BlobKey is Blob for untrusted input: the sha must be 64 lowercase hex.
func (k Keyspace) BlobKey(sha string) (string, error) {
	if !shaRE.MatchString(sha) {
		return "", fmt.Errorf("%w: invalid sha", ErrBadKey)
	}
	return k.Blob(sha), nil
}

// Vault returns the key of a note object (ab = first two hex of id).
func (k Keyspace) Vault(ab, id string) string { return k.VaultPrefix() + ab + "/" + id }

// VaultPath returns the key of a note in a plain notebook: the vault-relative
// path under the vault prefix, each segment percent-encoded so that spaces,
// unicode and reserved characters survive every backend, and so that two
// distinct paths never share a key ("a b.md" and "a%20b.md" differ).
func (k Keyspace) VaultPath(rel string) (string, error) {
	if strings.ContainsAny(rel, "\\\x00\n\r") {
		return "", fmt.Errorf("%w: invalid path", ErrBadKey)
	}
	segs := strings.Split(rel, "/")
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: invalid path", ErrBadKey)
		}
		segs[i] = url.PathEscape(seg)
	}
	key := k.VaultPrefix() + strings.Join(segs, "/")
	if err := ValidKey(key); err != nil {
		return "", err
	}
	return key, nil
}

// VaultPrefix is the prefix every note object of the notebook has.
func (k Keyspace) VaultPrefix() string { return k.Prefix() + "vault/" }

// TrashPrefix is the prefix every trash entry of the notebook has.
func (k Keyspace) TrashPrefix() string { return k.Prefix() + "trash/" }

// DraftPrefix is the prefix every draft of the notebook has.
func (k Keyspace) DraftPrefix() string { return k.Prefix() + "drafts/" }

// Draft returns the key of a draft.
func (k Keyspace) Draft(id string) string { return k.DraftPrefix() + id }

// Trash returns the key of a trash entry.
func (k Keyspace) Trash(id string) string { return k.TrashPrefix() + id }

// TrashObject returns the key of the trashed note called name, the name the
// trash listing reports (a flattened note path in a plain notebook, an id in
// an opaque one). The name is one segment, percent-encoded so that spaces and
// unicode survive every backend.
func (k Keyspace) TrashObject(name string) (string, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00\n\r") {
		return "", fmt.Errorf("%w: invalid trash name", ErrBadKey)
	}
	key := k.TrashPrefix() + url.PathEscape(name)
	if err := ValidKey(key); err != nil {
		return "", err
	}
	return key, nil
}

// TrashRecord returns the key of the record (sidecar) of the trashed note
// called name. Trash names end in .md (or .md-N for entries of older
// versions) or are ids, so a record, which ends in .json, never collides
// with another entry.
func (k Keyspace) TrashRecord(name string) (string, error) {
	key, err := k.TrashObject(name)
	if err != nil {
		return "", err
	}
	return key + ".json", nil
}

// BackupPrefix is the prefix every offsite backup object of the notebook has.
func (k Keyspace) BackupPrefix() string { return k.Prefix() + "backups/" }

// Backup returns the key of the offsite backup object called name (one path
// segment: <stamp>-manifest.json, <stamp>-vault.bundle or <stamp>-state.db).
func (k Keyspace) Backup(name string) (string, error) {
	if !segmentRE.MatchString(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("%w: invalid backup name", ErrBadKey)
	}
	return k.BackupPrefix() + name, nil
}

// PlatformPrefix is the prefix every platform.db snapshot of the notebook has.
func (k Keyspace) PlatformPrefix() string { return k.Prefix() + "platform/" }

// PlatformSnapshot returns the key of the platform.db snapshot called name
// (one path segment).
func (k Keyspace) PlatformSnapshot(name string) (string, error) {
	if !segmentRE.MatchString(name) || strings.Contains(name, "..") {
		return "", fmt.Errorf("%w: invalid snapshot name", ErrBadKey)
	}
	return k.PlatformPrefix() + name, nil
}

// GitPrefix is the prefix every git bundle and the manifest have.
func (k Keyspace) GitPrefix() string { return k.Prefix() + "git/" }

// GitBundle returns the key of the seq-th git bundle ending at head.
func (k Keyspace) GitBundle(seq int, head string) string {
	return fmt.Sprintf("%sgit/%06d-%s.bundle", k.Prefix(), seq, head)
}

// GitManifest returns the key of the bundle manifest.
func (k Keyspace) GitManifest() string { return k.Prefix() + "git/manifest" }

// Owns returns nil when key is a valid key inside this notebook's prefix.
func (k Keyspace) Owns(key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if !strings.HasPrefix(key, k.Prefix()) {
		return fmt.Errorf("%w: outside notebook prefix", ErrBadKey)
	}
	return nil
}

// MarkerKey is the store marker's key. It is fixed and sits at the root of
// the configured prefix: the marker holds the store id, so its own key
// cannot contain it (the data lives under <store id>/...).
const MarkerKey = ".noteroot-store"

// LegacyBlobKey is the pre-ADR 0007 key of an attachment: the bare sha in
// a bucket shared by all notebooks. Used only as a read fallback.
func LegacyBlobKey(sha string) string { return sha }
