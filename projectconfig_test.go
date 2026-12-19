package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSplitLaunchArgs(t *testing.T) {
	cases := []struct {
		args       []string
		agent, pid string
		rest       []string
		wantErr    bool
	}{
		{args: nil},
		{args: []string{"--main", "x"}, rest: []string{"--main", "x"}},
		{args: []string{"claude", "nanogpt", "--1m"}, agent: "claude", pid: "nanogpt", rest: []string{"--1m"}},
		{args: []string{"nanogpt", "opencode"}, agent: "opencode", pid: "nanogpt", rest: []string{}},
		{args: []string{"OR", "cc", "-p"}, agent: "claude", pid: "openrouter", rest: []string{"-p"}},
		{args: []string{"oc", "--dry-run"}, agent: "opencode", rest: []string{"--dry-run"}},
		{args: []string{"nanogpt", "login"}, pid: "nanogpt", rest: []string{"login"}},
		{args: []string{"claude", "nope"}, wantErr: true},
		{args: []string{"claude", "login"}, wantErr: true},
		{args: []string{"nope"}, wantErr: true},
	}
	for _, c := range cases {
		agent, pid, rest, err := splitLaunchArgs(c.args)
		if c.wantErr {
			if err == nil {
				t.Errorf("%q: expected an error", c.args)
			}
			continue
		}
		if err != nil || agent != c.agent || pid != c.pid || len(rest) != len(c.rest) || (len(rest) > 0 && !reflect.DeepEqual(rest, c.rest)) {
			t.Errorf("%q = %q,%q,%q,%v; want %q,%q,%q", c.args, agent, pid, rest, err, c.agent, c.pid, c.rest)
		}
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), projectConfigFile)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadProjectConfig(t *testing.T) {
	c, exists, err := loadProjectConfig(filepath.Join(t.TempDir(), projectConfigFile))
	if err != nil || exists || !reflect.DeepEqual(c, projectConfig{}) {
		t.Fatalf("missing file: %+v %v %v", c, exists, err)
	}

	path := writeFile(t, "\xef\xbb\xbf"+`{"provider":"Nano","agent":"oc","models":{"main":" m1 "}}`)
	c, exists, err = loadProjectConfig(path)
	want := projectConfig{Provider: "nanogpt", Agent: "opencode", Models: map[string]string{"main": "m1"}}
	if err != nil || !exists || !reflect.DeepEqual(c, want) {
		t.Fatalf("aliases: %+v %v %v", c, exists, err)
	}

	if c, exists, err = loadProjectConfig(writeFile(t, " \n")); err != nil || !exists || c.Agent != "" {
		t.Fatalf("empty file: %+v %v %v", c, exists, err)
	}

	for name, bad := range map[string]string{
		"invalid json":     `{"provider":`,
		"unknown field":    `{"modle":"x"}`,
		"unknown agent":    `{"agent":"vim"}`,
		"unknown provider": `{"provider":"acme"}`,
		"unknown model":    `{"models":{"turbo":"x"}}`,
		"escape in model":  `{"models":{"opus":"x\u001b]0;pwned\u0007"}}`,
		"space in model":   `{"models":{"main":"a b"}}`,
	} {
		if _, exists, err := loadProjectConfig(writeFile(t, bad)); err == nil || !exists {
			t.Errorf("%s: want an error, got %v (exists=%v)", name, err, exists)
		}
	}
}

func TestApplyProjectModels(t *testing.T) {
	cfg := projectConfig{Provider: "nanogpt", Agent: "opencode", Models: map[string]string{"main": "m1", "small": "s1", "opus": "o1"}}

	o := options{Small: "flag"}
	applyProjectModels(&o, cfg, "opencode", "nanogpt")
	if o.Main != "m1" || o.Small != "flag" || o.Opus != "" {
		t.Fatalf("same agent and provider: %+v", o)
	}

	o = options{}
	applyProjectModels(&o, cfg, "opencode", "openrouter")
	if o.Main != "" || o.Small != "" {
		t.Fatalf("other provider must not get these models: %+v", o)
	}

	cfg = projectConfig{Provider: "nanogpt", Agent: "claude", Models: map[string]string{"opus": "o1", "fable": "f1", "subagent": "s1", "main": "m1"}}
	o = options{}
	applyProjectModels(&o, cfg, "claude", "nanogpt")
	if o.Opus != "o1" || o.Fable != "f1" || o.Subagent != "s1" || o.Main != "" {
		t.Fatalf("claude keys: %+v", o)
	}

	o = options{NoPins: true}
	applyProjectModels(&o, cfg, "claude", "nanogpt")
	if o.Opus != "" {
		t.Fatalf("--no-pins must not load models: %+v", o)
	}
}

