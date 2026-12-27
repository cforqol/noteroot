package config

import (
	"strings"
	"testing"
)

func provEnv(extra map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range baseEnv {
		m[k] = v
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestProvider_localDefaultsToLoopbackAndNeedsNoKey(t *testing.T) {
	c, err := parse(t, "[ai.provider]\nkind = \"local\"\nmodel = \"llama3\"\n", baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	p := c.AI.Provider
	if p.Endpoint != "http://127.0.0.1:11434" || p.Cloud() || p.APIKey != "" {
		t.Errorf("provider = %+v", p)
	}
}

func TestProvider_cloudKindsDefaultToTheirHostAndResolveTheKey(t *testing.T) {
	c, err := parse(t, "[ai.provider]\nkind = \"openai\"\nmodel = \"m\"\napi_key_env = \"K\"\n"+prices, provEnv(map[string]string{"K": "sk-secret-value"}))
	if err != nil {
		t.Fatal(err)
	}
	p := c.AI.Provider
	if p.Endpoint != "https://api.openai.com" || !p.Cloud() || p.APIKey != "sk-secret-value" {
		t.Errorf("provider = %+v", p)
	}
	joined := strings.Join(c.Warnings, "\n")
	if !strings.Contains(joined, "cloud") || strings.Contains(joined, "sk-secret-value") {
		t.Errorf("warnings = %q (want a cloud disclosure, never the key)", joined)
	}
	c, _ = parse(t, "[ai.provider]\nkind = \"anthropic\"\nmodel = \"m\"\n"+prices, baseEnv)
	if c.AI.Provider.Endpoint != "https://api.anthropic.com" {
		t.Errorf("anthropic endpoint = %q", c.AI.Provider.Endpoint)
	}
	if !strings.Contains(strings.Join(c.Warnings, "\n"), "no API key") {
		t.Error("a cloud provider without a key must warn")
	}
}

func TestProvider_validation(t *testing.T) {
	for name, toml := range map[string]string{
		"no model":               "[ai.provider]\nkind = \"local\"\n",
		"bad endpoint":           "[ai.provider]\nkind = \"local\"\nmodel = \"m\"\nendpoint = \"ftp://x\"\n",
		"credentials in url":     "[ai.provider]\nkind = \"local\"\nmodel = \"m\"\nendpoint = \"http://u:p@127.0.0.1:1\"\n",
		"local must be loopback": "[ai.provider]\nkind = \"local\"\nmodel = \"m\"\nendpoint = \"http://10.0.0.5:11434\"\n",
		"negative price":         "[ai.provider]\nkind = \"local\"\nmodel = \"m\"\ninput_usd_per_mtok = -1\n",
		"cleartext cloud":        "[ai.provider]\nkind = \"openai\"\nmodel = \"m\"\nendpoint = \"http://api.example.com\"\n",
	} {
		if _, err := parse(t, toml, baseEnv); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestProvider_cloudNeedsPerNotebookOptIn(t *testing.T) {
	c, err := parse(t, "[ai.provider]\nkind = \"openai\"\nmodel = \"m\"\n"+prices+"[[notebook]]\nslug = \"a\"\nnoteroot_url = \"http://127.0.0.1:1\"\nallow_provider = true\n[[notebook]]\nslug = \"b\"\nnoteroot_url = \"http://127.0.0.1:1\"\n", baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !c.ProviderAllowed("a") || c.ProviderAllowed("b") || c.ProviderAllowed("nope") {
		t.Error("cloud provider must be opt-in per notebook")
	}
	l, _ := parse(t, "[ai.provider]\nkind = \"local\"\nmodel = \"m\"\n[[notebook]]\nslug = \"b\"\nnoteroot_url = \"http://127.0.0.1:1\"\n", baseEnv)
	if !l.ProviderAllowed("b") {
		t.Error("a loopback provider needs no opt-in")
	}
	n, _ := parse(t, minimal, baseEnv)
	if n.ProviderAllowed("work") {
		t.Error("no provider configured: never allowed")
	}
}

const prices = "input_usd_per_mtok = 3\noutput_usd_per_mtok = 15\n"

// SEC-1.4: a cloud provider without prices would cost 0 per run and the
// monthly cap would never trip, so the sidecar refuses to start.
func TestProvider_cloudNeedsBothPrices(t *testing.T) {
	for name, toml := range map[string]string{
		"none":        "[ai.provider]\nkind = \"openai\"\nmodel = \"m\"\n",
		"input only":  "[ai.provider]\nkind = \"openai\"\nmodel = \"m\"\ninput_usd_per_mtok = 3\n",
		"output only": "[ai.provider]\nkind = \"anthropic\"\nmodel = \"m\"\noutput_usd_per_mtok = 3\n",
		"custom host": "[ai.provider]\nkind = \"openai\"\nmodel = \"m\"\nendpoint = \"https://llm.example.com\"\n",
	} {
		_, err := parse(t, toml, baseEnv)
		if err == nil || !strings.Contains(err.Error(), "input_usd_per_mtok") {
			t.Errorf("%s: err = %v, want a price error", name, err)
		}
	}
	if _, err := parse(t, "[ai.provider]\nkind = \"local\"\nmodel = \"m\"\n", baseEnv); err != nil {
		t.Errorf("a loopback provider needs no prices: %v", err)
	}
}
