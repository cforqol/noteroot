// Package config loads and validates the AI sidecar configuration (design
// Appendix A). Secrets are never in the file: it names environment variables,
// and the resolved values are kept out of every error and log line.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// DefaultMaxNoteBytes is the calibrated note size limit (design 6.1; the numbers
// are recorded in the design doc, section 19).
const DefaultMaxNoteBytes int64 = 1 << 20

// DefaultRelevanceFloor is the cosine below which a chunk with no lexical
// evidence is dropped. It is calibrated on the fake-embedder fixture only
// (design 19); a real embedder needs the owner's vault and a gold set, and
// ai.relevance_floor overrides it.
const DefaultRelevanceFloor = 0.25

const minSecretLen = 32

var slugRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Config is the sidecar configuration.
type Config struct {
	AI        AI         `toml:"ai"`
	Notebooks []Notebook `toml:"notebook"`

	// ProxySecret is the value of the variable named by ai.proxy_secret_env.
	ProxySecret string `toml:"-"`
	// Warnings are shown at startup (a remote embedder, cleartext, missing token).
	Warnings []string `toml:"-"`
}

// AI is the [ai] table.
type AI struct {
	Bind             string    `toml:"bind"`
	ProxySecretEnv   string    `toml:"proxy_secret_env"`
	DataDir          string    `toml:"data_dir"`
	WritablePrefix   string    `toml:"writable_prefix"`
	MaxChunks        int       `toml:"max_chunks"`
	MaxInputTokens   int       `toml:"max_input_tokens"`
	MaxOutputTokens  int       `toml:"max_output_tokens"`
	DailyRuns        int       `toml:"daily_runs"`
	MonthlyUSD       float64   `toml:"monthly_usd"`
	RelevanceFloor   float64   `toml:"relevance_floor"`
	MaxNoteBytes     int64     `toml:"max_note_bytes"`
	ReconcileMinutes int       `toml:"reconcile_minutes"`
	ChunkCeiling     int       `toml:"chunk_ceiling"`
	Embed            Embed     `toml:"embed"`
	Provider         *Provider `toml:"provider"`
}

// Embed is the [ai.embed] table.
type Embed struct {
	Endpoint    string `toml:"endpoint"`
	AllowRemote bool   `toml:"allow_remote"`
	Model       string `toml:"model"`
	Batch       int    `toml:"batch"`
}

// Provider is the optional [ai.provider] table. Nothing in indexing uses it;
// absent means no generation and no outbound call.
type Provider struct {
	Kind      string `toml:"kind"`
	Model     string `toml:"model"`
	APIKeyEnv string `toml:"api_key_env"`
	// Endpoint is the base URL of an OpenAI-compatible server. The default is
	// the kind's own host (local: Ollama on loopback).
	Endpoint         string  `toml:"endpoint"`
	InputUSDPerMTok  float64 `toml:"input_usd_per_mtok"`
	OutputUSDPerMTok float64 `toml:"output_usd_per_mtok"`

	APIKey string `toml:"-"`
}

// Cloud reports whether the provider is off the loopback: the question and up
// to 12 chunks leave the machine, so each notebook must opt in.
func (p *Provider) Cloud() bool { return !IsLoopbackEndpoint(p.Endpoint) }

// ProviderAllowed reports whether chunks of notebook slug may be sent to the
// configured provider: a provider must exist, and a non-loopback one needs the
// notebook's own allow_provider (design 11.3).
func (c *Config) ProviderAllowed(slug string) bool {
	p := c.AI.Provider
	if p == nil {
		return false
	}
	if !p.Cloud() {
		return true
	}
	n := c.Notebook(slug)
	return n != nil && n.AllowProvider
}

// Notebook is one [[notebook]] entry. Being listed is the allowlist: a notebook
// that is not listed is never indexed.
type Notebook struct {
	Slug             string   `toml:"slug"`
	NoterootURL      string   `toml:"noteroot_url"`
	TokenEnv         string   `toml:"token_env"`
	WebhookSecretEnv string   `toml:"webhook_secret_env"`
	TokenName        string   `toml:"token_name"`
	Ignore           []string `toml:"ignore"`
	AllowProvider    bool     `toml:"allow_provider"`

	Token         string `toml:"-"`
	WebhookSecret string `toml:"-"`
}

// HasToken reports whether the notebook can be indexed at all.
func (n *Notebook) HasToken() bool { return n.Token != "" }

// Hooked reports whether webhook hints are accepted for the notebook.
func (n *Notebook) Hooked() bool { return n.WebhookSecret != "" }

// Ignored reports whether a notebook-relative path matches an ignore glob. A
// pattern ending in /* covers the whole subtree; others match the full path or
// the file name.
func (n *Notebook) Ignored(p string) bool {
	for _, g := range n.Ignore {
		if dir, ok := strings.CutSuffix(g, "/*"); ok && !strings.ContainsAny(dir, "*?[") {
			if strings.HasPrefix(p, dir+"/") {
				return true
			}
			continue
		}
		if m, _ := path.Match(g, p); m {
			return true
		}
		if m, _ := path.Match(g, path.Base(p)); m && !strings.Contains(g, "/") {
			return true
		}
	}
	return false
}

