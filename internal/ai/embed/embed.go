// Package embed is the client for an OpenAI-compatible local embedder
// (Ollama, llama.cpp server, LM Studio; design 6.5): POST /v1/embeddings in
// batches of at most 32. Indexing sends every indexed note through here, so the
// client dials loopback (or a unix socket) only unless the owner opted in to a
// remote embedder in the config.
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"noteroot/internal/ai/config"
)

// ErrUnavailable marks a failure that a later attempt may cure: the embedder is
// down, overloaded or too slow. The indexer pauses and backs off on it. Every
// other error is permanent for that input.
var ErrUnavailable = errors.New("embedder unavailable")

// StatusError is a permanent HTTP refusal. The body is never kept: an embedder
// may echo the input text in an error message.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("embedder answered HTTP %d", e.Code) }

// Config configures a Client.
type Config struct {
	Endpoint    string
	Model       string
	Batch       int
	AllowRemote bool
	Timeout     time.Duration // per request, default 60 s
	MaxResponse int64         // bytes, default 64 MiB
}

// Client calls the embedder. It is safe for concurrent use.
type Client struct {
	base  string
	model string
	batch int
	max   int64
	to    time.Duration
	hc    *http.Client
}

// New validates the endpoint and builds the client.
func New(cfg Config) (*Client, error) {
	if cfg.Model == "" || cfg.Batch < 1 || cfg.Batch > 32 {
		return nil, errors.New("embed: model and a batch of 1-32 are required")
	}
	if !config.IsLoopbackEndpoint(cfg.Endpoint) && !cfg.AllowRemote {
		return nil, errors.New("embed: endpoint is not loopback and allow_remote is off")
	}
	c := &Client{model: cfg.Model, batch: cfg.Batch, max: cfg.MaxResponse, to: cfg.Timeout}
	if c.max == 0 {
		c.max = 64 << 20
	}
	if c.to == 0 {
		c.to = 60 * time.Second
	}
	tr := &http.Transport{DisableKeepAlives: false, MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second}
	switch {
	case strings.HasPrefix(cfg.Endpoint, "unix:"):
		sock := strings.TrimPrefix(cfg.Endpoint, "unix:")
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}
		c.base = "http://embedder"
	case strings.HasPrefix(cfg.Endpoint, "http://") || strings.HasPrefix(cfg.Endpoint, "https://"):
		d := &net.Dialer{Timeout: 5 * time.Second}
		if !cfg.AllowRemote {
			d.Control = loopbackOnly
		}
		tr.DialContext = d.DialContext
		c.base = strings.TrimRight(cfg.Endpoint, "/")
	default:
		return nil, errors.New("embed: endpoint must be http(s) or unix:")
	}
	c.hc = &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}

// loopbackOnly is a net.Dialer Control: whatever a name resolved to, the
// connection goes only to a loopback address.
func loopbackOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("embed: refusing to dial a non-loopback address")
	}
	return nil
}

// Model is the model id stored with every chunk.
func (c *Client) Model() string { return c.model }

// Embed returns one vector per text, in order, calling the embedder in batches.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	var out [][]float32
	for i := 0; i < len(texts); i += c.batch {
		j := min(i+c.batch, len(texts))
		vs, err := c.one(ctx, texts[i:j])
		if err != nil {
			return nil, err
		}
		out = append(out, vs...)
	}
	return out, nil
}

type answer struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

func (c *Client) one(ctx context.Context, in []string) ([][]float32, error) {
	body, _ := json.Marshal(map[string]any{"model": c.model, "input": in})
	rctx, cancel := context.WithTimeout(ctx, c.to)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, c.base+"/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embed: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, fmt.Errorf("%w: HTTP %d", ErrUnavailable, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, &StatusError{Code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.max+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: reading answer: %v", ErrUnavailable, err)
	}
	if int64(len(raw)) > c.max {
		return nil, errors.New("embed: answer over the size limit")
	}
	return decode(raw, len(in))
}

func decode(raw []byte, want int) ([][]float32, error) {
	var a answer
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, errors.New("embed: answer is not the expected JSON")
	}
	if len(a.Data) != want {
		return nil, fmt.Errorf("embed: %d vectors for %d inputs", len(a.Data), want)
	}
	out := make([][]float32, want)
	dim := 0
	for _, d := range a.Data {
		if d.Index < 0 || d.Index >= want || out[d.Index] != nil {
			return nil, errors.New("embed: bad or repeated vector index")
		}
		if len(d.Embedding) == 0 || (dim != 0 && len(d.Embedding) != dim) {
			return nil, errors.New("embed: empty or ragged vector")
		}
		dim = len(d.Embedding)
		var nonzero bool
		for _, x := range d.Embedding {
			if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
				return nil, errors.New("embed: non-finite vector")
			}
			nonzero = nonzero || x != 0
		}
		if !nonzero {
			return nil, errors.New("embed: zero vector")
		}
		out[d.Index] = d.Embedding
	}
	return out, nil
}
