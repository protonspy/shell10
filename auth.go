package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/zalando/go-keyring"
)

// keyringService namespaces shell10's entries in the OS secret store
// (Windows Credential Manager, macOS Keychain, Linux Secret Service).
// Each provider's key is stored under its ID as the account name.
const keyringService = "shell10"

func storeKey(p *provider, key string) error {
	return keyring.Set(keyringService, p.ID, key)
}

// loadKey returns the stored key, or "" when none is stored.
func loadKey(p *provider) (string, error) {
	v, err := keyring.Get(keyringService, p.ID)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", nil
	}
	return v, err
}

// deleteKey removes the stored key. It reports whether one existed.
func deleteKey(p *provider) (bool, error) {
	err := keyring.Delete(keyringService, p.ID)
	if errors.Is(err, keyring.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

func userAgent() string { return "shell10/" + buildVersion() }

// login runs the provider's browser sign-in and returns a long-lived API key.
// Neither provider issues refresh tokens: the key lasts until revoked.
func login(ctx context.Context, p *provider, noBrowser bool) (string, error) {
	switch {
	case noBrowser && p.ID == "nanogpt":
		return nanoDeviceLogin(ctx, p)
	case noBrowser:
		return pkcePasteLogin(ctx, p)
	default:
		return pkceLoopbackLogin(ctx, p)
	}
}

// pkcePair returns a PKCE verifier and its S256 challenge.
func pkcePair() (verifier, challenge string, err error) {
	verifier, err = randomToken(32) // 43 base64url chars, within 43..128
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func authorizeURL(p *provider, callback, challenge, state string) string {
	q := url.Values{}
	if callback != "" {
		q.Set("callback_url", callback)
	}
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if state != "" {
		q.Set("state", state)
	}
	for k, v := range p.OAuth.AuthParams {
		q.Set(k, v)
	}
	return p.OAuth.AuthURL + "?" + q.Encode()
}

// pkceLoopbackLogin opens the browser on the provider's consent page and
// receives the authorization code on a one-shot loopback HTTP server.
func pkceLoopbackLogin(ctx context.Context, p *provider) (string, error) {
	verifier, challenge, err := pkcePair()
	if err != nil {
		return "", err
	}
	state, err := randomToken(16)
	if err != nil {
		return "", err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("starting the local callback server: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	listeners := []net.Listener{ln}
	// "localhost" may resolve to ::1 first in the browser; serve both.
	if p.OAuth.CallbackHost == "localhost" {
		if ln6, err := net.Listen("tcp", "[::1]:"+strconv.Itoa(port)); err == nil {
			listeners = append(listeners, ln6)
		}
	}
	callback := fmt.Sprintf("http://%s:%d/callback", p.OAuth.CallbackHost, port)

	type result struct {
		code string
		err  error
	}
	done := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var res result
		switch {
		case q.Get("state") != state:
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return // ignore stray requests; keep waiting for the real one
		case q.Get("error") != "":
			res.err = fmt.Errorf("authorization denied: %s", q.Get("error"))
		case q.Get("code") == "":
			res.err = errors.New("callback had no code")
		default:
			res.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		msg := "Login complete. You can close this tab and return to the terminal."
		if res.err != nil {
			msg = "Login failed: " + res.err.Error()
		}
		fmt.Fprintf(w, `<!DOCTYPE html><meta charset="utf-8"><title>shell10</title>`+
			`<body style="font-family:system-ui;padding:3rem"><h2>shell10 &rarr; %s</h2><p>%s</p></body>`,
			html.EscapeString(p.Name), html.EscapeString(msg))
		select {
		case done <- res:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, l := range listeners {
		go srv.Serve(l)
	}
	defer srv.Close()

	authURL := authorizeURL(p, callback, challenge, state)
	fmt.Fprintf(os.Stderr, "Opening %s in your browser to sign in.\nIf it does not open, visit:\n\n  %s\n\nWaiting for approval (Ctrl+C to cancel)...\n", p.Name, authURL)
	if err := openBrowser(authURL); err != nil {
		fmt.Fprintln(os.Stderr, "(could not open a browser:", err, ")")
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	select {
	case res := <-done:
		if res.err != nil {
			return "", res.err
		}
		return exchangeCode(ctx, p, res.code, verifier)
	case <-ctx.Done():
		return "", errors.New("timed out waiting for the browser callback")
	}
}

// pkcePasteLogin is for hosts without a reachable browser: the consent page
// shows the code and the user pastes it here (OpenRouter's headless mode).
func pkcePasteLogin(ctx context.Context, p *provider) (string, error) {
	verifier, challenge, err := pkcePair()
	if err != nil {
		return "", err
	}
	authURL := authorizeURL(p, "", challenge, "")
	fmt.Fprintf(os.Stderr, "Open this URL in any browser, approve, and paste the code shown:\n\n  %s\n\nCode: ", authURL)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", fmt.Errorf("reading the code: %w", err)
	}
	code := strings.TrimSpace(line)
	if code == "" {
		return "", errors.New("no code entered")
	}
	return exchangeCode(ctx, p, code, verifier)
}

func exchangeCode(ctx context.Context, p *provider, code, verifier string) (string, error) {
	body := map[string]string{"code": code, "code_verifier": verifier}
	for k, v := range p.OAuth.ExchangeExtra {
		body[k] = v
	}
	status, data, err := postJSON(ctx, p.OAuth.ExchangeURL, body)
	if err != nil {
		return "", err
	}
	var resp struct {
		Key              string `json:"key"`
		AccessToken      string `json:"access_token"`
		Error            any    `json:"error"`
		ErrorDescription string `json:"error_description"`
		Message          string `json:"message"`
	}
	_ = json.Unmarshal(data, &resp)
	key := firstNonEmpty(resp.Key, resp.AccessToken)
	if status/100 != 2 || key == "" {
		detail := firstNonEmpty(resp.ErrorDescription, resp.Message, errorText(resp.Error), strings.TrimSpace(string(data)))
		return "", fmt.Errorf("key exchange failed (HTTP %d): %s", status, truncate(detail, 300))
	}
	return key, nil
}

// nanoDeviceLogin is NanoGPT's device login: show a URL and code, the user
// approves in any browser, and shell10 polls until the key is issued.
func nanoDeviceLogin(ctx context.Context, p *provider) (string, error) {
	status, data, err := postJSON(ctx, p.OAuth.DeviceStartURL, map[string]string{"client_name": "shell10"})
	if err != nil {
		return "", err
	}
	var start struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}
	if err := json.Unmarshal(data, &start); err != nil || status != http.StatusOK || start.DeviceCode == "" {
		return "", fmt.Errorf("starting device login failed (HTTP %d): %s", status, truncate(strings.TrimSpace(string(data)), 300))
	}
	interval := time.Duration(max(start.Interval, 1)) * time.Second
	expires := time.Duration(start.ExpiresIn) * time.Second
	if expires <= 0 {
		expires = 10 * time.Minute
	}

	fmt.Fprintf(os.Stderr, "Open this URL in any browser and approve:\n\n  %s\n\nCode: %s\nWaiting for approval (Ctrl+C to cancel)...\n",
		firstNonEmpty(start.VerificationURIComplete, start.VerificationURI), start.UserCode)

	ctx, cancel := context.WithTimeout(ctx, expires)
	defer cancel()
	wait := interval
	for {
		select {
		case <-ctx.Done():
			return "", errors.New("device login expired; run login again")
		case <-time.After(wait):
		}
		wait = interval

		status, data, hdr, err := postJSONHeaders(ctx, p.OAuth.DevicePollURL, map[string]string{"device_code": start.DeviceCode})
		if err != nil {
			if ctx.Err() != nil {
				continue
			}
			return "", err
		}
		var poll struct {
			Status string `json:"status"`
			Key    string `json:"key"`
			Error  string `json:"error"`
		}
		_ = json.Unmarshal(data, &poll)
		switch {
		case status == http.StatusOK && poll.Key != "":
			return poll.Key, nil
		case status == http.StatusAccepted || poll.Status == "authorization_pending":
		case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
			if s, err := strconv.Atoi(hdr.Get("Retry-After")); err == nil && time.Duration(s)*time.Second > wait {
				wait = min(time.Duration(s)*time.Second, time.Minute)
			}
		case status == http.StatusGone || poll.Status == "expired":
			return "", errors.New("device login expired; run login again")
		case status == http.StatusConflict || poll.Status == "consumed":
			return "", errors.New("this login was already used; run login again")
		default:
			return "", fmt.Errorf("device login failed (HTTP %d): %s", status, firstNonEmpty(poll.Error, poll.Status, truncate(string(data), 200)))
		}
	}
}

func postJSON(ctx context.Context, u string, body any) (int, []byte, error) {
	status, data, _, err := postJSONHeaders(ctx, u, body)
	return status, data, err
}

func postJSONHeaders(ctx context.Context, u string, body any) (int, []byte, http.Header, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, resp.Header, err
}

func openBrowser(u string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	return cmd.Start()
}

func errorText(v any) string {
	switch e := v.(type) {
	case string:
		return e
	case map[string]any:
		if m, ok := e["message"].(string); ok {
			return m
		}
	}
	return ""
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
