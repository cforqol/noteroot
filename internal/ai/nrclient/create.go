package nrclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"time"
)

const (
	maxCreateBytes = 1 << 20
	createAttempts = 3
	backoffBase    = 200 * time.Millisecond
)

// sleep waits for d or until ctx ends; tests replace it so they do not wait.
var sleep = realSleep

func realSleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Create writes a new note with a create-only PUT (If-None-Match: *). It
// reports created=true on 2xx, and created=false with the sha of the file that
// is already there on 412. 5xx, 429 and transport failures are retried (three
// attempts, jittered backoff); a retry that meets 412 returns the 412 result,
// so the caller decides by content whether the first attempt had landed.
func (c *Client) Create(ctx context.Context, slug, notePath string, content []byte) (created bool, existingSha string, err error) {
	if !validSlug(slug) {
		return false, "", &Error{kind: ErrRequest}
	}
	if len(content) > maxCreateBytes {
		return false, "", &Error{kind: ErrTooLarge}
	}
	target := c.base + "/api/v1/n/" + slug + "/note?" + url.Values{"path": {notePath}}.Encode()
	var last error
	for attempt := 0; attempt < createAttempts; attempt++ {
		if attempt > 0 {
			d := backoffBase << (attempt - 1)
			sleep(ctx, d+rand.N(d/2+1))
		}
		if ctx.Err() != nil {
			return false, "", ctx.Err()
		}
		created, sha, retry, err := c.createOnce(ctx, target, content)
		if !retry {
			return created, sha, err
		}
		last = err
	}
	return false, "", last
}

func (c *Client) createOnce(ctx context.Context, target string, content []byte) (created bool, sha string, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, bytes.NewReader(content))
	if err != nil {
		return false, "", false, &Error{kind: ErrRequest}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("If-None-Match", "*")
	req.Header.Set("Content-Type", "text/markdown; charset=utf-8")
	if id := requestID(ctx); id != "" {
		req.Header.Set("X-Request-Id", id)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, "", false, ctx.Err()
		}
		return false, "", true, &Error{kind: ErrUnavailable}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return true, "", false, nil
	case resp.StatusCode == http.StatusPreconditionFailed:
		var b struct {
			CurrentSha string `json:"currentSha"`
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = json.Unmarshal(data, &b)
		return false, b.CurrentSha, false, nil
	}
	err = classify(resp)
	return false, "", resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, err
}
