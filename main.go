// Command shell10 launches a coding assistant (Claude Code or OpenCode)
// wired to a model provider (NanoGPT or OpenRouter).
//
//	shell10 nanogpt login
//	shell10 claude nanogpt
//	shell10 opencode openrouter
//	shell10                       (relaunch what .shell10.json saved here)
//
// It reads the provider's API key (from `login`, kept in the OS secret store,
// or from the environment / a .env file), sets the environment the agent needs
// for this one process (nothing is written to the user environment or to the
// agents' own config files) and starts the agent, passing extra arguments on.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"time"
)

var version = "dev" // set with -ldflags "-X main.version=..."

// The launch's outside world, variables so tests can stub them: the
// provider's model catalogue (network), the agent lookup and the exec.
var (
	catalogue = availableModels
	lookPath  = exec.LookPath
	runAgent  = run
)

const usage = `shell10 - launch a coding assistant against a model provider

Usage:
  shell10 [agent] [provider] [shell10 flags] [agent args...] [-- agent args...]
  shell10 <provider> login [--no-browser]   sign in (OAuth) and store the key
  shell10 <provider> logout                 delete the stored key
  shell10 <provider> status                 show which key would be used
  shell10 <provider> models [filter] [--all] [--refresh]
  shell10 init        create the global .env template
  shell10 version
  shell10 help

Agents:     claude (cc, claude-code) | opencode (oc)
Providers:  nanogpt (nano, nano-gpt) | openrouter (or)
Agent and provider go in either order: shell10 nanogpt opencode. Either
may be left out to take it from .shell10.json.

Project config (.shell10.json in the current folder, created when missing):
every launch reads it and saves the agent, provider and models it used, so
a bare "shell10" relaunches the same setup. Names on the command line win
over the file, model flags over its models; its models apply only to the
agent and provider they were saved for. --dry-run never writes it.

Default model (every tier: Opus/Sonnet/Haiku/Fable/subagents, OpenCode main/small):
  nanogpt     deepseek/deepseek-v4.1-flash-1214-abliterated
  openrouter  deepseek/deepseek-v4.1-flash-1214
On launch every model in the provider's catalogue is loaded into the agent's
model picker (cached for 24h; refreshed by login and by models --refresh).

Login opens the provider's OAuth consent page and saves the API key it
issues in the OS secret store (Windows Credential Manager, macOS Keychain,
Linux Secret Service). --no-browser: NanoGPT device code, OpenRouter
paste-the-code. logout deletes it locally; revoke it on the provider's site.

API key (first found wins):
  --env-file <path>   explicit .env file
  environment         NANOGPT_API_KEY / NANO_GPT_API_KEY, OPENROUTER_API_KEY
  secret store        saved by: shell10 <provider> login
  ./.env              in the current directory
  %s

Flags (any position; unknown arguments go to the agent; use -- to pass a
flag shell10 would otherwise take):
  --env-file <path>   read the API key from this .env file
  --dry-run           print the environment and command instead of launching
  --ipv6              NanoGPT: use the nano-gpt.com endpoint for IPv6-only hosts

  Claude Code only:
  --opus <model>      model for the Opus tier
  --sonnet <model>    model for the Sonnet tier
  --haiku <model>     model for the Haiku tier (fast/background tasks)
  --fable <model>     model for the Fable tier
  --subagent <model>  model for subagents
  --1m                append [1m] to the pins so Claude Code uses the full
                      1M context (DeepSeek V4 has 1M) instead of assuming 200k
  --no-pins           do not set any model pins
  --no-discovery      do not load the gateway's models into /model
                      (CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY)

  OpenCode only (IDs without the provider prefix):
  --main <model>      default model
  --small <model>     small model (titles, summaries)

Examples:
  shell10 claude nanogpt
  shell10 nanogpt opencode --main deepseek/deepseek-v4-pro-0813   (saved)
  shell10                                                         (reuses it)
  shell10 claude openrouter --dangerously-skip-permissions
  shell10 claude nanogpt --opus deepseek/deepseek-v4-pro-0813:thinking
  shell10 opencode nanogpt --main deepseek/deepseek-v4-pro-0813:thinking
  shell10 oc or --dry-run

Claude Code: if you ever logged in with an Anthropic account, run /logout
inside Claude Code once and relaunch, or that login wins over these settings.
`

