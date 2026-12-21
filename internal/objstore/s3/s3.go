// Package s3 adapts the stdlib SigV4 client of internal/resources to the
// objstore.Store interface. It lives apart from objstore so that the core
// (and everything that depends on it, such as the vault) does not depend on
// the client and its own dependencies.
package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"

	"noteroot/internal/objstore"
	"noteroot/internal/resources"
)

// Store adapts resources.S3Store (a stdlib SigV4 client) to Store. It uses
// only PUT, GET, HEAD, DELETE and ListObjectsV2; addressing (path-style or
// virtual-host) and SSE come from the underlying S3Config.
//
// Errors are mapped to the typed errors of this package and carry no URL,
// signature, credential or response body: the underlying error text is
// dropped on purpose, only the operation and the HTTP status are kept.
type Store struct{ c *resources.S3Store }

// New wraps an S3 client.
func New(c *resources.S3Store) *Store { return &Store{c: c} }

type countingReader struct {
	r      io.Reader
	n      int64
	eof    bool // the source ended
	failed bool // the source itself returned an error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	switch {
	case err == io.EOF:
		c.eof = true
	case err != nil:
		c.failed = true
	}
	return n, err
}

// callerFault reports a body the caller could not deliver: it ended before
// the declared size or its own stream failed. A body not read to its end
// without a source error means the transport failed first (a store that is
// down), which is the store's failure and not the caller's (#282).
func (c *countingReader) callerFault(size int64) bool {
	return c.failed || (c.eof && c.n != size)
}

func (s *Store) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := objstore.ValidKey(key); err != nil {
		return err
	}
	if size < 0 {
		return errors.New("objstore: negative size")
	}
	cr := &countingReader{r: io.LimitReader(r, size)}
	err := s.c.PutObject(ctx, key, cr, size, "application/octet-stream")
	if err != nil {
		if cr.callerFault(size) {
			return fmt.Errorf("objstore: body is %d bytes, declared %d", cr.n, size)
		}
		return mapS3Err("put", err)
	}
	// The exact key is stored; retire the pre-#370 copy so it cannot be
	// served again once the exact one is deleted. Best effort: a failure
	// leaves a stale copy that Get never prefers.
	if old, ok := legacyName(key); ok {
		s.retireLegacy(ctx, old)
	}
	return nil
}

// PutIfAbsent implements ConditionalPutter with "If-None-Match: *".
func (s *Store) PutIfAbsent(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := objstore.ValidKey(key); err != nil {
		return err
	}
	if size < 0 {
		return errors.New("objstore: negative size")
	}
	cr := &countingReader{r: io.LimitReader(r, size)}
	err := s.c.PutObjectIfAbsent(ctx, key, cr, size, "application/octet-stream")
	if err == nil {
		return nil
	}
	if cr.callerFault(size) {
		return fmt.Errorf("objstore: body is %d bytes, declared %d", cr.n, size)
	}
	var se *resources.StatusError
	if errors.As(err, &se) {
		switch se.Status {
		case http.StatusPreconditionFailed, http.StatusConflict:
			return objstore.ErrExists
		case http.StatusNotImplemented, http.StatusMethodNotAllowed:
			return objstore.ErrUnsupported
		}
	}
	return mapS3Err("put-if-absent", err)
}

func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := objstore.ValidKey(key); err != nil {
		return nil, err
	}
	rc, err := s.c.GetObject(ctx, key)
	if errors.Is(err, resources.ErrNotFound) {
		if old, ok := legacyName(key); ok {
			rc, err = s.c.GetObject(ctx, old)
		}
	}
	if err != nil {
		return nil, mapS3Err("get", err)
	}
	return rc, nil
}

func (s *Store) Head(ctx context.Context, key string) (objstore.Info, error) {
	if err := objstore.ValidKey(key); err != nil {
		return objstore.Info{}, err
	}
	oi, err := s.c.HeadObject(ctx, key)
	if errors.Is(err, resources.ErrNotFound) {
		if old, ok := legacyName(key); ok {
			oi, err = s.c.HeadObject(ctx, old)
		}
	}
	if err != nil {
		return objstore.Info{}, mapS3Err("head", err)
	}
	return objstore.Info{Key: key, Size: oi.Size, ModTime: oi.ModTime}, nil
}

