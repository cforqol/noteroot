// Package nrclient is the sidecar's client for the noteroot machine API
// (design 8.1): GET tree and GET raw with a per-notebook bearer token. It
// classifies every answer the way the indexer needs it (locked, forbidden,
// gone, token rejected, unavailable) and never keeps a response body in an
// error, because a body can echo note text or the token.
package nrclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Sentinels, matched with errors.Is on the value Tree and Raw return.
var (
	ErrTokenRejected    = errors.New("noteroot rejected the token (401: expired, revoked or unknown)")
	ErrEncryptedRefused = errors.New("noteroot refuses an AI token on an encrypted notebook")
	ErrForbidden        = errors.New("noteroot answered 403")
	ErrNotFound         = errors.New("noteroot answered 404")
	ErrLocked           = errors.New("note, folder or notebook is content-locked (423)")
	ErrEncryptionLocked = errors.New("notebook is encryption-locked (423 encryption_locked)")
	ErrUnavailable      = errors.New("noteroot is unavailable")
	ErrTooLarge         = errors.New("note is over the size limit")
	ErrBadResponse      = errors.New("unexpected answer from noteroot")
	ErrRequest          = errors.New("noteroot refused the request")
)

const (
	maxTreeBytes = 64 << 20
	maxDepth     = 64
	maxNodes     = 1_000_000
)

// Error is a classified answer. Status is 0 for transport failures.
type Error struct {
	kind   error
	Status int
	Code   string
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return e.kind.Error()
	}
	return fmt.Sprintf("%s (HTTP %d)", e.kind, e.Status)
}

func (e *Error) Unwrap() error { return e.kind }

// IsLock reports a 423 of either kind.
func IsLock(err error) bool {
	return err != nil && (errors.Is(err, ErrLocked) || errors.Is(err, ErrEncryptionLocked))
}

type ctxKey struct{}

var idRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

// WithRequestID tags every call made with ctx with an X-Request-Id, so the
// sidecar's log line and noteroot's own carry the same id. An unsafe value is dropped.
func WithRequestID(ctx context.Context, id string) context.Context {
	if !idRe.MatchString(id) {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, id)
}

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// Client talks to one noteroot origin with one token.
type Client struct {
	base  string
	token string
	hc    *http.Client
}

