package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const maxStream = 8 << 20

// HTTPAsker asks a running sidecar over its chat routes, the way the noteroot
// proxy does: POST /chat, then GET /chat/{run}/stream.
type HTTPAsker struct {
	BaseURL string // e.g. http://127.0.0.1:8787
	Secret  string // the proxy shared secret
	Slug    string // the notebook
	Client  *http.Client
}

func (h *HTTPAsker) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	// Redirects are never followed: the secret header must only reach -url.
	return &http.Client{Timeout: 6 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// CheckURL accepts https, and http only for a loopback host unless
// allowInsecure: the shared secret travels in a header.
func CheckURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("-url is not a valid base URL")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if allowInsecure || isLoopback(u.Hostname()) {
			return nil
		}
		return errors.New("-url is plain http to a non-loopback host, the secret would travel in clear; use https or pass -allow-insecure")
	}
	return errors.New("-url must be http or https")
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

var runIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (h *HTTPAsker) do(ctx context.Context, method, route string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(h.BaseURL, "/")+route, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Noteroot-AI-Secret", h.Secret)
	req.Header.Set("X-Noteroot-Notebook", h.Slug)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return nil, fmt.Errorf("sidecar redirected %s (%d); redirects are not followed", method+" "+route, resp.StatusCode)
		}
		return nil, fmt.Errorf("sidecar answered %d on %s", resp.StatusCode, method+" "+route)
	}
	return resp, nil
}

// Ask runs one question to the end of its stream.
func (h *HTTPAsker) Ask(ctx context.Context, question string) (Answer, error) {
	payload, _ := json.Marshal(map[string]string{"question": question})
	resp, err := h.do(ctx, http.MethodPost, "/chat", strings.NewReader(string(payload)))
	if err != nil {
		return Answer{}, err
	}
	var start struct {
		RunID string `json:"run_id"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&start)
	resp.Body.Close()
	if err != nil || !runIDRe.MatchString(start.RunID) {
		return Answer{}, errors.New("the sidecar did not return a valid run id")
	}
	resp, err = h.do(ctx, http.MethodGet, "/chat/"+start.RunID+"/stream", nil)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close()
	return readStream(io.LimitReader(resp.Body, maxStream))
}

func readStream(r io.Reader) (Answer, error) {
	var (
		ans       Answer
		text      strings.Builder
		name      string
		retrieved bool
	)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	finish := func() Answer { ans.Text = text.String(); return ans }
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = v
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		switch name {
		case "retrieval":
			var d struct {
				Chunks []struct {
					Path string `json:"path"`
				} `json:"chunks"`
			}
			if err := json.Unmarshal([]byte(data), &d); err != nil {
				return Answer{}, fmt.Errorf("bad retrieval event: %w", err)
			}
			retrieved = true
			for _, c := range d.Chunks {
				ans.Retrieved = append(ans.Retrieved, c.Path)
			}
			ans.Retrieved = distinct(ans.Retrieved)
		case "token":
			var d struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(data), &d); err != nil {
				return Answer{}, fmt.Errorf("bad token event: %w", err)
			}
			text.WriteString(d.Text)
		case "error":
			var d struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal([]byte(data), &d)
			if !retrieved {
				return Answer{}, fmt.Errorf("sidecar error: %s", d.Code)
			}
			// retrieval worked; generation did not (no provider, a cap): score retrieval only
			ans.Retrieved = distinct(ans.Retrieved)
			return Answer{Retrieved: ans.Retrieved}, nil
		case "done":
			return finish(), nil
		}
	}
	if err := sc.Err(); err != nil {
		return Answer{}, err
	}
	return Answer{}, errors.New("the stream ended without a done event")
}
