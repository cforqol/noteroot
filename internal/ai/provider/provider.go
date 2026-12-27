// Package provider is the generation client (design 11.3, 13). There is no
// default: with no [ai.provider] the Disabled provider answers
// ErrNotConfigured and no socket is ever opened. The one implementation speaks
// the OpenAI-compatible chat completions stream, which Ollama, llama.cpp, LM
// Studio, OpenAI and Anthropic's compatibility endpoint all offer.
//
// A provider answer is untrusted text. Its body is never kept in an error (a
// server may echo the prompt, which holds note text), the API key goes only to
// the configured origin (redirects are not followed), and the key is in no
// error or log line.
package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"noteroot/internal/ai/config"
)

// Errors, matched with errors.Is.
var (
	ErrNotConfigured = errors.New("no provider configured")
	ErrUnauthorized  = errors.New("the provider rejected the API key (check ai.provider.api_key_env)")
	ErrRateLimited   = errors.New("the provider is rate limiting")
	ErrUnavailable   = errors.New("the provider is unavailable")
	ErrRequest       = errors.New("the provider refused the request")
	ErrBadResponse   = errors.New("unexpected answer from the provider")
)

const (
	attempts      = 3
	baseBackoff   = 500 * time.Millisecond
	maxRetryAfter = 30 * time.Second
	maxLine       = 1 << 20
	bytesPerToken = 8 // generous: the answer may be non-ASCII
)

// Request is one generation.
type Request struct {
	System, User    string
	MaxOutputTokens int
}

// Usage is what the provider reports; zero means it did not say.
type Usage struct{ In, Out int }

// Provider streams one answer. emit gets each text delta in order; an error
// from emit stops the stream and is returned.
type Provider interface {
	Configured() bool
	Model() string
	Stream(ctx context.Context, req Request, emit func(string) error) (Usage, error)
}

// Cost is the USD price of a usage under the provider's configured prices.
func Cost(p *config.Provider, u Usage) float64 {
	if p == nil {
		return 0
	}
	return float64(u.In)*p.InputUSDPerMTok/1e6 + float64(u.Out)*p.OutputUSDPerMTok/1e6
}

type disabled struct{}

func (disabled) Configured() bool { return false }
func (disabled) Model() string    { return "" }
func (disabled) Stream(context.Context, Request, func(string) error) (Usage, error) {
	return Usage{}, ErrNotConfigured
}

// Options are test seams and timeouts.
type Options struct {
	Sleep         func(ctx context.Context, d time.Duration) error
	Jitter        func(d time.Duration) time.Duration
	HeaderTimeout time.Duration // wait for the response headers, default 60 s
}

type client struct {
	base, model, key string
	hc               *http.Client
	sleep            func(context.Context, time.Duration) error
	jitter           func(time.Duration) time.Duration
}

// New returns the Disabled provider for a nil config, else an OpenAI-compatible
// client. A loopback endpoint is dialed at loopback addresses only, also after
// name resolution.
func New(cfg *config.Provider, o Options) (Provider, error) {
	if cfg == nil {
		return disabled{}, nil
	}
	if !strings.HasPrefix(cfg.Endpoint, "http://") && !strings.HasPrefix(cfg.Endpoint, "https://") {
		return nil, errors.New("provider: endpoint must be http(s)")
	}
	if cfg.Kind == "local" && cfg.Cloud() {
		return nil, errors.New("provider: a local provider must be on loopback")
	}
	c := &client{base: strings.TrimRight(cfg.Endpoint, "/"), model: cfg.Model, key: cfg.APIKey, sleep: o.Sleep, jitter: o.Jitter}
	if c.sleep == nil {
		c.sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	if c.jitter == nil {
		c.jitter = func(d time.Duration) time.Duration { return d/2 + rand.N(d/2+1) }
	}
	ht := o.HeaderTimeout
	if ht <= 0 {
		ht = 60 * time.Second
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	if !cfg.Cloud() {
		d.Control = loopbackOnly
	}
	c.hc = &http.Client{
		Transport:     &http.Transport{DialContext: d.DialContext, ResponseHeaderTimeout: ht, MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}

func loopbackOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("provider: refusing to dial a non-loopback address for a local provider")
	}
	return nil
}

func (c *client) Configured() bool { return true }
func (c *client) Model() string    { return c.model }

type chunk struct {
	Choices []struct {
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
}

func (c *client) Stream(ctx context.Context, r Request, emit func(string) error) (Usage, error) {
	body, _ := json.Marshal(map[string]any{
		"model": c.model, "stream": true, "stream_options": map[string]bool{"include_usage": true},
		"max_tokens": r.MaxOutputTokens,
		"messages": []map[string]string{
			{"role": "system", "content": r.System}, {"role": "user", "content": r.User},
		},
	})
	var last error
	for i := 0; i < attempts; i++ {
		if err := ctx.Err(); err != nil {
			return Usage{}, err
		}
		resp, wait, err := c.post(ctx, body)
		if err == nil {
			defer resp.Body.Close()
			return c.read(ctx, resp.Body, r, emit)
		}
		last = err
		if !errors.Is(err, ErrRateLimited) && !errors.Is(err, ErrUnavailable) {
			return Usage{}, err
		}
		if i == attempts-1 {
			break
		}
		if wait == 0 {
			wait = c.jitter(baseBackoff << i)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return Usage{}, err
		}
	}
	return Usage{}, last
}

// post makes one attempt. wait is a server-requested delay (Retry-After).
func (c *client) post(ctx context.Context, body []byte) (*http.Response, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, 0, ErrRequest
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, ErrUnavailable
	}
	if resp.StatusCode == http.StatusOK {
		return resp, 0, nil
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, 0, fmt.Errorf("%w (HTTP %d)", ErrUnauthorized, resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		var wait time.Duration
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			wait = min(time.Duration(s)*time.Second, maxRetryAfter)
		}
		return nil, wait, ErrRateLimited
	case resp.StatusCode >= 500:
		return nil, 0, fmt.Errorf("%w (HTTP %d)", ErrUnavailable, resp.StatusCode)
	}
	return nil, 0, fmt.Errorf("%w (HTTP %d)", ErrRequest, resp.StatusCode)
}

func (c *client) read(ctx context.Context, body interface{ Read([]byte) (int, error) }, r Request, emit func(string) error) (Usage, error) {
	maxBytes := max(r.MaxOutputTokens, 1) * bytesPerToken
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	var u Usage
	sent := 0
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			return u, nil
		}
		var ch chunk
		if json.Unmarshal([]byte(data), &ch) != nil {
			return Usage{}, ErrBadResponse
		}
		if ch.Usage != nil {
			u = Usage{In: ch.Usage.Prompt, Out: ch.Usage.Completion}
		}
		for _, choice := range ch.Choices {
			if s := choice.Delta.Content; s != "" {
				if err := emit(s); err != nil {
					return Usage{}, err
				}
				if sent += len(s); sent > maxBytes {
					return Usage{}, nil // a runaway answer is cut; the caller prices it by estimate
				}
			}
		}
	}
	switch err := sc.Err(); {
	case ctx.Err() != nil:
		return Usage{}, ctx.Err()
	case errors.Is(err, bufio.ErrTooLong):
		return Usage{}, ErrBadResponse
	}
	return Usage{}, fmt.Errorf("%w: the stream ended early", ErrUnavailable)
}
