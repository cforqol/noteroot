// Package objstore is the object-store interface behind every durable
// byte NoteRoot keeps off the local disk (ADR 0007). It is deliberately
// the portable subset of S3: put, get, head, delete and a paged list.
// No versioning, conditional writes or object lock.
package objstore

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

// Typed errors. Callers distinguish them with errors.Is; adapters wrap
// them with %w and never include URLs, signatures or credentials.
var (
	ErrNotFound     = errors.New("objstore: not found")
	ErrAccessDenied = errors.New("objstore: access denied")
	ErrUnavailable  = errors.New("objstore: unavailable")
	ErrTimeout      = errors.New("objstore: timeout")
	ErrBadKey       = errors.New("objstore: bad key")
)

// Info describes one object.
type Info struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// Page is one page of a listing. Next is an opaque token for the next
// page; empty means the listing is complete.
type Page struct {
	Items []Info
	Next  string
}

// Store is an object store. Keys are slash separated, never empty, never
// absolute, with no empty, "." or ".." segments and no trailing slash.
type Store interface {
	// Put writes the object atomically: readers see the old object or the
	// whole new one, never part of it. size must be the exact byte count of r;
	// a mismatch is an error and leaves no object.
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	// Get opens the object. Caller closes it. ErrNotFound when missing.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Head returns the object's metadata. ErrNotFound when missing.
	Head(ctx context.Context, key string) (Info, error)
	// Delete removes the object. A missing object is not an error.
	Delete(ctx context.Context, key string) error
	// List returns objects whose key starts with prefix, in key order, at
	// most limit per page (limit <= 0 means the backend default). Pass the
	// previous page's Next as token, "" for the first page.
	List(ctx context.Context, prefix, token string, limit int) (Page, error)
}

// ValidKey reports whether key is acceptable to every backend.
func ValidKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") ||
		strings.ContainsAny(key, "\\\x00\n\r") || len(key) > 1024 {
		return ErrBadKey
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return ErrBadKey
		}
	}
	return nil
}

// ValidPrefix is ValidKey for a listing prefix: the empty prefix and a
// trailing slash are allowed.
func ValidPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	return ValidKey(strings.TrimSuffix(prefix, "/"))
}
