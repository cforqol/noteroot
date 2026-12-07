package objstore

import (
	"context"
	"errors"
	"io"
)

// scoped confines a Store to one notebook's prefix.
type scoped struct {
	st Store
	ks Keyspace
}

// Scoped returns st restricted to ks: every key must lie inside the
// notebook's prefix (ErrBadKey otherwise), and listings must name a prefix
// inside it. Use it for everything a notebook handler touches, so no
// notebook can address another's objects.
func Scoped(st Store, ks Keyspace) Store { return scoped{st: st, ks: ks} }

func (s scoped) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := s.ks.Owns(key); err != nil {
		return err
	}
	return s.st.Put(ctx, key, r, size)
}

func (s scoped) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := s.ks.Owns(key); err != nil {
		return nil, err
	}
	return s.st.Get(ctx, key)
}

func (s scoped) Head(ctx context.Context, key string) (Info, error) {
	if err := s.ks.Owns(key); err != nil {
		return Info{}, err
	}
	return s.st.Head(ctx, key)
}

func (s scoped) Delete(ctx context.Context, key string) error {
	if err := s.ks.Owns(key); err != nil {
		return err
	}
	return s.st.Delete(ctx, key)
}

func (s scoped) List(ctx context.Context, prefix, token string, limit int) (Page, error) {
	if err := s.ks.Owns(prefix + "x"); err != nil {
		return Page{}, err
	}
	return s.st.List(ctx, prefix, token, limit)
}

// Blobs stores a notebook's attachments under <store>/<notebook>/blobs/<sha>.
// Reads fall back to the legacy bare-sha key so a deployment written before
// ADR 0007 keeps working; nothing is ever written to or deleted from a
// legacy key (a migration, #228, moves them).
type Blobs struct {
	st Store
	ks Keyspace
}

// NewBlobs returns the attachment view of st for one notebook.
func NewBlobs(st Store, ks Keyspace) *Blobs { return &Blobs{st: st, ks: ks} }

// Put stores the blob under its scoped key.
func (b *Blobs) Put(ctx context.Context, sha string, r io.Reader, size int64) error {
	k, err := b.ks.BlobKey(sha)
	if err != nil {
		return err
	}
	return b.st.Put(ctx, k, r, size)
}

// Get opens the blob, trying the scoped key and then the legacy key.
func (b *Blobs) Get(ctx context.Context, sha string) (io.ReadCloser, error) {
	k, err := b.ks.BlobKey(sha)
	if err != nil {
		return nil, err
	}
	rc, err := b.st.Get(ctx, k)
	if errors.Is(err, ErrNotFound) {
		return b.st.Get(ctx, LegacyBlobKey(sha))
	}
	return rc, err
}

// Head returns the blob's metadata with the same fallback as Get.
func (b *Blobs) Head(ctx context.Context, sha string) (Info, error) {
	k, err := b.ks.BlobKey(sha)
	if err != nil {
		return Info{}, err
	}
	info, err := b.st.Head(ctx, k)
	if errors.Is(err, ErrNotFound) {
		return b.st.Head(ctx, LegacyBlobKey(sha))
	}
	return info, err
}

// Delete removes the scoped copy only.
func (b *Blobs) Delete(ctx context.Context, sha string) error {
	k, err := b.ks.BlobKey(sha)
	if err != nil {
		return err
	}
	return b.st.Delete(ctx, k)
}