func TestProjectConfigFor(t *testing.T) {
	np := providers["nanogpt"]

	got := projectConfigFor("opencode", np, options{Main: "m1"}, projectConfig{})
	want := projectConfig{Provider: "nanogpt", Agent: "opencode", Models: map[string]string{"main": "m1", "small": modelNanoGPT}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("opencode: %+v", got)
	}

	got = projectConfigFor("claude", np, options{Opus: "o1", Subagent: "sub"}, projectConfig{})
	want = projectConfig{Provider: "nanogpt", Agent: "claude", Models: map[string]string{
		"opus": "o1", "sonnet": modelNanoGPT, "haiku": modelNanoGPT, "subagent": "sub"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("claude (fable follows haiku, so it is not saved): %+v", got)
	}

	prev := projectConfig{Provider: "nanogpt", Agent: "claude", Models: map[string]string{"opus": "o1"}}
	if got := projectConfigFor("claude", np, options{NoPins: true}, prev); !reflect.DeepEqual(got.Models, prev.Models) {
		t.Fatalf("--no-pins keeps the saved models: %+v", got)
	}
	prev.Provider = "openrouter"
	if got := projectConfigFor("claude", np, options{NoPins: true}, prev); len(got.Models) != 0 {
		t.Fatalf("--no-pins on another provider saves none: %+v", got)
	}
}

func TestWriteProjectConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), projectConfigFile)
	c := projectConfig{Provider: "openrouter", Agent: "claude", Models: map[string]string{"opus": "o1"}}
	if changed, err := writeProjectConfig(path, c); err != nil || !changed {
		t.Fatalf("first write: %v %v", changed, err)
	}
	if changed, err := writeProjectConfig(path, c); err != nil || changed {
		t.Fatalf("same content must not be rewritten: %v %v", changed, err)
	}
	got, _, err := loadProjectConfig(path)
	if err != nil || !reflect.DeepEqual(got, c) {
		t.Fatalf("read back: %+v %v", got, err)
	}
}

// A bare `shell10` in a folder with no .shell10.json creates one and shows
// the usage, without touching the network or the secret store.
func TestBareLaunchCreatesProjectConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	stderr := os.Stderr
	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stderr = devnull
	code, err := realMain(nil)
	os.Stderr = stderr
	_ = devnull.Close()

	if code != 2 || err != nil {
		t.Fatalf("got %d %v", code, err)
	}
	b, err := os.ReadFile(projectConfigFile)
	if err != nil || !strings.Contains(string(b), `"agent": ""`) {
		t.Fatalf("skeleton: %q %v", b, err)
	}

	if code, err := realMain([]string{"opencode"}); code != 2 || err == nil || !strings.Contains(err.Error(), "missing provider") {
		t.Fatalf("agent without provider: %d %v", code, err)
	}
}

func TestLoadProjectConfigRefusesNonRegular(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, projectConfigFile)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadProjectConfig(path); err == nil {
		t.Fatal("a directory must be refused")
	}
	if _, err := writeProjectConfig(path, projectConfig{}); err == nil {
		t.Fatal("writing over a directory must be refused")
	}
	big := writeFile(t, `{"agent":"claude"}`+strings.Repeat(" ", maxProjectConfigSize))
	if _, _, err := loadProjectConfig(big); err == nil {
		t.Fatal("an oversized file must be refused")
	}
}

// launchRecorder stubs the network, the agent lookup and the exec for
// realMain, in a fresh folder, and records what each launch would run.
type launchRecorder struct {
	runs []map[string]string
}

func newLaunchRecorder(t *testing.T) *launchRecorder {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("NANOGPT_API_KEY", "sk-nano-test-key")
	t.Setenv("OPENROUTER_API_KEY", "sk-or-test-key")
	t.Setenv("OPENCODE_CONFIG", "")
	r := &launchRecorder{}
	oldCat, oldLook, oldRun := catalogue, lookPath, runAgent
	catalogue = func(context.Context, *provider, time.Duration) []remoteModel { return nil }
	lookPath = func(bin string) (string, error) { return bin, nil }
	runAgent = func(path string, args []string, env []string) (int, error) {
		m := map[string]string{"bin": path}
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			m[k] = v
		}
		r.runs = append(r.runs, m)
		return 0, nil
	}
	quiet, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	oldErr, oldOut := os.Stderr, os.Stdout
	os.Stderr, os.Stdout = quiet, quiet
	t.Cleanup(func() {
		catalogue, lookPath, runAgent = oldCat, oldLook, oldRun
		os.Stderr, os.Stdout = oldErr, oldOut
		_ = quiet.Close()
	})
	return r
}

