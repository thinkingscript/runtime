// Package login gets provider credentials through the browser.
package login

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

const (
	openRouterAuthURL = "https://openrouter.ai/auth"
	openRouterKeysURL = "https://openrouter.ai/api/v1/auth/keys"
)

// OpenRouter signs in with OpenRouter's OAuth PKCE flow: the user approves in
// the browser, OpenRouter redirects to a listener on this machine, and the
// one-time code is exchanged for an API key that belongs to the user.
type OpenRouter struct {
	// KeyLabel prefills the name of the key the user is about to create.
	KeyLabel string
	// Open launches the user's browser. Sign-in still works when it fails or is
	// nil: the URL is printed to Out.
	Open func(url string) error
	// Out receives instructions for the user.
	Out io.Writer
	// Timeout bounds the wait for the browser. Zero means five minutes.
	Timeout time.Duration

	// AuthURL and KeysURL override OpenRouter's endpoints, for tests.
	AuthURL, KeysURL string
}

// Login runs the flow and returns the new API key.
func (o OpenRouter) Login(ctx context.Context) (string, error) {
	authURL, keysURL := o.AuthURL, o.KeysURL
	if authURL == "" {
		authURL = openRouterAuthURL
	}
	if keysURL == "" {
		keysURL = openRouterKeysURL
	}
	timeout := o.Timeout
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	out := o.Out
	if out == nil {
		out = io.Discard
	}

	// PKCE: only the process holding the verifier can redeem the code, so a
	// code that leaks from the browser is useless on its own.
	verifier, err := randomToken()
	if err != nil {
		return "", err
	}
	state, err := randomToken()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	// Loopback only, on a port the OS picks.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("starting sign-in listener: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listeners := []net.Listener{listener}
	// Browsers may resolve "localhost" to IPv6 first; answer there too if we can.
	if l6, err := net.Listen("tcp", fmt.Sprintf("[::1]:%d", port)); err == nil {
		listeners = append(listeners, l6)
	}

	type callback struct {
		code string
		err  error
	}
	got := make(chan callback, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var result callback
		switch {
		case subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1:
			// Not the redirect we started; ignore it and keep waiting.
			http.Error(w, "This sign-in link doesn't match the one thinkingscript started.", http.StatusBadRequest)
			return
		case q.Get("code") == "":
			result.err = errors.New("sign-in was cancelled")
		default:
			result.code = q.Get("code")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if result.err != nil {
			fmt.Fprint(w, page("Sign-in cancelled", "Nothing was connected. You can close this tab."))
		} else {
			fmt.Fprint(w, page("You're signed in", "thinkingscript is connected to OpenRouter. You can close this tab and go back to your terminal."))
		}
		select {
		case got <- result:
		default:
		}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, l := range listeners {
		go server.Serve(l)
	}
	defer server.Close()

	params := url.Values{
		"callback_url":          {fmt.Sprintf("http://localhost:%d/callback", port)},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	if o.KeyLabel != "" {
		params.Set("key_label", o.KeyLabel)
	}
	signInURL := authURL + "?" + params.Encode()

	fmt.Fprintf(out, "\n  Opening your browser to sign in to OpenRouter.\n  If it doesn't open, visit:\n\n  %s\n\n", signInURL)
	if o.Open != nil {
		_ = o.Open(signInURL) // the printed URL is the fallback
	}

	var code string
	select {
	case result := <-got:
		if result.err != nil {
			return "", result.err
		}
		code = result.code
	case <-time.After(timeout):
		return "", fmt.Errorf("timed out after %s waiting for the browser sign-in", timeout)
	case <-ctx.Done():
		return "", ctx.Err()
	}

	return exchangeOpenRouterCode(ctx, keysURL, code, verifier)
}

func exchangeOpenRouterCode(ctx context.Context, keysURL, code, verifier string) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"code":                  code,
		"code_verifier":         verifier,
		"code_challenge_method": "S256",
	})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, keysURL, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("finishing OpenRouter sign-in: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OpenRouter rejected the sign-in (HTTP %d)", resp.StatusCode)
	}
	var parsed struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Key == "" {
		return "", errors.New("OpenRouter's sign-in response had no API key")
	}
	return parsed.Key, nil
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating sign-in secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func page(title, message string) string {
	return `<!doctype html><meta charset="utf-8"><title>thinkingscript</title>
<body style="font: 16px system-ui, sans-serif; max-width: 32rem; margin: 20vh auto; padding: 0 1.5rem; text-align: center">
<div style="font-size: 3rem">🤯</div><h1 style="font-size: 1.5rem">` + title + `</h1><p>` + message + `</p></body>`
}