// New builds a client. The token is sent only to baseURL's origin: redirects
// are never followed.
func New(baseURL, token string, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, errors.New("nrclient: noteroot_url must be an http(s) URL without credentials")
	}
	if token == "" {
		return nil, errors.New("nrclient: a token is required")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{
		base:  strings.TrimRight(u.String(), "/"),
		token: token,
		hc: &http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Note is one file of the tree.
type Note struct {
	Path  string
	Size  int64
	MTime int64
}

// Tree is the listing the reconcile sweep diffs.
type Tree struct {
	// Encrypted is nil unless the root node carries an explicit boolean that the
	// X-Noteroot-Encrypted header does not contradict. nil must be treated as encrypted.
	Encrypted *bool
	// Notes are the readable files (every extension; the indexer filters).
	Notes []Note
	// Locked are the paths of nodes behind a content lock; a locked folder's
	// children are not listed.
	Locked     []string
	RootLocked bool
}

type node struct {
	Path     string          `json:"path"`
	IsDir    bool            `json:"isDir"`
	Size     int64           `json:"size"`
	ModTime  int64           `json:"modTime"`
	Locked   bool            `json:"locked"`
	Children []node          `json:"children"`
	Enc      json.RawMessage `json:"encrypted"`
}

// Tree lists the notebook.
func (c *Client) Tree(ctx context.Context, slug string) (*Tree, error) {
	if !validSlug(slug) {
		return nil, &Error{kind: ErrRequest}
	}
	resp, err := c.get(ctx, "/api/v1/n/"+slug+"/tree", "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := classify(resp); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTreeBytes+1))
	if err != nil || len(raw) > maxTreeBytes {
		return nil, &Error{kind: ErrBadResponse, Status: resp.StatusCode}
	}
	var root node
	if json.Unmarshal(raw, &root) != nil || !root.IsDir {
		return nil, &Error{kind: ErrBadResponse, Status: resp.StatusCode}
	}
	t := &Tree{RootLocked: root.Locked, Encrypted: encryptedFlag(root.Enc, resp.Header.Get("X-Noteroot-Encrypted"))}
	count := 0
	if !walk(root, 0, t, &count, true) {
		return nil, &Error{kind: ErrBadResponse, Status: resp.StatusCode}
	}
	return t, nil
}

func walk(n node, depth int, t *Tree, count *int, root bool) bool {
	if depth > maxDepth {
		return false
	}
	if *count++; *count > maxNodes {
		return false
	}
	if n.Locked && !root {
		t.Locked = append(t.Locked, n.Path)
		return true
	}
	if !n.IsDir {
		t.Notes = append(t.Notes, Note{Path: n.Path, Size: n.Size, MTime: n.ModTime})
		return true
	}
	for _, ch := range n.Children {
		if !walk(ch, depth+1, t, count, false) {
			return false
		}
	}
	return true
}

func encryptedFlag(body json.RawMessage, header string) *bool {
	var b bool
	if len(body) == 0 || json.Unmarshal(body, &b) != nil || string(body) == "null" {
		return nil
	}
	switch header {
	case "":
	case "true", "false":
		if (header == "true") != b {
			return nil
		}
	default:
		return nil
	}
	return &b
}

// Raw is the answer of GET raw.
type Raw struct {
	Body []byte
	// ETag is the sha256 of the stored bytes, without quotes.
	ETag        string
	NotModified bool
}

// Raw fetches one note. With ifNoneMatch set it sends the validator and may
// answer NotModified. A body over maxBytes is ErrTooLarge.
func (c *Client) Raw(ctx context.Context, slug, notePath, ifNoneMatch string, maxBytes int64) (*Raw, error) {
	if !validSlug(slug) {
		return nil, &Error{kind: ErrRequest}
	}
	q := url.Values{"path": {notePath}}
	resp, err := c.get(ctx, "/api/v1/n/"+slug+"/raw?"+q.Encode(), ifNoneMatch)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && ifNoneMatch != "" {
		return &Raw{ETag: ifNoneMatch, NotModified: true}, nil
	}
	if err := classify(resp); err != nil {
		return nil, err
	}
	if resp.ContentLength > maxBytes {
		return nil, &Error{kind: ErrTooLarge, Status: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{kind: ErrUnavailable}
	}
	if int64(len(body)) > maxBytes {
		return nil, &Error{kind: ErrTooLarge, Status: resp.StatusCode}
	}
	etag := strings.Trim(strings.TrimPrefix(resp.Header.Get("ETag"), "W/"), `"`)
	if etag == "" {
		sum := sha256.Sum256(body)
		etag = hex.EncodeToString(sum[:])
	}
	return &Raw{Body: body, ETag: etag}, nil
}

const (
	maxSearchBytes = 8 << 20
	maxSearchLimit = 200
)

// Search runs noteroot's lexical search and returns the paths of the hits in
// rank order. q goes to an FTS5 MATCH unchanged, so the caller builds it (see
// internal/ai/retrieve.FTSQuery). noteroot has already dropped notes behind a
// content lock; the sidecar still revalidates every chunk it uses.
func (c *Client) Search(ctx context.Context, slug, q string, limit int) ([]string, error) {
	if !validSlug(slug) || strings.TrimSpace(q) == "" {
		return nil, &Error{kind: ErrRequest}
	}
	limit = min(max(limit, 1), maxSearchLimit)
	v := url.Values{"q": {q}, "limit": {fmt.Sprint(limit)}}
	resp, err := c.get(ctx, "/api/v1/n/"+slug+"/search?"+v.Encode(), "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := classify(resp); err != nil {
		return nil, err
	}
	var out struct {
		Hits []struct {
			Path string `json:"path"`
		} `json:"hits"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSearchBytes+1))
	if err != nil || len(raw) > maxSearchBytes || json.Unmarshal(raw, &out) != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{kind: ErrBadResponse, Status: resp.StatusCode}
	}
	paths := make([]string, 0, len(out.Hits))
	for _, h := range out.Hits {
		if h.Path != "" {
			paths = append(paths, h.Path)
		}
	}
	return paths, nil
}

func validSlug(s string) bool {
	return s != "" && !strings.ContainsAny(s, "/\\?#%.") && s == url.PathEscape(s)
}

func (c *Client) get(ctx context.Context, pathAndQuery, ifNoneMatch string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+pathAndQuery, nil)
	if err != nil {
		return nil, &Error{kind: ErrRequest}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "*/*")
	if id := requestID(ctx); id != "" {
		req.Header.Set("X-Request-Id", id)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", `"`+ifNoneMatch+`"`)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{kind: ErrUnavailable}
	}
	return resp, nil
}

// classify turns a non-2xx answer into an *Error. The body is read for its
// machine code only (at most 4 KiB) and dropped.
func classify(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	var b struct {
		Code string `json:"code"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = json.Unmarshal(data, &b)
	e := &Error{Status: resp.StatusCode, Code: b.Code}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		e.kind = ErrTokenRejected
	case resp.StatusCode == http.StatusForbidden && b.Code == "ai_encrypted_refused":
		e.kind = ErrEncryptedRefused
	case resp.StatusCode == http.StatusForbidden:
		e.kind = ErrForbidden
	case resp.StatusCode == http.StatusNotFound:
		e.kind = ErrNotFound
	case resp.StatusCode == http.StatusLocked && b.Code == "encryption_locked":
		e.kind = ErrEncryptionLocked
	case resp.StatusCode == http.StatusLocked:
		e.kind = ErrLocked
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		e.kind = ErrTooLarge
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		e.kind = ErrUnavailable
	default:
		e.kind = ErrRequest
	}
	return e
}