func main() {
	code, err := realMain(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "shell10:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func realMain(args []string) (int, error) {
	if len(args) > 0 {
		switch args[0] {
		case "help", "-h", "--help":
			fmt.Printf(usage, userEnvFile())
			return 0, nil
		case "version", "-v", "--version":
			fmt.Println("shell10", buildVersion())
			return 0, nil
		case "init":
			return 0, initEnvFile()
		}
	}

	agent, pid, rest, err := splitLaunchArgs(args)
	if err != nil {
		return 2, err
	}
	// A provider followed by a word is a provider command (login, ...); a
	// provider alone or followed by flags launches the agent saved here.
	if agent == "" && pid != "" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		return providerCommand(providers[pid], rest)
	}
	return launch(agent, pid, rest)
}

// splitLaunchArgs reads the leading agent and provider names, in either
// order. Either may be missing; launch then takes it from .shell10.json.
func splitLaunchArgs(args []string) (agent, pid string, rest []string, err error) {
	rest = args
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		return "", "", rest, nil
	}
	w := strings.ToLower(rest[0])
	if a, ok := agentAliases[w]; ok {
		agent, rest = a, rest[1:]
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			p, ok := providerAliases[strings.ToLower(rest[0])]
			if !ok {
				return "", "", nil, fmt.Errorf("unknown provider %q (want nanogpt or openrouter)", rest[0])
			}
			pid, rest = p, rest[1:]
		}
		return agent, pid, rest, nil
	}
	if p, ok := providerAliases[w]; ok {
		pid, rest = p, rest[1:]
		if len(rest) > 0 {
			if a, ok := agentAliases[strings.ToLower(rest[0])]; ok {
				agent, rest = a, rest[1:]
			}
		}
		return agent, pid, rest, nil
	}
	return "", "", nil, fmt.Errorf("unknown agent or provider %q (want claude, opencode, nanogpt or openrouter; see `shell10 help`)", args[0])
}

