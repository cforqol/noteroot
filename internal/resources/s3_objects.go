package resources

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// StatusError is a non-2xx answer from the S3 endpoint. Body is a short,
// untrusted excerpt kept for diagnostics only; callers map Status to their
// own typed errors and should not copy Body into user-facing messages.
type StatusError struct {
	Op     string
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("s3: %s status %d", e.Op, e.Status)
	}
	return fmt.Sprintf("s3: %s status %d: %s", e.Op, e.Status, e.Body)
}

// ObjectInfo is one listed or inspected object.
type ObjectInfo struct {
	Key     string
	Size    int64
	ModTime time.Time
}

// ObjectPage is one page of ListObjects. Next is the continuation token,
// empty when the listing is complete.
type ObjectPage struct {
	Items []ObjectInfo
	Next  string
}

// objectRequest sends a presigned request for key (or the bucket when key
// is empty) and returns the response; the caller closes the body.
func (s *S3Store) objectRequest(ctx context.Context, method, key string, query url.Values) (*http.Response, error) {
	presigned, err := s.presignFull(method, key, 5*time.Minute, nil, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, presigned, nil)
	if err != nil {
		return nil, err
	}
	return s.do(req)
}

func statusErr(op string, resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	return &StatusError{Op: op, Status: resp.StatusCode, Body: string(b)}
}

// GetObject opens the object at key. A missing object is ErrNotFound.
// Caller closes the reader.
func (s *S3Store) GetObject(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := s.objectRequest(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, fmt.Errorf("s3: get: %w", err)
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		return nil, statusErr("get", resp)
	}
	return resp.Body, nil
}

// HeadObject returns the size and last-modified time of key.
func (s *S3Store) HeadObject(ctx context.Context, key string) (ObjectInfo, error) {
	resp, err := s.objectRequest(ctx, http.MethodHead, key, nil)
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("s3: head: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return ObjectInfo{}, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		return ObjectInfo{}, &StatusError{Op: "head", Status: resp.StatusCode}
	}
	info := ObjectInfo{Key: key, Size: resp.ContentLength}
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		if t, perr := http.ParseTime(lm); perr == nil {
			info.ModTime = t
		}
	}
	return info, nil
}

// DeleteObject removes key. A missing object is not an error.
func (s *S3Store) DeleteObject(ctx context.Context, key string) error {
	resp, err := s.objectRequest(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return fmt.Errorf("s3: delete: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		return statusErr("delete", resp)
	}
	return nil
}

type listV2 struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
	} `xml:"Contents"`
}

// ListObjects is one ListObjectsV2 call. token is the previous page's Next;
// maxKeys <= 0 leaves the server default. Only the portable subset is used.
func (s *S3Store) ListObjects(ctx context.Context, prefix, token string, maxKeys int) (ObjectPage, error) {
	q := url.Values{"list-type": {"2"}}
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	if token != "" {
		q.Set("continuation-token", token)
	}
	if maxKeys > 0 {
		q.Set("max-keys", strconv.Itoa(maxKeys))
	}
	resp, err := s.objectRequest(ctx, http.MethodGet, "", q)
	if err != nil {
		return ObjectPage{}, fmt.Errorf("s3: list: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return ObjectPage{}, statusErr("list", resp)
	}
	var out listV2
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&out); err != nil {
		return ObjectPage{}, fmt.Errorf("s3: list: decode: %w", err)
	}
	page := ObjectPage{}
	for _, c := range out.Contents {
		oi := ObjectInfo{Key: c.Key, Size: c.Size}
		if t, perr := time.Parse(time.RFC3339, c.LastModified); perr == nil {
			oi.ModTime = t
		}
		page.Items = append(page.Items, oi)
	}
	if out.IsTruncated {
		page.Next = out.NextContinuationToken
	}
	return page, nil
}
