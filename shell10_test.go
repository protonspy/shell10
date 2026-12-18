package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseDotenvLine(t *testing.T) {
	cases := []struct {
		in       string
		key, val string
		ok       bool
	}{
		{"FOO=bar", "FOO", "bar", true},
		{"  export FOO = bar  ", "FOO", "bar", true},
		{`FOO="a # b"`, "FOO", "a # b", true},
		{"FOO='x y'", "FOO", "x y", true},
		{"FOO=bar # comment", "FOO", "bar", true},
		{"FOO=bar#notcomment", "FOO", "bar#notcomment", true},
		{"exporter=1", "exporter", "1", true},
		{"# FOO=bar", "", "", false},
		{"", "", "", false},
		{"=x", "", "", false},
		{"novalue", "", "", false},
		{"FOO=", "FOO", "", true},
	}
	for _, c := range cases {
		k, v, ok := parseDotenvLine(c.in)
		if k != c.key || v != c.val || ok != c.ok {
			t.Errorf("parseDotenvLine(%q) = %q,%q,%v; want %q,%q,%v", c.in, k, v, ok, c.key, c.val, c.ok)
		}
	}
}

func TestParseDotenvBOM(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	bom := string([]byte{0xEF, 0xBB, 0xBF})
	os.WriteFile(path, []byte(bom+"NANOGPT_API_KEY=abc\nOPENROUTER_API_KEY=\"sk-or\"\n"), 0o600)
	vals, err := parseDotenv(path)
	if err != nil {
		t.Fatal(err)
	}
	if vals["NANOGPT_API_KEY"] != "abc" || vals["OPENROUTER_API_KEY"] != "sk-or" {
		t.Fatalf("got %v", vals)
	}
}

func TestResolveKeyOrder(t *testing.T) {
	dir := t.TempDir()
	explicit := filepath.Join(dir, "explicit.env")
	os.WriteFile(explicit, []byte("NANO_GPT_API_KEY=from-file\n"), 0o600)

	t.Setenv("NANOGPT_API_KEY", "from-env")
	p := providers["nanogpt"]

	key, _, err := resolveKey(p, explicit)
	if err != nil || key != "from-file" {
		t.Fatalf("explicit file: %q %v", key, err)
	}
	key, _, err = resolveKey(p, "")
	if err != nil || key != "from-env" {
		t.Fatalf("env: %q %v", key, err)
	}

	empty := filepath.Join(dir, "empty.env")
	os.WriteFile(empty, []byte("NANOGPT_API_KEY=\n"), 0o600)
	if _, _, err := resolveKey(p, empty); err == nil {
		t.Fatal("expected error for empty key in explicit file")
	}

	// Without the env var, the secret store wins over .env files.
	t.Setenv("NANOGPT_API_KEY", "")
	t.Setenv("NANO_GPT_API_KEY", "")
	keyStoreLookup = func(*provider) (string, error) { return "from-store", nil }
	defer func() { keyStoreLookup = noStoredKey }()
	key, src, err := resolveKey(p, "")
	if err != nil || key != "from-store" || !strings.Contains(src, "secret store") {
		t.Fatalf("store: %q %q %v", key, src, err)
	}
}

func noStoredKey(*provider) (string, error) { return "", nil }

func TestMain(m *testing.M) {
	keyStoreLookup = noStoredKey // never touch the real OS secret store in tests
	os.Exit(m.Run())
}

var testCatalogue = []remoteModel{
	{ID: "deepseek/deepseek-v3.2", Name: "DeepSeek V3.2", Context: 163840},
	{ID: modelNanoGPT, Name: "DeepSeek V4.1 Flash 1214 Abliterated", Context: 1048576, Output: 131072},
	{ID: "openai/gpt-6.1-sol", Name: "GPT", Context: 400000},
}