func (s *Store) Delete(ctx context.Context, key string) error {
	if err := objstore.ValidKey(key); err != nil {
		return err
	}
	if err := s.c.DeleteObject(ctx, key); err != nil {
		return mapS3Err("delete", err)
	}
	if old, ok := legacyName(key); ok {
		s.retireLegacy(ctx, old)
	}
	return nil
}

// retireLegacy deletes a pre-#370 copy. Best effort: the exact key has
// already been written or deleted, so a failure here must not fail the call;
// it is logged without the key.
func (s *Store) retireLegacy(ctx context.Context, old string) {
	if err := s.c.DeleteObject(ctx, old); err != nil && !errors.Is(err, resources.ErrNotFound) {
		slog.WarnContext(ctx, "objstore s3 legacy copy not removed", "reason", mapS3Err("delete", err).Error())
	}
}

// legacyName is the name a key was stored under before #370, when the key
// went into the request URL unescaped and the server decoded it once. It
// exists only for a key with a percent escape (an encoded vault path such as
// "my%20note.md", stored as "my note.md"), when that decoded name is a valid
// key of its own, and only when the decoded name could not itself be a key
// of the current scheme: if every segment of it is already the escaped form
// of itself (decoded "a%20b.md" of key "a%2520b.md"), it is the exact key of
// another note and must never be read, retired or deleted as a legacy copy.
// Other keys were always stored exactly.
//
// Residual: an old-scheme object of a note whose name contains a literal %
// was stored under a decoded name that looks current, so it is not reachable
// by fallback (it is listed under its decoded name).
//
// Cost: a Get or Head of an escaped key that does not exist costs a second
// request, a Put or Delete of one a trailing DELETE; keys without a percent
// escape pay nothing. List is not remapped: a legacy object is listed under
// its decoded name until its note is next written or deleted.
func legacyName(key string) (string, bool) {
	if !strings.Contains(key, "%") {
		return "", false
	}
	old, err := url.PathUnescape(key)
	if err != nil || old == key || objstore.ValidKey(old) != nil || currentShaped(old) {
		return "", false
	}
	return old, true
}

// currentShaped reports whether every path segment of name is what the
// current scheme produces (url.PathEscape of its own decoding).
func currentShaped(name string) bool {
	for _, seg := range strings.Split(name, "/") {
		u, err := url.PathUnescape(seg)
		if err != nil || url.PathEscape(u) != seg {
			return false
		}
	}
	return true
}

func (s *Store) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	if err := objstore.ValidPrefix(prefix); err != nil {
		return objstore.Page{}, err
	}
	pg, err := s.c.ListObjects(ctx, prefix, token, limit)
	if err != nil {
		return objstore.Page{}, mapS3Err("list", err)
	}
	out := objstore.Page{Next: pg.Next}
	for _, it := range pg.Items {
		out.Items = append(out.Items, objstore.Info{Key: it.Key, Size: it.Size, ModTime: it.ModTime})
	}
	return out, nil
}

// mapS3Err turns a client error into a typed error, dropping its text.
func mapS3Err(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, resources.ErrNotFound) {
		return objstore.ErrNotFound
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("objstore: s3 %s: %w", op, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("objstore: s3 %s: %w", op, objstore.ErrTimeout)
	}
	var se *resources.StatusError
	if errors.As(err, &se) {
		kind := objstore.ErrUnavailable
		switch {
		case se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden:
			kind = objstore.ErrAccessDenied
		case se.Status == http.StatusNotFound:
			kind = objstore.ErrNotFound
		case se.Status == http.StatusRequestTimeout || se.Status == http.StatusGatewayTimeout:
			kind = objstore.ErrTimeout
		case se.Status >= 400 && se.Status < 500 && se.Status != http.StatusTooManyRequests:
			return fmt.Errorf("objstore: s3 %s: unexpected status %d", op, se.Status)
		}
		return fmt.Errorf("objstore: s3 %s: %w (status %d)", op, kind, se.Status)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("objstore: s3 %s: %w", op, objstore.ErrTimeout)
	}
	return fmt.Errorf("objstore: s3 %s: %w", op, objstore.ErrUnavailable)
}