func (r *launchRecorder) last(t *testing.T) map[string]string {
	t.Helper()
	if len(r.runs) == 0 {
		t.Fatal("nothing was launched")
	}
	return r.runs[len(r.runs)-1]
}

func mustRun(t *testing.T, args ...string) {
	t.Helper()
	if code, err := realMain(args); code != 0 || err != nil {
		t.Fatalf("shell10 %q: %d %v", args, code, err)
	}
}

func savedConfig(t *testing.T) projectConfig {
	t.Helper()
	c, exists, err := loadProjectConfig(projectConfigFile)
	if err != nil || !exists {
		t.Fatalf("%s: exists=%v %v", projectConfigFile, exists, err)
	}
	return c
}

// The user's flow: `shell10 nanogpt opencode` with a chosen model saves it;
// a bare `shell10` then relaunches the same agent, provider and model.
func TestLaunchSavesAndBareRelaunches(t *testing.T) {
	r := newLaunchRecorder(t)
	mustRun(t, "nanogpt", "opencode", "--main", "deepseek/deepseek-v4-pro-0813")

	want := projectConfig{Provider: "nanogpt", Agent: "opencode",
		Models: map[string]string{"main": "deepseek/deepseek-v4-pro-0813", "small": modelNanoGPT}}
	if got := savedConfig(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("saved %+v", got)
	}

	r.runs = nil
	mustRun(t)
	env := r.last(t)
	if env["bin"] != "opencode" || !strings.Contains(env["OPENCODE_CONFIG_CONTENT"], `"model":"nano-gpt/deepseek/deepseek-v4-pro-0813"`) {
		t.Fatalf("bare relaunch: %v", env)
	}
}

func TestLaunchPrecedence(t *testing.T) {
	r := newLaunchRecorder(t)
	mustRun(t, "claude", "nanogpt", "--opus", "o-saved")

	// A model flag wins over the saved model, and is saved in its place.
	mustRun(t, "--opus", "o-flag")
	if got := r.last(t)["ANTHROPIC_DEFAULT_OPUS_MODEL"]; got != "o-flag" {
		t.Fatalf("flag over file: %q", got)
	}
	if got := savedConfig(t).Models["opus"]; got != "o-flag" {
		t.Fatalf("saved opus: %q", got)
	}

	// A provider on the command line wins; the models saved for the other
	// provider do not follow it.
	mustRun(t, "openrouter")
	env := r.last(t)
	if env["bin"] != "claude" || !strings.Contains(env["ANTHROPIC_BASE_URL"], "openrouter") ||
		env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != modelOpenRouter {
		t.Fatalf("provider override: %v", env)
	}
	if c := savedConfig(t); c.Provider != "openrouter" || c.Agent != "claude" {
		t.Fatalf("saved %+v", c)
	}
}

func TestLaunchNeverWritesOnDryRunOrFailure(t *testing.T) {
	r := newLaunchRecorder(t)
	mustRun(t, "nanogpt", "opencode", "--dry-run")
	if _, err := os.Stat(projectConfigFile); !os.IsNotExist(err) {
		t.Fatalf("--dry-run wrote %s: %v", projectConfigFile, err)
	}

	lookPath = func(string) (string, error) { return "", os.ErrNotExist }
	if code, _ := realMain([]string{"nanogpt", "opencode"}); code == 0 {
		t.Fatal("expected a failure without the agent installed")
	}
	if _, err := os.Stat(projectConfigFile); !os.IsNotExist(err) {
		t.Fatalf("a failed launch wrote %s: %v", projectConfigFile, err)
	}

	bad := []byte(`{"agent":"opencode","provider":`)
	if err := os.WriteFile(projectConfigFile, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := realMain([]string{"nanogpt", "opencode"}); code == 0 || err == nil {
		t.Fatalf("invalid file: %d %v", code, err)
	}
	if b, _ := os.ReadFile(projectConfigFile); string(b) != string(bad) {
		t.Fatalf("invalid file was rewritten: %q", b)
	}
	if len(r.runs) != 0 {
		t.Fatalf("launched %d times", len(r.runs))
	}
}