func TestPKCE(t *testing.T) {
	v, c, err := pkcePair()
	if err != nil {
		t.Fatal(err)
	}
	if len(v) < 43 || len(v) > 128 {
		t.Errorf("verifier length %d", len(v))
	}
	sum := sha256.Sum256([]byte(v))
	if c != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Error("challenge is not S256(verifier)")
	}

	u, _ := url.Parse(authorizeURL(providers["openrouter"], "http://localhost:5000/callback", c, "st"))
	q := u.Query()
	if u.Host != "openrouter.ai" || q.Get("callback_url") != "http://localhost:5000/callback" ||
		q.Get("code_challenge") != c || q.Get("code_challenge_method") != "S256" || q.Get("state") != "st" ||
		q.Get("key_label") != "shell10" {
		t.Errorf("authorize URL: %s", u)
	}
	u, _ = url.Parse(authorizeURL(providers["nanogpt"], "", c, ""))
	if u.Query().Has("callback_url") || u.Query().Get("scope") != "api.use models.read" {
		t.Errorf("nano authorize URL: %s", u)
	}
}

// withProvider returns a copy of p whose OAuth endpoints point at srv.
func withProvider(p *provider, srv *httptest.Server) *provider {
	c := *p
	c.OAuth.ExchangeURL = srv.URL + "/keys"
	c.OAuth.DeviceStartURL = srv.URL + "/start"
	c.OAuth.DevicePollURL = srv.URL + "/poll"
	return &c
}

