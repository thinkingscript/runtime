package login

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

//go:embed chooser.html
var chooserHTML string

var chooserTemplate = template.Must(template.New("chooser").Parse(chooserHTML))

// Model is one entry in a provider's model menu.
type Model struct {
	ID, Label string
}

// Provider describes one choice on the sign-in page.
type Provider struct {
	Name  string // agent name, e.g. "openrouter"
	Label string
	Blurb string
	// Flow is how this provider connects: "openrouter" (browser sign-in),
	// or "key" (create a key on KeysPage and paste it).
	Flow           string
	KeysPage       string
	KeyPlaceholder string
	// CLISignIn offers a button that hands off to the provider's own sign-in
	// tool, run by the caller. The label names it.
	CLISignIn string
	CLINote   string // one line under that button
	Models    []Model
	Selected  string // model pre-selected in the menu
}

// Choice is what the user picked on the sign-in page.
type Choice struct {
	Provider string
	Model    string
	// APIKey is set unless UseCLI is: then the caller runs the provider's own
	// sign-in tool and no key changes hands.
	APIKey string
	UseCLI bool
}

// Chooser serves a local page where the user picks a provider and connects it.
type Chooser struct {
	Providers []Provider
	// KeyLabel names the key an OpenRouter sign-in creates.
	KeyLabel string
	Open     func(url string) error
	Out      io.Writer
	// Timeout bounds the whole visit. Zero means ten minutes.
	Timeout time.Duration

	// AuthURL and KeysURL override OpenRouter's endpoints, for tests.
	AuthURL, KeysURL string
}

type chooserPage struct {
	Token     string
	Providers []Provider
	Error     string
	Step      *Provider // set on the page where one provider's key is pasted
	Done      *Provider // set on the closing page
	CLI       bool      // closing page: sign-in continues in the provider's tool
}

