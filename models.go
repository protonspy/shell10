package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// remoteModel is one entry of a provider's public /models listing.
type remoteModel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Context int    `json:"context"`
	Output  int    `json:"output"`
}

type modelCache struct {
	FetchedAt time.Time     `json:"fetched_at"`
	Models    []remoteModel `json:"models"`
}

const modelCacheTTL = 24 * time.Hour

// isMainFamily reports whether id is an official DeepSeek model, the family
// shell10 defaults to and loads into the agents' model pickers.
func isMainFamily(id string) bool {
	id = strings.ToLower(id)
	return strings.HasPrefix(id, "deepseek/") || strings.HasPrefix(id, "~deepseek/")
}

func modelCachePath(p *provider) string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "shell10", "models-"+p.ID+".json")
}

// fetchModels downloads the provider's model list and caches it.
func fetchModels(ctx context.Context, p *provider) ([]remoteModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.ModelsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", p.ModelsURL, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	models, err := parseModels(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", p.ModelsURL, err)
	}
	if path := modelCachePath(p); path != "" {
		if b, err := json.Marshal(modelCache{FetchedAt: time.Now().UTC(), Models: models}); err == nil {
			_ = os.MkdirAll(filepath.Dir(path), 0o700)
			_ = os.WriteFile(path, b, 0o600)
		}
	}
	return models, nil
}

// parseModels reads both NanoGPT (?detailed=true) and OpenRouter listings.
func parseModels(data []byte) ([]remoteModel, error) {
	var raw struct {
		Data []struct {
			ID              string `json:"id"`
			Name            string `json:"name"`
			ContextLength   int    `json:"context_length"`
			MaxOutputTokens int    `json:"max_output_tokens"`
			TopProvider     struct {
				ContextLength       int `json:"context_length"`
				MaxCompletionTokens int `json:"max_completion_tokens"`
			} `json:"top_provider"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]remoteModel, 0, len(raw.Data))
	for _, m := range raw.Data {
		if m.ID == "" {
			continue
		}
		out = append(out, remoteModel{
			ID:      m.ID,
			Name:    m.Name,
			Context: max(m.ContextLength, m.TopProvider.ContextLength),
			Output:  max(m.MaxOutputTokens, m.TopProvider.MaxCompletionTokens),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func readModelCache(p *provider) (*modelCache, error) {
	path := modelCachePath(p)
	if path == "" {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c modelCache
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// availableModels returns the cached list, refreshing it when it is older
// than modelCacheTTL. With a failed refresh it falls back to a stale cache.
// It returns nil when nothing is known; callers then skip model checks.
func availableModels(ctx context.Context, p *provider, timeout time.Duration) []remoteModel {
	c, err := readModelCache(p)
	if err == nil && time.Since(c.FetchedAt) < modelCacheTTL {
		return c.Models
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if models, ferr := fetchModels(ctx, p); ferr == nil {
		return models
	}
	if c != nil {
		return c.Models
	}
	return nil
}

func findModel(models []remoteModel, id string) (remoteModel, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	return remoteModel{}, false
}

// stripCtxSuffix drops Claude Code's client-side [1m] marker.
func stripCtxSuffix(id string) string { return strings.TrimSuffix(id, "[1m]") }

// missingModels lists the ids that the provider's catalogue does not have.
func missingModels(models []remoteModel, ids ...string) []string {
	if len(models) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		id = stripCtxSuffix(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if _, ok := findModel(models, id); !ok {
			out = append(out, id)
		}
	}
	return out
}

func printModels(w io.Writer, models []remoteModel, filter string, all bool) int {
	filter = strings.ToLower(filter)
	n := 0
	for _, m := range models {
		if !all && filter == "" && !isMainFamily(m.ID) {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(m.ID+" "+m.Name), filter) {
			continue
		}
		ctx := "-"
		if m.Context > 0 {
			ctx = humanTokens(m.Context)
		}
		out := "-"
		if m.Output > 0 {
			out = humanTokens(m.Output)
		}
		fmt.Fprintf(w, "%-55s ctx %-6s out %-6s %s\n", m.ID, ctx, out, m.Name)
		n++
	}
	return n
}

func humanTokens(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%dM", n>>20)
	case n >= 1000000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprint(n)
}
