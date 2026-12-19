package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"unicode"
)

// projectConfigFile is the per-folder config: every launch reads it from the
// current directory and saves back the agent, provider and models it used,
// so a bare `shell10` relaunches the same setup.
const projectConfigFile = ".shell10.json"

// maxProjectConfigSize caps what is read: the file may come from a cloned
// repository, so it is not trusted to be small.
const maxProjectConfigSize = 64 << 10

// projectConfig is the content of .shell10.json. Models is keyed by the
// model flag name without dashes (opus, sonnet, haiku, fable, subagent for
// Claude Code; main, small for OpenCode).
type projectConfig struct {
	Provider string            `json:"provider"`
	Agent    string            `json:"agent"`
	Models   map[string]string `json:"models,omitempty"`
}

// agentModelKeys lists the model keys each agent reads.
var agentModelKeys = map[string][]string{
	"claude":   {"opus", "sonnet", "haiku", "fable", "subagent"},
	"opencode": {"main", "small"},
}

// modelFlags maps a model key to the option it sets.
func (o *options) modelFlags() map[string]*string {
	return map[string]*string{
		"opus": &o.Opus, "sonnet": &o.Sonnet, "haiku": &o.Haiku, "fable": &o.Fable,
		"subagent": &o.Subagent, "main": &o.Main, "small": &o.Small,
	}
}

// loadProjectConfig reads path. A missing file is an empty config and
// exists=false; an unreadable or invalid one is an error, so it is never
// overwritten.
func loadProjectConfig(path string) (c projectConfig, exists bool, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return projectConfig{}, false, nil
	}
	if err != nil {
		return projectConfig{}, true, err
	}
	if !fi.Mode().IsRegular() {
		return projectConfig{}, true, fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Size() > maxProjectConfigSize {
		return projectConfig{}, true, fmt.Errorf("%s is over %d KiB", path, maxProjectConfigSize>>10)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return projectConfig{}, true, err
	}
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")) // UTF-8 BOM (PowerShell's Out-File)
	if len(bytes.TrimSpace(b)) == 0 {
		return projectConfig{}, true, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return projectConfig{}, true, fmt.Errorf("%s: %w", path, err)
	}

	if c.Agent = strings.TrimSpace(c.Agent); c.Agent != "" {
		a, ok := agentAliases[strings.ToLower(c.Agent)]
		if !ok {
			return projectConfig{}, true, fmt.Errorf("%s: unknown agent %q (want claude or opencode)", path, c.Agent)
		}
		c.Agent = a
	}
	if c.Provider = strings.TrimSpace(c.Provider); c.Provider != "" {
		p, ok := providerAliases[strings.ToLower(c.Provider)]
		if !ok {
			return projectConfig{}, true, fmt.Errorf("%s: unknown provider %q (want nanogpt or openrouter)", path, c.Provider)
		}
		c.Provider = p
	}
	known := (&options{}).modelFlags()
	for k, v := range c.Models {
		if _, ok := known[k]; !ok {
			return projectConfig{}, true, fmt.Errorf("%s: unknown model key %q (want opus, sonnet, haiku, fable, subagent, main or small)", path, k)
		}
		v = strings.TrimSpace(v)
		// Model IDs are printed to the terminal: no spaces or control characters.
		if strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return projectConfig{}, true, fmt.Errorf("%s: model %s=%q has spaces or control characters", path, k, v)
		}
		c.Models[k] = v
	}
	return c, true, nil
}

// applyProjectModels fills the model options the command line left empty
// from c, when c was saved for this same agent and provider (model IDs
// differ between providers).
func applyProjectModels(o *options, c projectConfig, agent, pid string) {
	if c.Agent != agent || c.Provider != pid || o.NoPins {
		return
	}
	flags := o.modelFlags()
	for _, k := range agentModelKeys[agent] {
		if dst := flags[k]; *dst == "" {
			*dst = c.Models[k]
		}
	}
}

// projectConfigFor is what a launch saves: the agent, the provider and the
// models in effect. Fable and the subagent model are saved only when set,
// since by default they follow another tier. With --no-pins the models
// saved before for this agent and provider are kept.
func projectConfigFor(agent string, p *provider, o options, prev projectConfig) projectConfig {
	m := map[string]string{}
	switch agent {
	case "claude":
		if o.NoPins {
			if prev.Agent == agent && prev.Provider == p.ID {
				m = prev.Models
			}
			break
		}
		m["opus"] = firstNonEmpty(o.Opus, p.ClaudePins.Opus)
		m["sonnet"] = firstNonEmpty(o.Sonnet, p.ClaudePins.Sonnet)
		m["haiku"] = firstNonEmpty(o.Haiku, p.ClaudePins.Haiku)
		if o.Fable != "" {
			m["fable"] = o.Fable
		}
		if o.Subagent != "" {
			m["subagent"] = o.Subagent
		}
	case "opencode":
		m["main"] = firstNonEmpty(o.Main, p.OpenCodeMain)
		m["small"] = firstNonEmpty(o.Small, p.OpenCodeSmall)
	}
	return projectConfig{Provider: p.ID, Agent: agent, Models: m}
}

// writeProjectConfig saves c to path unless the file already holds exactly
// that. It reports whether it wrote. It never writes through a symlink.
func writeProjectConfig(path string, c projectConfig) (bool, error) {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return false, err
	}
	b = append(b, '\n')
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return false, nil
	}
	return true, os.WriteFile(path, b, 0o644)
}
