package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	"noteroot/internal/resources"
)

// S3 adapts resources.S3Store (a stdlib SigV4 client) to Store. It uses
// only PUT, GET, HEAD, DELETE and ListObjectsV2; addressing (path-style or
// virtual-host) and SSE come from the underlying S3Config.
//
// Errors are mapped to the typed errors of this package and carry no URL,
// signature, credential or response body: the underlying error text is
// dropped on purpose, only the operation and the HTTP status are kept.
type S3 struct{ c *resources.S3Store }

// NewS3 wraps an S3 client.
func NewS3(c *resources.S3Store) *S3 { return &S3{c: c} }

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (s *S3) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if size < 0 {
		return errors.New("objstore: negative size")
	}
	cr := &countingReader{r: io.LimitReader(r, size)}
	err := s.c.PutObject(ctx, key, cr, size, "application/octet-stream")
	if err != nil {
		if cr.n != size {
			return fmt.Errorf("objstore: body is %d bytes, declared %d", cr.n, size)
		}
		return mapS3Err("put", err)
	}
	return nil
}

// PutIfAbsent implements ConditionalPutter with "If-None-Match: *".
func (s *S3) PutIfAbsent(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ValidKey(key); err != nil {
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
	if cr.n != size {
		return fmt.Errorf("objstore: body is %d bytes, declared %d", cr.n, size)
	}
	var se *resources.StatusError
	if errors.As(err, &se) {
		switch se.Status {
		case http.StatusPreconditionFailed, http.StatusConflict:
			return ErrExists
		case http.StatusNotImplemented, http.StatusMethodNotAllowed:
			return ErrUnsupported
		}
	}
	return mapS3Err("put-if-absent", err)
}

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	rc, err := s.c.GetObject(ctx, key)
	if err != nil {
		return nil, mapS3Err("get", err)
	}
	return rc, nil
}

func (s *S3) Head(ctx context.Context, key string) (Info, error) {
	if err := ValidKey(key); err != nil {
		return Info{}, err
	}
	oi, err := s.c.HeadObject(ctx, key)
	if err != nil {
		return Info{}, mapS3Err("head", err)
	}
	return Info{Key: key, Size: oi.Size, ModTime: oi.ModTime}, nil
}

func (s *S3) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	return mapS3Err("delete", s.c.DeleteObject(ctx, key))
}

func (s *S3) List(ctx context.Context, prefix, token string, limit int) (Page, error) {
	if err := ValidPrefix(prefix); err != nil {
		return Page{}, err
	}
	pg, err := s.c.ListObjects(ctx, prefix, token, limit)
	if err != nil {
		return Page{}, mapS3Err("list", err)
	}
	out := Page{Next: pg.Next}
	for _, it := range pg.Items {
		out.Items = append(out.Items, Info{Key: it.Key, Size: it.Size, ModTime: it.ModTime})
	}
	return out, nil
}

// mapS3Err turns a client error into a typed error, dropping its text.
func mapS3Err(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, resources.ErrNotFound) {
		return ErrNotFound
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("objstore: s3 %s: %w", op, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("objstore: s3 %s: %w", op, ErrTimeout)
	}
	var se *resources.StatusError
	if errors.As(err, &se) {
		kind := ErrUnavailable
		switch {
		case se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden:
			kind = ErrAccessDenied
		case se.Status == http.StatusNotFound:
			kind = ErrNotFound
		case se.Status == http.StatusRequestTimeout || se.Status == http.StatusGatewayTimeout:
			kind = ErrTimeout
		case se.Status >= 400 && se.Status < 500 && se.Status != http.StatusTooManyRequests:
			return fmt.Errorf("objstore: s3 %s: unexpected status %d", op, se.Status)
		}
		return fmt.Errorf("objstore: s3 %s: %w (status %d)", op, kind, se.Status)
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("objstore: s3 %s: %w", op, ErrTimeout)
	}
	return fmt.Errorf("objstore: s3 %s: %w", op, ErrUnavailable)
}
