package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// provider describes one model gateway and how each coding agent talks to it.
type provider struct {
	ID      string
	Name    string
	KeyVars []string // first one is canonical; all are accepted when reading the key

	// Claude Code (Anthropic Messages API).
	ClaudeBaseURL     string
	ClaudeBaseURLIPv6 string
	ClaudeExtraEnv    map[string]string
	ClaudePins        claudePins

	// OpenCode.
	OpenCodeProviderID string
	OpenCodeMain       string
	OpenCodeSmall      string
	OpenCodeProvider   func(p *provider, ipv6 bool) map[string]any

	ModelsURL string      // public model listing
	KeysURL   string      // where the user manages (revokes) keys
	OAuth     oauthConfig // browser login
}

// oauthConfig is a provider's PKCE login. Both providers return a
// long-lived API key from the exchange; neither issues refresh tokens.
type oauthConfig struct {
	AuthURL        string
	ExchangeURL    string
	CallbackHost   string            // loopback host in the callback URL
	AuthParams     map[string]string // extra query parameters for AuthURL
	ExchangeExtra  map[string]string // extra JSON fields for ExchangeURL
	DeviceStartURL string            // device login (no local browser), if supported
	DevicePollURL  string
}

// claudePins are the model IDs sent for each Claude Code tier.
// FableFrom / SubagentFrom name the tier ("opus", "sonnet", "haiku") those
// two follow when they are not set explicitly.
type claudePins struct {
	Opus, Sonnet, Haiku     string
	FableFrom, SubagentFrom string
}

// Default models: one DeepSeek V4.1 Flash 1214 per provider, used for every
// tier (Claude Code's Opus/Sonnet/Haiku/Fable/subagents, OpenCode's main and
// small). NanoGPT gets the abliterated variant.
const (
	modelNanoGPT    = "deepseek/deepseek-v4.1-flash-1214-abliterated"
	modelOpenRouter = "deepseek/deepseek-v4.1-flash-1214"
)

// modelInfo is metadata OpenCode needs for models it may not have in its
// built-in catalogue (from the providers' /models listings, 2026-12).
type modelInfo struct {
	Name    string
	Context int
	Output  int
}

var knownModels = map[string]modelInfo{
	"deepseek/deepseek-v4.1-flash-1214-abliterated": {"DeepSeek V4.1 Flash 1214 Abliterated", 1048576, 131072},
	"deepseek/deepseek-v4.1-flash-1214":             {"DeepSeek V4.1 Flash 1214", 1048576, 393216},
	"deepseek/deepseek-v4.1-flash-1214:thinking":    {"DeepSeek V4.1 Flash 1214 Thinking", 1048576, 393216},
	"deepseek/deepseek-v4-pro-0813":                 {"DeepSeek V4 Pro 0813", 1048576, 384000},
	"deepseek/deepseek-v4-pro-0813:thinking":        {"DeepSeek V4 Pro 0813 Thinking", 1048576, 384000},
	"deepseek/deepseek-v4.1-flash-1017":             {"DeepSeek V4.1 Flash 1017", 1048576, 384000},
	"deepseek/deepseek-v4.1-flash-1017:thinking":    {"DeepSeek V4.1 Flash 1017 Thinking", 1048576, 384000},
	"deepseek/deepseek-v4-pro":                      {"DeepSeek V4 Pro", 1048576, 384000},
	"deepseek/deepseek-v4-flash":                    {"DeepSeek V4 Flash", 1048576, 384000},
	"deepseek/deepseek-v4.1-flash":                  {"DeepSeek V4.1 Flash", 1048576, 384000},
	"deepseek/deepseek-latest":                      {"DeepSeek Latest", 1048576, 384000},
	"~deepseek/deepseek-pro-latest":                 {"DeepSeek Pro Latest", 1048576, 384000},
	"~deepseek/deepseek-flash-latest":               {"DeepSeek Flash Latest", 1048576, 384000},
}