// Choose opens the page and waits for the user to connect a provider.
func (c Chooser) Choose(ctx context.Context) (*Choice, error) {
	authURL, keysURL := c.AuthURL, c.KeysURL
	if authURL == "" {
		authURL = openRouterAuthURL
	}
	if keysURL == "" {
		keysURL = openRouterKeysURL
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	out := c.Out
	if out == nil {
		out = io.Discard
	}

	// The token in the page URL is what proves a request came from the page we
	// opened, rather than from some other site or program poking at the port.
	token, err := randomToken()
	if err != nil {
		return nil, err
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("starting sign-in page: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listeners := []net.Listener{listener}
	if l6, err := net.Listen("tcp", fmt.Sprintf("[::1]:%d", port)); err == nil {
		listeners = append(listeners, l6)
	}
	origin := fmt.Sprintf("http://localhost:%d", port)

	byName := map[string]*Provider{}
	for i := range c.Providers {
		byName[c.Providers[i].Name] = &c.Providers[i]
	}
	// modelFor accepts only a model the page offered for that provider.
	modelFor := func(p *Provider, id string) string {
		for _, m := range p.Models {
			if m.ID == id {
				return id
			}
		}
		return p.Selected
	}

	var (
		mu      sync.Mutex
		pending struct{ state, verifier, model string } // OpenRouter sign-in in flight
	)
	got := make(chan *Choice, 1)
	finish := func(choice *Choice) {
		select {
		case got <- choice:
		default:
		}
	}

	render := func(w http.ResponseWriter, status int, page chooserPage) {
		page.Token = token
		if page.Providers == nil {
			page.Providers = c.Providers
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("Connection", "close") // nothing lingers once the page is done
		// same-origin, not no-referrer: with no-referrer a browser posts the
		// page's forms with "Origin: null", which the guard below must refuse.
		// Nothing is sent to other sites either way.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		// Nothing loads from anywhere else, and forms may only post back here.
		// (The OpenRouter hand-off is a link-style navigation, not a form target.)
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self' "+originOf(authURL)+"; base-uri 'none'; frame-ancestors 'none'")
		w.WriteHeader(status)
		chooserTemplate.Execute(w, page)
	}

	// guard rejects anything that isn't our own page talking to us: a wrong
	// Host (DNS rebinding), a foreign Origin, or a missing token.
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			host := r.Host
			if host != fmt.Sprintf("localhost:%d", port) && host != fmt.Sprintf("127.0.0.1:%d", port) && host != fmt.Sprintf("[::1]:%d", port) {
				http.Error(w, "wrong host", http.StatusForbidden)
				return
			}
			if o := r.Header.Get("Origin"); o != "" && o != "http://"+host {
				http.Error(w, "wrong origin", http.StatusForbidden)
				return
			}
			sent := r.URL.Query().Get("t")
			if r.Method == http.MethodPost {
				sent = r.PostFormValue("t")
			}
			if subtle.ConstantTimeCompare([]byte(sent), []byte(token)) != 1 {
				http.Error(w, "This sign-in page has expired. Run `thought login` again.", http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", guard(func(w http.ResponseWriter, r *http.Request) {
		// Picking a key provider leads to its own small page; a provider the
		// page doesn't know just shows the choices again.
		page := chooserPage{}
		if p := byName[r.URL.Query().Get("p")]; p != nil && p.Flow != "openrouter" {
			page.Step = p
		}
		render(w, http.StatusOK, page)
	}))

	// OpenRouter: start a PKCE sign-in and send the browser there.
	mux.HandleFunc("POST /openrouter", guard(func(w http.ResponseWriter, r *http.Request) {
		p := byName[r.PostFormValue("provider")]
		if p == nil || p.Flow != "openrouter" {
			http.Error(w, "unknown provider", http.StatusBadRequest)
			return
		}
		verifier, err1 := randomToken()
		state, err2 := randomToken()
		if err1 != nil || err2 != nil {
			http.Error(w, "could not start sign-in", http.StatusInternalServerError)
			return
		}
		mu.Lock()
		pending.state, pending.verifier, pending.model = state, verifier, modelFor(p, r.PostFormValue("model"))
		mu.Unlock()

		sum := sha256.Sum256([]byte(verifier))
		params := url.Values{
			"callback_url":          {origin + "/callback"},
			"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
			"code_challenge_method": {"S256"},
			"state":                 {state},
		}
		if c.KeyLabel != "" {
			params.Set("key_label", c.KeyLabel)
		}
		http.Redirect(w, r, authURL+"?"+params.Encode(), http.StatusSeeOther)
	}))

	// OpenRouter sends the browser back here. The state value, not the page
	// token, is what ties this request to the sign-in we started.
	mux.HandleFunc("GET /callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		state, verifier, model := pending.state, pending.verifier, pending.model
		mu.Unlock()
		if state == "" || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "This sign-in link doesn't match the one thinkingscript started.", http.StatusBadRequest)
			return
		}
		mu.Lock()
		pending.state = "" // one use
		mu.Unlock()

		var p *Provider
		for i := range c.Providers {
			if c.Providers[i].Flow == "openrouter" {
				p = &c.Providers[i]
			}
		}
		if q.Get("code") == "" {
			render(w, http.StatusOK, chooserPage{Error: "The OpenRouter sign-in was cancelled. Pick a provider to try again."})
			return
		}
		key, err := exchangeOpenRouterCode(r.Context(), keysURL, q.Get("code"), verifier)
		if err != nil {
			render(w, http.StatusOK, chooserPage{Error: "OpenRouter sign-in didn't finish (" + err.Error() + "). Pick a provider to try again."})
			return
		}
		render(w, http.StatusOK, chooserPage{Done: p})
		finish(&Choice{Provider: p.Name, Model: model, APIKey: key})
	})

	// Pasted API key.
	mux.HandleFunc("POST /key", guard(func(w http.ResponseWriter, r *http.Request) {
		p := byName[r.PostFormValue("provider")]
		if p == nil {
			http.Error(w, "unknown provider", http.StatusBadRequest)
			return
		}
		key := strings.TrimSpace(r.PostFormValue("key"))
		if key == "" || strings.ContainsAny(key, " \t\r\n") {
			render(w, http.StatusOK, chooserPage{Step: p, Error: "That doesn't look like an API key. Paste the whole key, with nothing else."})
			return
		}
		render(w, http.StatusOK, chooserPage{Done: p})
		finish(&Choice{Provider: p.Name, Model: modelFor(p, r.PostFormValue("model")), APIKey: key})
	}))

	// Hand off to the provider's own sign-in tool.
	mux.HandleFunc("POST /cli", guard(func(w http.ResponseWriter, r *http.Request) {
		p := byName[r.PostFormValue("provider")]
		if p == nil || p.CLISignIn == "" {
			http.Error(w, "unknown provider", http.StatusBadRequest)
			return
		}
		render(w, http.StatusOK, chooserPage{Done: p, CLI: true})
		finish(&Choice{Provider: p.Name, Model: modelFor(p, r.PostFormValue("model")), UseCLI: true})
	}))

	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	for _, l := range listeners {
		go server.Serve(l)
	}
	defer func() {
		// Let the closing page finish sending before the listener goes away.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		server.Shutdown(ctx)
	}()

	pageURL := origin + "/?t=" + token
	fmt.Fprintf(out, "\n  Opening your browser to choose a provider.\n  If it doesn't open, visit:\n\n  %s\n\n", pageURL)
	if c.Open != nil {
		_ = c.Open(pageURL) // the printed URL is the fallback
	}

	select {
	case choice := <-got:
		return choice, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("timed out after %s waiting for the sign-in page", timeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "'none'"
	}
	return u.Scheme + "://" + u.Host
}