// Notebook returns the entry for slug, or nil.
func (c *Config) Notebook(slug string) *Notebook {
	for i := range c.Notebooks {
		if c.Notebooks[i].Slug == slug {
			return &c.Notebooks[i]
		}
	}
	return nil
}

// Load reads and validates a config file.
func Load(file string, getenv func(string) string) (*Config, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return Parse(data, getenv)
}

// Parse validates a config document and resolves secrets through getenv.
func Parse(data []byte, getenv func(string) string) (*Config, error) {
	c := &Config{AI: AI{
		Bind: "127.0.0.1:8787", ProxySecretEnv: "AI_PROXY_SECRET", DataDir: "ai-data",
		WritablePrefix: "ai/", MaxChunks: 12, MaxInputTokens: 8000, MaxOutputTokens: 2000,
		DailyRuns: 200, MonthlyUSD: 15, MaxNoteBytes: DefaultMaxNoteBytes, ReconcileMinutes: 5,
		ChunkCeiling: 1200, RelevanceFloor: DefaultRelevanceFloor,
		Embed: Embed{Endpoint: "http://127.0.0.1:11434", Model: "nomic-embed-text", Batch: 32},
	}}
	md, err := toml.Decode(string(data), c)
	if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if un := md.Undecoded(); len(un) > 0 {
		return nil, fmt.Errorf("unknown config key %q", un[0].String())
	}
	if err := c.validate(getenv); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) validate(getenv func(string) string) error {
	a := &c.AI
	if err := CheckBind(a.Bind); err != nil {
		return err
	}
	if a.ProxySecretEnv == "" {
		return fmt.Errorf("ai.proxy_secret_env must name an environment variable")
	}
	c.ProxySecret = getenv(a.ProxySecretEnv)
	if len(c.ProxySecret) < minSecretLen {
		return fmt.Errorf("%s must hold the shared secret (at least %d characters)", a.ProxySecretEnv, minSecretLen)
	}
	switch {
	case a.MaxChunks < 1 || a.MaxChunks > 50:
		return fmt.Errorf("ai.max_chunks must be 1-50")
	case a.ReconcileMinutes < 1:
		return fmt.Errorf("ai.reconcile_minutes must be at least 1")
	case a.MaxNoteBytes < 1024:
		return fmt.Errorf("ai.max_note_bytes must be at least 1024")
	case a.ChunkCeiling < 200 || a.ChunkCeiling > 4000:
		return fmt.Errorf("ai.chunk_ceiling must be 200-4000 tokens")
	case a.DataDir == "":
		return fmt.Errorf("ai.data_dir must not be empty")
	}
	if err := c.checkEmbed(); err != nil {
		return err
	}
	if err := c.checkProvider(getenv); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range c.Notebooks {
		if err := c.checkNotebook(&c.Notebooks[i], getenv, seen); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) checkProvider(getenv func(string) string) error {
	p := c.AI.Provider
	if p == nil {
		return nil
	}
	def := map[string]string{"anthropic": "https://api.anthropic.com", "openai": "https://api.openai.com", "local": "http://127.0.0.1:11434"}
	d, ok := def[p.Kind]
	if !ok {
		return fmt.Errorf("ai.provider.kind must be anthropic, openai or local")
	}
	if p.Model == "" {
		return fmt.Errorf("ai.provider.model must not be empty")
	}
	if p.Endpoint == "" {
		p.Endpoint = d
	}
	if err := checkEndpoint(p.Endpoint); err != nil || strings.HasPrefix(p.Endpoint, "unix:") {
		return fmt.Errorf("ai.provider.endpoint must be an http(s) URL without credentials")
	}
	if p.InputUSDPerMTok < 0 || p.OutputUSDPerMTok < 0 {
		return fmt.Errorf("ai.provider prices must not be negative")
	}
	if p.APIKeyEnv != "" {
		p.APIKey = getenv(p.APIKeyEnv)
	}
	switch {
	case p.Kind == "local" && p.Cloud():
		return fmt.Errorf("ai.provider.kind local must use a loopback endpoint")
	case p.Cloud():
		if strings.HasPrefix(strings.ToLower(p.Endpoint), "http://") {
			return fmt.Errorf("ai.provider.endpoint: a cloud provider needs https")
		}
		// Without prices every run costs 0 and monthly_usd would never trip.
		if p.InputUSDPerMTok <= 0 || p.OutputUSDPerMTok <= 0 {
			return fmt.Errorf("ai.provider: a cloud provider needs input_usd_per_mtok and output_usd_per_mtok above 0, so the monthly cap can work")
		}
		c.Warnings = append(c.Warnings, "cloud provider "+hostOf(p.Endpoint)+": the question and up to 12 note chunks go to a third party, only for notebooks with allow_provider = true")
		if p.APIKey == "" {
			c.Warnings = append(c.Warnings, "cloud provider has no API key in "+p.APIKeyEnv+": chat will report it")
		}
	}
	return nil
}

func (c *Config) checkEmbed() error {
	e := &c.AI.Embed
	if e.Batch < 1 || e.Batch > 32 {
		return fmt.Errorf("ai.embed.batch must be 1-32")
	}
	if e.Model == "" {
		return fmt.Errorf("ai.embed.model must not be empty")
	}
	if err := checkEndpoint(e.Endpoint); err != nil {
		return fmt.Errorf("ai.embed.endpoint: %w", err)
	}
	if !IsLoopbackEndpoint(e.Endpoint) {
		if !e.AllowRemote {
			return fmt.Errorf("ai.embed.endpoint is not loopback: every indexed note would be sent there; set ai.embed.allow_remote = true to accept that")
		}
		w := "embedder is not loopback: the whole notebook text is sent to " + hostOf(e.Endpoint)
		if strings.HasPrefix(strings.ToLower(e.Endpoint), "http://") {
			w += " in cleartext"
		}
		c.Warnings = append(c.Warnings, w)
	}
	return nil
}

func (c *Config) checkNotebook(n *Notebook, getenv func(string) string, seen map[string]bool) error {
	if !slugRe.MatchString(n.Slug) {
		return fmt.Errorf("notebook slug %q is not valid", n.Slug)
	}
	if seen[n.Slug] {
		return fmt.Errorf("notebook %q is listed twice", n.Slug)
	}
	seen[n.Slug] = true
	u, err := url.Parse(n.NoterootURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("notebook %q: noteroot_url must be an http(s) URL without credentials or query", n.Slug)
	}
	for _, g := range n.Ignore {
		if _, err := path.Match(g, "x"); err != nil {
			return fmt.Errorf("notebook %q: bad ignore pattern %q", n.Slug, g)
		}
	}
	if n.TokenName == "" {
		n.TokenName = "noteroot-ai"
	}
	if n.TokenEnv == "" {
		n.TokenEnv = "AI_TOKEN_" + envName(n.Slug)
	}
	if n.WebhookSecretEnv == "" {
		n.WebhookSecretEnv = "AI_HOOK_" + envName(n.Slug)
	}
	n.Token = getenv(n.TokenEnv)
	n.WebhookSecret = getenv(n.WebhookSecretEnv)
	if n.WebhookSecret != "" && len(n.WebhookSecret) < minSecretLen {
		return fmt.Errorf("notebook %q: %s must hold at least %d characters", n.Slug, n.WebhookSecretEnv, minSecretLen)
	}
	if !n.HasToken() {
		c.Warnings = append(c.Warnings, fmt.Sprintf("notebook %q has no token in %s: it is not indexed", n.Slug, n.TokenEnv))
	}
	if !n.Hooked() {
		c.Warnings = append(c.Warnings, fmt.Sprintf("notebook %q has no webhook secret in %s: webhook hints are off, the reconcile sweep still runs", n.Slug, n.WebhookSecretEnv))
	}
	if u.Scheme == "http" && !IsLoopbackEndpoint(n.NoterootURL) {
		c.Warnings = append(c.Warnings, fmt.Sprintf("notebook %q: the token travels in cleartext to %s", n.Slug, u.Host))
	}
	return nil
}

func envName(slug string) string {
	return strings.ToUpper(strings.ReplaceAll(slug, "-", "_"))
}

func CheckBind(b string) error {
	if p, ok := strings.CutPrefix(b, "unix:"); ok {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("ai.bind: a unix socket path must be absolute")
		}
		return nil
	}
	host, port, err := net.SplitHostPort(b)
	if err != nil {
		return fmt.Errorf("ai.bind must be host:port on loopback or unix:/path")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("ai.bind: bad port")
	}
	if !loopbackHost(host) {
		return fmt.Errorf("ai.bind must be loopback (127.0.0.1, ::1, localhost) or a unix socket: the sidecar is never routable")
	}
	return nil
}

func loopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func checkEndpoint(ep string) error {
	if p, ok := strings.CutPrefix(ep, "unix:"); ok {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("a unix socket path must be absolute")
		}
		return nil
	}
	u, err := url.Parse(ep)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("must be an http(s) URL without credentials, or unix:/path")
	}
	return nil
}

func hostOf(ep string) string {
	if u, err := url.Parse(ep); err == nil {
		return u.Host
	}
	return "an unknown host"
}

// IsLoopbackEndpoint reports whether an http(s) URL names a loopback literal
// (or localhost), or a unix socket. A host name that merely resolves to
// loopback is not trusted here; the embedder's dialer checks the resolved
// address as well.
func IsLoopbackEndpoint(ep string) bool {
	if strings.HasPrefix(ep, "unix:") {
		return true
	}
	u, err := url.Parse(ep)
	if err != nil || u.Hostname() == "" {
		return false
	}
	return loopbackHost(u.Hostname())
}