var providers = map[string]*provider{
	"nanogpt": {
		ID:      "nanogpt",
		Name:    "NanoGPT",
		KeyVars: []string{"NANOGPT_API_KEY", "NANO_GPT_API_KEY"},

		// https://docs.nano-gpt.com/integrations/claude-code
		ClaudeBaseURL:     "https://api.nano-gpt.com/api",
		ClaudeBaseURLIPv6: "https://nano-gpt.com/api",
		ClaudeExtraEnv:    map[string]string{"API_TIMEOUT_MS": "600000"},
		ClaudePins: claudePins{
			Opus:         modelNanoGPT,
			Sonnet:       modelNanoGPT,
			Haiku:        modelNanoGPT,
			FableFrom:    "haiku",
			SubagentFrom: "opus",
		},

		// https://docs.nano-gpt.com/integrations/opencode
		OpenCodeProviderID: "nano-gpt",
		OpenCodeMain:       modelNanoGPT,
		OpenCodeSmall:      modelNanoGPT,
		OpenCodeProvider: func(p *provider, ipv6 bool) map[string]any {
			base := "https://api.nano-gpt.com/api/v1"
			if ipv6 {
				base = "https://nano-gpt.com/api/v1"
			}
			return map[string]any{
				"npm":  "@ai-sdk/openai-compatible",
				"name": "NanoGPT",
				"env":  []string{"NANOGPT_API_KEY"},
				"options": map[string]any{
					"baseURL": base,
					"apiKey":  "{env:NANOGPT_API_KEY}",
				},
			}
		},

		ModelsURL: "https://api.nano-gpt.com/api/v1/models?detailed=true",
		KeysURL:   "https://nano-gpt.com/api",
		// https://docs.nano-gpt.com/api-reference/miscellaneous/oauth-pkce
		// https://docs.nano-gpt.com/integrations/cli-login
		OAuth: oauthConfig{
			AuthURL:        "https://nano-gpt.com/auth",
			ExchangeURL:    "https://nano-gpt.com/api/v1/auth/keys",
			CallbackHost:   "127.0.0.1",
			AuthParams:     map[string]string{"scope": "api.use models.read", "client_name": "shell10"},
			ExchangeExtra:  map[string]string{"grant_type": "authorization_code"},
			DeviceStartURL: "https://nano-gpt.com/api/cli-login/start",
			DevicePollURL:  "https://nano-gpt.com/api/cli-login/poll",
		},
	},
	"openrouter": {
		ID:      "openrouter",
		Name:    "OpenRouter",
		KeyVars: []string{"OPENROUTER_API_KEY"},

		// https://openrouter.ai/docs/cookbook/coding-agents/claude-code-integration
		ClaudeBaseURL: "https://openrouter.ai/api",
		ClaudePins: claudePins{
			Opus:         modelOpenRouter,
			Sonnet:       modelOpenRouter,
			Haiku:        modelOpenRouter,
			FableFrom:    "haiku",
			SubagentFrom: "opus",
		},

		// https://openrouter.ai/docs/cookbook/coding-agents/opencode-integration
		OpenCodeProviderID: "openrouter",
		OpenCodeMain:       modelOpenRouter,
		OpenCodeSmall:      modelOpenRouter,
		OpenCodeProvider: func(p *provider, ipv6 bool) map[string]any {
			return map[string]any{
				"options": map[string]any{
					"apiKey": "{env:OPENROUTER_API_KEY}",
				},
			}
		},

		ModelsURL: "https://openrouter.ai/api/v1/models",
		KeysURL:   "https://openrouter.ai/settings/keys",
		// https://openrouter.ai/docs/guides/overview/auth/oauth
		OAuth: oauthConfig{
			AuthURL:       "https://openrouter.ai/auth",
			ExchangeURL:   "https://openrouter.ai/api/v1/auth/keys",
			CallbackHost:  "localhost",
			AuthParams:    map[string]string{"key_label": "shell10"},
			ExchangeExtra: map[string]string{"code_challenge_method": "S256"},
		},
	},
}

var providerAliases = map[string]string{
	"nanogpt": "nanogpt", "nano-gpt": "nanogpt", "nano": "nanogpt", "ng": "nanogpt",
	"openrouter": "openrouter", "or": "openrouter",
}

var agentAliases = map[string]string{
	"claude": "claude", "claude-code": "claude", "cc": "claude",
	"opencode": "opencode", "oc": "opencode",
}