// launch starts agent on provider pid. Whichever of the two is empty, and
// the models no flag sets, come from .shell10.json in the current folder;
// what the launch used is saved back there.
func launch(agent, pid string, args []string) (int, error) {
	o, err := parseFlags(args)
	if err != nil {
		return 2, err
	}
	cfgPath := projectConfigFile
	cfg, cfgExists, err := loadProjectConfig(cfgPath)
	if err != nil {
		return 1, err
	}
	agent, pid = firstNonEmpty(agent, cfg.Agent), firstNonEmpty(pid, cfg.Provider)
	if agent == "" || pid == "" {
		if !cfgExists && !o.DryRun {
			if _, err := writeProjectConfig(cfgPath, projectConfig{}); err == nil {
				fmt.Fprintf(os.Stderr, "created %s\n", cfgPath)
			}
		}
		switch {
		case agent == "" && pid == "" && len(args) == 0:
			fmt.Fprintf(os.Stderr, usage, userEnvFile())
			fmt.Fprintf(os.Stderr, "\nNo agent and provider saved in %s yet: run `shell10 <agent> <provider>` here once.\n", cfgPath)
			return 2, nil
		case agent == "":
			return 2, fmt.Errorf("missing agent: shell10 <claude|opencode> <provider>, or set \"agent\" in %s", cfgPath)
		default:
			return 2, fmt.Errorf("missing provider: shell10 %s <nanogpt|openrouter>, or set \"provider\" in %s", agent, cfgPath)
		}
	}
	p := providers[pid]

	if agent == "claude" && len(o.ocOnly) > 0 {
		return 2, fmt.Errorf("%s only applies to opencode", strings.Join(o.ocOnly, ", "))
	}
	if agent == "opencode" && len(o.claudeOnly) > 0 {
		return 2, fmt.Errorf("%s only applies to claude", strings.Join(o.claudeOnly, ", "))
	}
	applyProjectModels(&o, cfg, agent, pid)

	key, keySource, err := resolveKey(p, o.EnvFile)
	if err != nil {
		return 1, err
	}

	// The provider's catalogue: checks the chosen models and feeds OpenCode's
	// picker. Cached for a day; a failed refresh never blocks the launch.
	available := catalogue(context.Background(), p, 5*time.Second)

	var (
		env     map[string]string
		bin     string
		label   string
		details []string
		chosen  []string
	)
	switch agent {
	case "claude":
		bin, label = "claude", "Claude Code"
		env = claudeEnv(p, key, o)
		if !o.NoPins {
			details = append(details, fmt.Sprintf("opus=%s  sonnet=%s  haiku=%s",
				env["ANTHROPIC_DEFAULT_OPUS_MODEL"], env["ANTHROPIC_DEFAULT_SONNET_MODEL"], env["ANTHROPIC_DEFAULT_HAIKU_MODEL"]))
			chosen = []string{env["ANTHROPIC_DEFAULT_OPUS_MODEL"], env["ANTHROPIC_DEFAULT_SONNET_MODEL"],
				env["ANTHROPIC_DEFAULT_HAIKU_MODEL"], env["ANTHROPIC_DEFAULT_FABLE_MODEL"], env["CLAUDE_CODE_SUBAGENT_MODEL"]}
		}
	case "opencode":
		bin, label = "opencode", "OpenCode"
		env, err = openCodeEnv(p, key, o, available)
		if err != nil {
			return 1, err
		}
		main, small := firstNonEmpty(o.Main, p.OpenCodeMain), firstNonEmpty(o.Small, p.OpenCodeSmall)
		details = append(details, fmt.Sprintf("model=%s/%s  small=%s/%s",
			p.OpenCodeProviderID, main, p.OpenCodeProviderID, small))
		chosen = []string{main, small}
	}
	if len(available) > 0 {
		details = append(details, fmt.Sprintf("%d models loaded from %s (%d DeepSeek)", len(available), p.Name, countFamily(available)))
	}
	// Warn when this hides the user's own OPENCODE_CONFIG (not one of ours,
	// as when shell10 is started from inside a shell10-launched OpenCode).
	if user, ours := os.Getenv("OPENCODE_CONFIG"), env["OPENCODE_CONFIG"]; user != "" && ours != "" && filepath.Dir(user) != filepath.Dir(ours) {
		fmt.Fprintf(os.Stderr, "\033[33mwarning: your OPENCODE_CONFIG (%s) is replaced by the model catalogue for this run\033[0m\n", user)
	}
	for _, m := range missingModels(available, chosen...) {
		fmt.Fprintf(os.Stderr, "\033[33mwarning: %s is not in %s's model list (see `shell10 %s models`)\033[0m\n", m, p.Name, p.ID)
	}

	if o.DryRun {
		printDryRun(label, p, bin, keySource, key, env, o.PassArgs)
		return 0, nil
	}

	path, err := lookPath(bin)
	if err != nil {
		return 127, fmt.Errorf("%q was not found on PATH. %s", bin, installHint(bin))
	}

	switch changed, err := writeProjectConfig(cfgPath, projectConfigFor(agent, p, o, cfg)); {
	case err != nil:
		fmt.Fprintf(os.Stderr, "\033[33mwarning: could not save %s: %v\033[0m\n", cfgPath, err)
	case changed && !cfgExists:
		details = append(details, cfgPath+" created")
	case changed:
		details = append(details, cfgPath+" updated")
	default:
		details = append(details, cfgPath+" loaded")
	}

	fmt.Fprintf(os.Stderr, "\033[36mLaunching %s -> %s\033[0m  (key from %s)\n", label, p.Name, keySource)
	for _, d := range details {
		fmt.Fprintf(os.Stderr, "\033[90m  %s\033[0m\n", d)
	}
	return runAgent(path, o.PassArgs, mergeEnv(os.Environ(), env))
}

