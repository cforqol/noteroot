package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// aiSocketName keeps the socket's base name valid as a URL host.
var aiSocketName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// ownedByProcess reports whether the directory belongs to the running user.
func ownedByProcess(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// MinAISecretBytes is the shortest accepted NOTEROOT_AI_SECRET.
const MinAISecretBytes = 32

// AIUpstream is where the AI assistant sidecar listens (#239): a loopback
// HTTP base URL, or a unix socket (BaseURL is then a placeholder host).
type AIUpstream struct {
	BaseURL string
	Socket  string
}

// ParseAIURL validates NOTEROOT_AI_URL. Only a loopback host or a unix socket
// in a directory closed to other users is accepted: the sidecar must never be
// reachable from the network (design 5.1, 8.5). Errors never echo userinfo.
func ParseAIURL(v string) (AIUpstream, error) {
	bad := func(why string) (AIUpstream, error) {
		return AIUpstream{}, fmt.Errorf("bad NOTEROOT_AI_URL: %s; use http://127.0.0.1:PORT or unix:/abs/dir/ai.sock", why)
	}
	if rest, ok := strings.CutPrefix(v, "unix:"); ok {
		if !filepath.IsAbs(rest) || filepath.Clean(rest) != rest {
			return bad("the socket path must be absolute and clean")
		}
		fi, err := os.Stat(filepath.Dir(rest))
		if err != nil || !fi.IsDir() {
			return bad("the socket directory does not exist")
		}
		if fi.Mode().Perm()&0o077 != 0 {
			return bad("the socket directory must be mode 0700")
		}
		if !ownedByProcess(fi) {
			return bad("the socket directory must be owned by the user running noteroot")
		}
		if !aiSocketName.MatchString(filepath.Base(rest)) {
			return bad("the socket file name may use only letters, digits, . _ and -")
		}
		return AIUpstream{BaseURL: "http://" + filepath.Base(rest), Socket: rest}, nil
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return bad("not an http URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return bad("only scheme, host and port are allowed")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return bad("the host must be loopback")
	}
	return AIUpstream{BaseURL: "http://" + u.Host}, nil
}

// loadAI reads NOTEROOT_AI_URL and the shared secret. Unset URL: nothing.
func loadAI(c *Config) error {
	c.AIURL = strings.TrimSpace(os.Getenv("NOTEROOT_AI_URL"))
	if c.AIURL == "" {
		return nil
	}
	if _, err := ParseAIURL(c.AIURL); err != nil {
		return err
	}
	secret := strings.TrimSpace(os.Getenv("NOTEROOT_AI_SECRET"))
	file := os.Getenv("NOTEROOT_AI_SECRET_FILE")
	switch {
	case secret != "" && file != "":
		return errors.New("set only one of NOTEROOT_AI_SECRET and NOTEROOT_AI_SECRET_FILE")
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("NOTEROOT_AI_SECRET_FILE: %w", errors.Unwrap(err))
		}
		secret = strings.TrimSpace(string(b))
	}
	if len(secret) < MinAISecretBytes {
		return fmt.Errorf("NOTEROOT_AI_SECRET (or NOTEROOT_AI_SECRET_FILE) is required with NOTEROOT_AI_URL and must be at least %d bytes; create one with `openssl rand -hex 32`", MinAISecretBytes)
	}
	c.AISecret = secret
	return nil
}