// userEnvFile is the global .env shell10 falls back to.
func userEnvFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "shell10", ".env")
}

// keyStoreLookup reads the key saved by `shell10 <provider> login`
// (a variable so tests can stub the OS secret store).
var keyStoreLookup = loadKey

// resolveKey finds the provider's API key. Order: an explicit --env-file,
// the process environment, the OS secret store (`login`), ./.env, then the
// user's shell10 .env.
// It returns the key and a description of where it came from.
func resolveKey(p *provider, envFile string) (string, string, error) {
	fromFile := func(path string) (string, bool, error) {
		vals, err := parseDotenv(path)
		if err != nil {
			return "", false, err
		}
		key := ""
		for _, name := range p.KeyVars {
			if v := strings.TrimSpace(vals[name]); v != "" {
				key = v
				break
			}
		}
		return key, key != "", nil
	}

	if envFile != "" {
		key, ok, err := fromFile(envFile)
		if err != nil {
			return "", "", fmt.Errorf("reading env file: %w", err)
		}
		if !ok {
			return "", "", fmt.Errorf("%s is missing or empty in %s", p.KeyVars[0], envFile)
		}
		return key, envFile, nil
	}

	for _, name := range p.KeyVars {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v, "environment ($" + name + ")", nil
		}
	}

	key, err := keyStoreLookup(p)
	if err == nil && key != "" {
		return key, "secret store (shell10 " + p.ID + " login)", nil
	}
	storeErr := err

	candidates := []string{".env"}
	if u := userEnvFile(); u != "" {
		candidates = append(candidates, u)
	}
	for _, path := range candidates {
		key, ok, err := fromFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", "", fmt.Errorf("reading %s: %w", path, err)
		}
		if ok {
			abs, _ := filepath.Abs(path)
			return key, abs, nil
		}
	}

	msg := fmt.Sprintf("not logged in to %s: run `shell10 %s login`, or set %s in the environment, ./.env or %s",
		p.Name, p.ID, p.KeyVars[0], userEnvFile())
	if storeErr != nil {
		msg += fmt.Sprintf(" (secret store unavailable: %v)", storeErr)
	}
	return "", "", errors.New(msg)
}

// options holds the shell10 flags that shape the launch.
type options struct {
	EnvFile    string
	IPv6       bool
	NoPins     bool
	NoDiscov   bool
	OneM       bool
	DryRun     bool
	Opus       string
	Sonnet     string
	Haiku      string
	Fable      string
	Subagent   string
	Main       string
	Small      string
	PassArgs   []string
	claudeOnly []string // claude-only flags that were set, for validation
	ocOnly     []string // opencode-only flags that were set
}

// claudeEnv returns the variables Claude Code needs to use p.
func claudeEnv(p *provider, key string, o options) map[string]string {
	base := p.ClaudeBaseURL
	if o.IPv6 && p.ClaudeBaseURLIPv6 != "" {
		base = p.ClaudeBaseURLIPv6
	}
	env := map[string]string{
		// NOT .../v1: Claude Code appends /v1/messages itself.
		"ANTHROPIC_BASE_URL":   strings.TrimRight(base, "/"),
		"ANTHROPIC_AUTH_TOKEN": key, // sent as Authorization: Bearer <key>
		"ANTHROPIC_API_KEY":    "",  // must be empty, or Claude Code falls back to Anthropic auth
		// Auto mode: use the client-side classifier; a gateway cannot run server checks.
		"CLAUDE_CODE_AUTO_MODE_SERVER": "0",
	}
	for k, v := range p.ClaudeExtraEnv {
		env[k] = v
	}

	if !o.NoPins {
		pins := map[string]string{
			"opus":   firstNonEmpty(o.Opus, p.ClaudePins.Opus),
			"sonnet": firstNonEmpty(o.Sonnet, p.ClaudePins.Sonnet),
			"haiku":  firstNonEmpty(o.Haiku, p.ClaudePins.Haiku),
		}
		// Claude Code assumes a 200k window unless the ID ends in [1m].
		ctx := func(m string) string {
			if o.OneM && !strings.HasSuffix(m, "[1m]") {
				return m + "[1m]"
			}
			return m
		}
		env["ANTHROPIC_DEFAULT_OPUS_MODEL"] = ctx(pins["opus"])
		env["ANTHROPIC_DEFAULT_SONNET_MODEL"] = ctx(pins["sonnet"])
		env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = ctx(pins["haiku"])
		env["ANTHROPIC_DEFAULT_FABLE_MODEL"] = ctx(firstNonEmpty(o.Fable, pins[p.ClaudePins.FableFrom]))
		env["CLAUDE_CODE_SUBAGENT_MODEL"] = ctx(firstNonEmpty(o.Subagent, pins[p.ClaudePins.SubagentFrom]))
	}
	// Load the gateway's model list into Claude Code's /model picker.
	if !o.NoDiscov {
		env["CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"] = "1"
	}
	return env
}