func TestExchangeCode(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		if got["code"] == "bad" {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"message":"Invalid code or code_verifier"}}`))
			return
		}
		w.Write([]byte(`{"key":"sk-or-v1-xyz"}`))
	}))
	defer srv.Close()
	p := withProvider(providers["openrouter"], srv)

	key, err := exchangeCode(context.Background(), p, "c0de", "ver")
	if err != nil || key != "sk-or-v1-xyz" {
		t.Fatalf("exchange: %q %v", key, err)
	}
	if got["code"] != "c0de" || got["code_verifier"] != "ver" || got["code_challenge_method"] != "S256" {
		t.Errorf("body: %v", got)
	}
	if _, err := exchangeCode(context.Background(), p, "bad", "ver"); err == nil || !strings.Contains(err.Error(), "Invalid code") {
		t.Errorf("expected exchange error, got %v", err)
	}
}

func TestNanoDeviceLogin(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			w.Write([]byte(`{"device_code":"dc","user_code":"AB-CD","verification_uri_complete":"https://x/verify?code=AB-CD","expires_in":30,"interval":1}`))
		case "/poll":
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			if b["device_code"] != "dc" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			polls++
			if polls < 2 {
				w.WriteHeader(http.StatusAccepted)
				w.Write([]byte(`{"status":"authorization_pending"}`))
				return
			}
			w.Write([]byte(`{"status":"approved","key":"sk-nano-123"}`))
		}
	}))
	defer srv.Close()

	key, err := nanoDeviceLogin(context.Background(), withProvider(providers["nanogpt"], srv))
	if err != nil || key != "sk-nano-123" || polls != 2 {
		t.Fatalf("device login: %q %v polls=%d", key, err, polls)
	}
}

func TestParseModels(t *testing.T) {
	nano := `{"data":[{"id":"deepseek/deepseek-v4-pro-0813","name":"DeepSeek V4 Pro 0813","context_length":1048576,"max_output_tokens":384000}]}`
	or := `{"data":[{"id":"~deepseek/deepseek-flash-latest","name":"DS","context_length":1048576,"top_provider":{"context_length":1048576,"max_completion_tokens":384000}}]}`
	for _, in := range []string{nano, or} {
		ms, err := parseModels([]byte(in))
		if err != nil || len(ms) != 1 || ms[0].Context != 1048576 || ms[0].Output != 384000 || !isMainFamily(ms[0].ID) {
			t.Errorf("parseModels(%s) = %+v, %v", in, ms, err)
		}
	}
	if got := missingModels(testCatalogue, modelNanoGPT+"[1m]", "deepseek/nope"); !reflect.DeepEqual(got, []string{"deepseek/nope"}) {
		t.Errorf("missingModels: %v", got)
	}
	if missingModels(nil, "anything") != nil {
		t.Error("unknown catalogue must not report missing models")
	}
}

func TestClaudeEnvNanoGPT(t *testing.T) {
	env := claudeEnv(providers["nanogpt"], "k", options{Opus: "deepseek/deepseek-v4-pro-0813:thinking"})
	want := map[string]string{
		"ANTHROPIC_BASE_URL":                         "https://api.nano-gpt.com/api",
		"ANTHROPIC_AUTH_TOKEN":                       "k",
		"ANTHROPIC_API_KEY":                          "",
		"API_TIMEOUT_MS":                             "600000",
		"CLAUDE_CODE_AUTO_MODE_SERVER":               "0",
		"ANTHROPIC_DEFAULT_OPUS_MODEL":               "deepseek/deepseek-v4-pro-0813:thinking",
		"ANTHROPIC_DEFAULT_SONNET_MODEL":             modelNanoGPT,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":              modelNanoGPT,
		"ANTHROPIC_DEFAULT_FABLE_MODEL":              modelNanoGPT,                             // follows haiku
		"CLAUDE_CODE_SUBAGENT_MODEL":                 "deepseek/deepseek-v4-pro-0813:thinking", // follows opus
		"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY": "1",
	}
	if !reflect.DeepEqual(env, want) {
		t.Fatalf("got  %v\nwant %v", env, want)
	}

	env = claudeEnv(providers["nanogpt"], "k", options{IPv6: true, NoPins: true, NoDiscov: true})
	if env["ANTHROPIC_BASE_URL"] != "https://nano-gpt.com/api" {
		t.Errorf("ipv6 base: %s", env["ANTHROPIC_BASE_URL"])
	}
	if _, ok := env["ANTHROPIC_DEFAULT_OPUS_MODEL"]; ok {
		t.Error("pins set despite --no-pins")
	}
	if _, ok := env["CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"]; ok {
		t.Error("discovery set despite --no-discovery")
	}
}

func TestClaudeEnvOpenRouter(t *testing.T) {
	env := claudeEnv(providers["openrouter"], "k", options{IPv6: true, OneM: true, Haiku: "x[1m]"})
	if env["ANTHROPIC_BASE_URL"] != "https://openrouter.ai/api" {
		t.Errorf("base: %s", env["ANTHROPIC_BASE_URL"])
	}
	if env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != modelOpenRouter+"[1m]" ||
		env["CLAUDE_CODE_SUBAGENT_MODEL"] != modelOpenRouter+"[1m]" ||
		env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "x[1m]" ||
		env["ANTHROPIC_DEFAULT_FABLE_MODEL"] != "x[1m]" {
		t.Errorf("pins: %v", env)
	}
	if _, ok := env["API_TIMEOUT_MS"]; ok {
		t.Error("API_TIMEOUT_MS should be NanoGPT-only")
	}
}

func TestOpenCodeEnv(t *testing.T) {
	catalogPath := filepath.Join(t.TempDir(), "opencode.json")
	openCodeCatalogPath = func(*provider) string { return catalogPath }
	env, err := openCodeEnv(providers["nanogpt"], "k", options{Main: "z-ai/glm-5.3"}, testCatalogue)
	if err != nil {
		t.Fatal(err)
	}
	if env["NANOGPT_API_KEY"] != "k" || env["NANO_GPT_API_KEY"] != "k" {
		t.Errorf("key vars: %v", env)
	}
	var cfg struct {
		Model      string `json:"model"`
		SmallModel string `json:"small_model"`
		Provider   map[string]struct {
			NPM     string            `json:"npm"`
			Options map[string]string `json:"options"`
			Models  map[string]any    `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "nano-gpt/z-ai/glm-5.3" || cfg.SmallModel != "nano-gpt/"+modelNanoGPT {
		t.Errorf("models: %+v", cfg)
	}
	ng := cfg.Provider["nano-gpt"]
	if ng.NPM != "@ai-sdk/openai-compatible" || ng.Options["baseURL"] != "https://api.nano-gpt.com/api/v1" ||
		ng.Options["apiKey"] != "{env:NANOGPT_API_KEY}" {
		t.Errorf("provider: %+v", ng)
	}
	if _, ok := ng.Models["z-ai/glm-5.3"]; !ok {
		t.Errorf("chosen model not declared: %+v", ng.Models)
	}
	small, _ := ng.Models[modelNanoGPT].(map[string]any)
	if lim, _ := small["limit"].(map[string]any); lim["context"] != float64(1048576) {
		t.Errorf("known model limit missing: %+v", ng.Models)
	}
	// Only the chosen models go inline; the catalogue goes in a file.
	if len(ng.Models) != 2 {
		t.Errorf("inline models: %+v", ng.Models)
	}

	// Every catalogue model is in the OPENCODE_CONFIG file.
	if env["OPENCODE_CONFIG"] != catalogPath {
		t.Fatalf("OPENCODE_CONFIG = %q, want %q", env["OPENCODE_CONFIG"], catalogPath)
	}
	b, err := os.ReadFile(catalogPath)
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Provider map[string]struct {
			Models map[string]map[string]any `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(b, &catalog); err != nil {
		t.Fatal(err)
	}
	all := catalog.Provider["nano-gpt"].Models
	if len(all) != len(testCatalogue) {
		t.Errorf("catalogue file has %d models, want %d", len(all), len(testCatalogue))
	}
	if lim, _ := all["deepseek/deepseek-v3.2"]["limit"].(map[string]any); lim["context"] != float64(163840) || lim["output"] != float64(32000) {
		t.Errorf("catalogue limit not used: %+v", all["deepseek/deepseek-v3.2"])
	}
	if lim, _ := all["openai/gpt-6.1-sol"]["limit"].(map[string]any); lim["context"] != float64(400000) {
		t.Errorf("non-DeepSeek model missing: %+v", all["openai/gpt-6.1-sol"])
	}

	// No catalogue: no file, inline config only.
	env, _ = openCodeEnv(providers["openrouter"], "k", options{}, nil)
	if env["OPENROUTER_API_KEY"] != "k" {
		t.Error("OPENROUTER_API_KEY not set")
	}
	if _, ok := env["OPENCODE_CONFIG"]; ok {
		t.Error("OPENCODE_CONFIG set without a catalogue")
	}
}

func TestParseFlags(t *testing.T) {
	o, err := parseFlags([]string{"--sonnet", "x", "--dangerously-skip-permissions", "--env-file=a.env", "--dry-run", "--", "--sonnet", "y"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Sonnet != "x" || o.EnvFile != "a.env" || !o.DryRun {
		t.Errorf("flags: %+v", o)
	}
	if !reflect.DeepEqual(o.PassArgs, []string{"--dangerously-skip-permissions", "--sonnet", "y"}) {
		t.Errorf("pass: %v", o.PassArgs)
	}
	if !reflect.DeepEqual(o.claudeOnly, []string{"--sonnet"}) {
		t.Errorf("claudeOnly: %v", o.claudeOnly)
	}
	if _, err := parseFlags([]string{"--opus"}); err == nil {
		t.Error("expected missing value error")
	}
	if _, err := parseFlags([]string{"--no-pins", "--opus", "x"}); err == nil {
		t.Error("expected --no-pins conflict error")
	}
}

func TestMergeEnv(t *testing.T) {
	got := mergeEnv([]string{"PATH=/bin", "ANTHROPIC_API_KEY=real"}, map[string]string{"ANTHROPIC_API_KEY": ""})
	want := []string{"PATH=/bin", "ANTHROPIC_API_KEY="}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