func parseFlags(args []string) (options, error) {
	var o options
	strFlags := map[string]*string{
		"--env-file": &o.EnvFile,
		"--opus":     &o.Opus,
		"--sonnet":   &o.Sonnet,
		"--haiku":    &o.Haiku,
		"--fable":    &o.Fable,
		"--subagent": &o.Subagent,
		"--main":     &o.Main,
		"--small":    &o.Small,
	}
	boolFlags := map[string]*bool{
		"--ipv6":         &o.IPv6,
		"--no-pins":      &o.NoPins,
		"--no-discovery": &o.NoDiscov,
		"--dry-run":      &o.DryRun,
		"--1m":           &o.OneM,
	}
	claudeOnly := map[string]bool{"--opus": true, "--sonnet": true, "--haiku": true, "--fable": true,
		"--subagent": true, "--no-pins": true, "--no-discovery": true, "--1m": true}
	ocOnly := map[string]bool{"--main": true, "--small": true}

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			o.PassArgs = append(o.PassArgs, args[i+1:]...)
			break
		}
		name, val, hasVal := strings.Cut(a, "=")
		if dst, ok := strFlags[name]; ok {
			if !hasVal {
				if i+1 >= len(args) {
					return o, fmt.Errorf("%s needs a value", name)
				}
				i++
				val = args[i]
			}
			if strings.TrimSpace(val) == "" {
				return o, fmt.Errorf("%s needs a non-empty value", name)
			}
			*dst = val
		} else if dst, ok := boolFlags[a]; ok {
			*dst = true
		} else {
			o.PassArgs = append(o.PassArgs, a)
			continue
		}
		if claudeOnly[name] {
			o.claudeOnly = append(o.claudeOnly, name)
		}
		if ocOnly[name] {
			o.ocOnly = append(o.ocOnly, name)
		}
	}
	if o.NoPins && (o.OneM || o.Opus != "" || o.Sonnet != "" || o.Haiku != "" || o.Fable != "" || o.Subagent != "") {
		return o, errors.New("--no-pins cannot be combined with model flags")
	}
	return o, nil
}

// mergeEnv overlays extra on base. Keys compare case-insensitively on
// Windows, where environment names are not case-sensitive.
func mergeEnv(base []string, extra map[string]string) []string {
	norm := func(k string) string {
		if runtime.GOOS == "windows" {
			return strings.ToUpper(k)
		}
		return k
	}
	override := map[string]bool{}
	for k := range extra {
		override[norm(k)] = true
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if k != "" && override[norm(k)] {
			continue
		}
		out = append(out, kv)
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+extra[k])
	}
	return out
}

func printDryRun(label string, p *provider, bin, keySource, key string, env map[string]string, pass []string) {
	fmt.Printf("# %s -> %s (key from %s)\n", label, p.Name, keySource)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := env[k]
		if v == key && key != "" {
			v = maskKey(v)
		}
		fmt.Printf("%s=%s\n", k, v)
	}
	fmt.Println(strings.TrimSpace(bin + " " + strings.Join(pass, " ")))
}

func installHint(bin string) string {
	switch bin {
	case "claude":
		if runtime.GOOS == "windows" {
			return "Install it with: irm https://claude.ai/install.ps1 | iex"
		}
		return "Install it with: curl -fsSL https://claude.ai/install.sh | bash"
	case "opencode":
		return "Install it with: npm i -g opencode-ai (or see https://opencode.ai)"
	}
	return ""
}

const envTemplate = `# shell10 global API keys. Values here are used when the key is not set in
# the environment, passed with --env-file, or found in ./.env.
NANOGPT_API_KEY=
OPENROUTER_API_KEY=
`

func initEnvFile() error {
	path := userEnvFile()
	if path == "" {
		return errors.New("cannot determine the user config directory")
	}
	if _, err := os.Stat(path); err == nil {
		fmt.Println("already exists:", path)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(envTemplate), 0o600); err != nil {
		return err
	}
	fmt.Println("created:", path)
	fmt.Println("edit it and fill in your API keys.")
	return nil
}

func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}
