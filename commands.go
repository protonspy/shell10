package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"
)

// providerCommand handles `shell10 <provider> <login|logout|status|models>`.
func providerCommand(p *provider, args []string) (int, error) {
	if len(args) == 0 {
		return 2, fmt.Errorf("missing command: shell10 %s <login|logout|status|models>", p.ID)
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "login":
		noBrowser := false
		for _, a := range rest {
			switch a {
			case "--no-browser", "--device", "--headless":
				noBrowser = true
			default:
				return 2, fmt.Errorf("unknown login flag %q", a)
			}
		}
		return cmdLogin(p, noBrowser)
	case "logout":
		if len(rest) > 0 {
			return 2, fmt.Errorf("logout takes no arguments")
		}
		return cmdLogout(p)
	case "status":
		return cmdStatus(p)
	case "models":
		return cmdModels(p, rest)
	}
	return 2, fmt.Errorf("unknown command %q: shell10 %s <login|logout|status|models>", cmd, p.ID)
}

func cmdLogin(p *provider, noBrowser bool) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	key, err := login(ctx, p, noBrowser)
	if err != nil {
		if ctx.Err() != nil {
			return 130, fmt.Errorf("login cancelled")
		}
		return 1, err
	}
	if err := storeKey(p, key); err != nil {
		return 1, fmt.Errorf("signed in, but saving the key to the OS secret store failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "\033[32mLogged in to %s.\033[0m Key %s saved to the OS secret store.\n", p.Name, maskKey(key))

	for _, name := range p.KeyVars {
		if os.Getenv(name) != "" {
			fmt.Fprintf(os.Stderr, "\033[33mnote: $%s is set and takes precedence over the stored key.\033[0m\n", name)
		}
	}

	// Load the catalogue now so the first launch starts with it.
	fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	models, err := fetchModels(fctx, p)
	if err != nil {
		fmt.Fprintln(os.Stderr, "could not load the model list:", err)
		return 0, nil
	}
	fmt.Fprintf(os.Stderr, "%d models available, %d DeepSeek:\n", len(models), countFamily(models))
	printModels(os.Stderr, models, "", false)
	for _, m := range missingModels(models, defaultModels(p)...) {
		fmt.Fprintf(os.Stderr, "\033[33mwarning: default model %s is not offered by %s\033[0m\n", m, p.Name)
	}
	return 0, nil
}

func cmdLogout(p *provider) (int, error) {
	existed, err := deleteKey(p)
	if err != nil {
		return 1, fmt.Errorf("deleting the stored key: %w", err)
	}
	if existed {
		fmt.Fprintf(os.Stderr, "Logged out of %s: the stored key was deleted from this machine.\n", p.Name)
		fmt.Fprintf(os.Stderr, "The key stays valid until you revoke it at %s\n", p.KeysURL)
	} else {
		fmt.Fprintf(os.Stderr, "No stored %s key.\n", p.Name)
	}
	if _, src, err := resolveKey(p, ""); err == nil {
		fmt.Fprintf(os.Stderr, "\033[33mnote: a key is still available from %s.\033[0m\n", src)
	}
	return 0, nil
}

func cmdStatus(p *provider) (int, error) {
	key, src, err := resolveKey(p, "")
	if err != nil {
		fmt.Println(err)
		return 1, nil
	}
	fmt.Printf("%s: key %s from %s\n", p.Name, maskKey(key), src)
	if c, err := readModelCache(p); err == nil {
		fmt.Printf("models: %d cached (%d DeepSeek), fetched %s ago\n",
			len(c.Models), countFamily(c.Models), time.Since(c.FetchedAt).Round(time.Minute))
	} else {
		fmt.Printf("models: not cached yet (run `shell10 %s models --refresh`)\n", p.ID)
	}
	return 0, nil
}

func cmdModels(p *provider, args []string) (int, error) {
	var all, refresh bool
	var filter []string
	for _, a := range args {
		switch a {
		case "--all", "-a":
			all = true
		case "--refresh", "-r":
			refresh = true
		default:
			if strings.HasPrefix(a, "-") {
				return 2, fmt.Errorf("unknown models flag %q", a)
			}
			filter = append(filter, a)
		}
	}

	var models []remoteModel
	if refresh {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var err error
		if models, err = fetchModels(ctx, p); err != nil {
			return 1, err
		}
	} else {
		models = availableModels(context.Background(), p, 30*time.Second)
		if models == nil {
			return 1, fmt.Errorf("could not load %s's model list", p.Name)
		}
	}

	n := printModels(os.Stdout, models, strings.Join(filter, " "), all)
	if n == 0 {
		return 1, fmt.Errorf("no models match")
	}
	return 0, nil
}

func countFamily(models []remoteModel) int {
	n := 0
	for _, m := range models {
		if isMainFamily(m.ID) {
			n++
		}
	}
	return n
}

func defaultModels(p *provider) []string {
	return []string{p.ClaudePins.Opus, p.ClaudePins.Sonnet, p.ClaudePins.Haiku, p.OpenCodeMain, p.OpenCodeSmall}
}