// openCodeCatalogPath is where the generated model catalogue for OpenCode is
// written (a variable so tests can redirect it).
var openCodeCatalogPath = func(p *provider) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "shell10", "opencode-"+p.ID+".json")
}

// openCodeModelEntry is a provider.<id>.models entry: name and limits when
// known, so OpenCode can use models missing from its built-in catalogue.
func openCodeModelEntry(id string, available []remoteModel) map[string]any {
	entry := map[string]any{}
	info, ok := knownModels[id]
	if rm, found := findModel(available, id); found && rm.Context > 0 {
		info, ok = modelInfo{firstNonEmpty(rm.Name, info.Name), rm.Context, max(rm.Output, info.Output)}, true
	} else if found && rm.Name != "" {
		entry["name"] = rm.Name
	}
	if ok {
		entry["name"] = info.Name
		// OpenCode requires both fields; 32k when the provider omits it.
		entry["limit"] = map[string]int{"context": info.Context, "output": cmp.Or(info.Output, 32000)}
	}
	return entry
}

// openCodeEnv returns the variables OpenCode needs to use p. Nothing the user
// owns on disk is changed:
//
//   - OPENCODE_CONFIG_CONTENT (merged over the global and project configs):
//     the provider, its key reference and the default models.
//   - OPENCODE_CONFIG: a generated file with every model in the provider's
//     catalogue (available, may be nil), so they all show in /models. It is a
//     file because the full list is far over Windows' 32 KiB variable limit.
func openCodeEnv(p *provider, key string, o options, available []remoteModel) (map[string]string, error) {
	main := firstNonEmpty(o.Main, p.OpenCodeMain)
	small := firstNonEmpty(o.Small, p.OpenCodeSmall)
	pid := p.OpenCodeProviderID

	prov := p.OpenCodeProvider(p, o.IPv6)
	// The chosen models are always declared inline, so they resolve even
	// without a catalogue. OpenCode deep-merges both sources.
	prov["models"] = map[string]any{
		main:  openCodeModelEntry(main, available),
		small: openCodeModelEntry(small, available),
	}
	cfg := map[string]any{
		"$schema":     "https://opencode.ai/config.json",
		"model":       pid + "/" + main,
		"small_model": pid + "/" + small,
		"provider":    map[string]any{pid: prov},
	}
	content, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	env := map[string]string{"OPENCODE_CONFIG_CONTENT": string(content)}
	for _, name := range p.KeyVars {
		env[name] = key
	}

	if path := openCodeCatalogPath(p); len(available) > 0 && path != "" {
		models := make(map[string]any, len(available))
		for _, m := range available {
			models[m.ID] = openCodeModelEntry(m.ID, available)
		}
		catalog, err := json.Marshal(map[string]any{
			"$schema":  "https://opencode.ai/config.json",
			"provider": map[string]any{pid: map[string]any{"models": models}},
		})
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, catalog, 0o600); err != nil {
			return nil, fmt.Errorf("writing the OpenCode model catalogue: %w", err)
		}
		env["OPENCODE_CONFIG"] = path
	}
	return env, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func maskKey(k string) string {
	if len(k) <= 8 {
		return strings.Repeat("*", len(k))
	}
	return k[:4] + strings.Repeat("*", 6) + k[len(k)-4:]
}
