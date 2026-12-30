package login

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

var testProviders = []Provider{
	{Name: "openrouter", Label: "OpenRouter", Flow: "openrouter", Selected: "openai/a",
		Models: []Model{{"openai/a", "A"}, {"openai/b", "B"}}},
	{Name: "openai", Label: "OpenAI", Flow: "key", KeysPage: "https://platform.openai.com/api-keys",
		Selected: "gpt-a", Models: []Model{{"gpt-a", "A"}, {"gpt-b", "B"}}},
	{Name: "anthropic", Label: "Anthropic", Flow: "key", CLISignIn: "Sign in with Anthropic",
		Selected: "claude-a", Models: []Model{{"claude-a", "A"}}},
}

// visit runs a Chooser and hands the test the page URL the browser would open.
func visit(t *testing.T, c Chooser, user func(pageURL string, client *http.Client)) (*Choice, error) {
	t.Helper()
	c.Providers = testProviders
	if c.Timeout == 0 {
		c.Timeout = 5 * time.Second
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	c.Open = func(pageURL string) error {
		go user(pageURL, client)
		return nil
	}
	return c.Choose(context.Background())
}

func body(t *testing.T, resp *http.Response, err error) string {
	t.Helper()
	if err != nil {
		t.Errorf("request failed: %v", err)
		return ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return string(raw)
}

func tokenOf(pageURL string) string {
	u, _ := url.Parse(pageURL)
	return u.Query().Get("t")
}

func TestChooserPageListsProviders(t *testing.T) {
	var page, openai, anthropic string
	var csp string
	choice, err := visit(t, Chooser{}, func(pageURL string, client *http.Client) {
		resp, err := client.Get(pageURL)
		if err == nil {
			csp = resp.Header.Get("Content-Security-Policy")
		}
		page = body(t, resp, err)
		// Choosing a provider leads to a page with only that provider on it.
		resp, err = client.Get(pageURL + "&p=openai")
		openai = body(t, resp, err)
		resp, err = client.Get(pageURL + "&p=anthropic")
		anthropic = body(t, resp, err)
		client.PostForm(strings.Split(pageURL, "/?")[0]+"/key", url.Values{
			"t": {tokenOf(pageURL)}, "provider": {"openai"}, "key": {"  sk-pasted  "}, "model": {"gpt-b"},
		})
	})
	if err != nil {
		t.Fatalf("Choose() error = %v", err)
	}
	for _, want := range []string{"OpenRouter", "OpenAI", "Anthropic"} {
		if !strings.Contains(page, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if strings.Contains(page, `type="password"`) {
		t.Error("the first page should only offer the choice, not ask for a key")
	}
	if !strings.Contains(openai, "https://platform.openai.com/api-keys") || strings.Contains(openai, "Anthropic") {
		t.Errorf("the OpenAI step should show only OpenAI:\n%s", openai)
	}
	if !strings.Contains(anthropic, "Sign in with Anthropic") {
		t.Error("the Anthropic step is missing its sign-in button")
	}
	if regexp.MustCompile(`(?i)<script|src="http|href="http[^"]*\.css`).MatchString(page) {
		t.Error("page must not run scripts or load anything from another site")
	}
	if !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("Content-Security-Policy = %q, want default-src 'none'", csp)
	}
	if choice.Provider != "openai" || choice.APIKey != "sk-pasted" || choice.Model != "gpt-b" || choice.UseCLI {
		t.Errorf("choice = %+v, want openai with the trimmed key and gpt-b", choice)
	}
}

func TestChooserOpenRouterSignIn(t *testing.T) {
	var challenge string
	keys := fakeOpenRouter(t, &challenge)

	choice, err := visit(t, Chooser{KeyLabel: "thinkingscript", AuthURL: "https://openrouter.example/auth", KeysURL: keys.URL},
		func(pageURL string, client *http.Client) {
			base := strings.Split(pageURL, "/?")[0]
			// Don't follow the redirect to OpenRouter; play its part instead.
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			resp, err := client.PostForm(base+"/openrouter", url.Values{
				"t": {tokenOf(pageURL)}, "provider": {"openrouter"}, "model": {"openai/b"},
			})
			if err != nil {
				t.Errorf("starting sign-in: %v", err)
				return
			}
			resp.Body.Close()
			signIn, _ := url.Parse(resp.Header.Get("Location"))
			q := signIn.Query()
			if signIn.Host != "openrouter.example" || q.Get("callback_url") != base+"/callback" || q.Get("key_label") != "thinkingscript" {
				t.Errorf("redirect = %s, want OpenRouter with our callback and label", signIn)
			}
			challenge = q.Get("code_challenge")

			forged, err := client.Get(base + "/callback?code=the-code&state=wrong")
			if err == nil {
				forged.Body.Close()
				if forged.StatusCode != http.StatusBadRequest {
					t.Errorf("forged callback got HTTP %d, want 400", forged.StatusCode)
				}
			}
			resp, err = client.Get(base + "/callback?code=the-code&state=" + q.Get("state"))
			done := body(t, resp, err)
			if !strings.Contains(done, "OpenRouter is connected") {
				t.Errorf("closing page = %.200q, want the connected message", done)
			}
		})

	if err != nil {
		t.Fatalf("Choose() error = %v", err)
	}
	if choice.Provider != "openrouter" || choice.APIKey != "sk-or-v1-test" || choice.Model != "openai/b" {
		t.Errorf("choice = %+v, want openrouter with the exchanged key and openai/b", choice)
	}
}

func TestChooserHandsOffToProviderCLI(t *testing.T) {
	choice, err := visit(t, Chooser{}, func(pageURL string, client *http.Client) {
		client.PostForm(strings.Split(pageURL, "/?")[0]+"/cli", url.Values{
			"t": {tokenOf(pageURL)}, "provider": {"anthropic"}, "model": {"not-on-the-menu"},
		})
	})
	if err != nil {
		t.Fatalf("Choose() error = %v", err)
	}
	if choice.Provider != "anthropic" || !choice.UseCLI || choice.APIKey != "" {
		t.Errorf("choice = %+v, want an anthropic CLI hand-off with no key", choice)
	}
	if choice.Model != "claude-a" {
		t.Errorf("Model = %q, want the default when the posted model isn't one we offered", choice.Model)
	}
}

// Other sites and programs can reach a localhost port. None of them may read
// the page or submit a key to it.
func TestChooserRejectsStrangers(t *testing.T) {
	_, err := visit(t, Chooser{Timeout: 400 * time.Millisecond}, func(pageURL string, client *http.Client) {
		base := strings.Split(pageURL, "/?")[0]
		token := tokenOf(pageURL)
		form := url.Values{"t": {token}, "provider": {"openai"}, "key": {"sk-evil"}}

		check := func(name string, req *http.Request) {
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s: HTTP %d, want 403", name, resp.StatusCode)
			}
		}

		noToken, _ := http.NewRequest("GET", base+"/", nil)
		check("page without the token", noToken)

		wrongToken, _ := http.NewRequest("POST", base+"/key", strings.NewReader(url.Values{"t": {"guess"}, "provider": {"openai"}, "key": {"sk-evil"}}.Encode()))
		wrongToken.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		check("key post with a wrong token", wrongToken)

		foreignOrigin, _ := http.NewRequest("POST", base+"/key", strings.NewReader(form.Encode()))
		foreignOrigin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		foreignOrigin.Header.Set("Origin", "https://evil.example")
		check("key post from another site", foreignOrigin)

		rebound, _ := http.NewRequest("POST", base+"/key", strings.NewReader(form.Encode()))
		rebound.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rebound.Host = "evil.example"
		check("key post under another hostname", rebound)
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("Choose() error = %v, want no choice to have been accepted", err)
	}
}

func TestChooserRejectsBlankKey(t *testing.T) {
	var page string
	_, err := visit(t, Chooser{Timeout: 400 * time.Millisecond}, func(pageURL string, client *http.Client) {
		resp, err := client.PostForm(strings.Split(pageURL, "/?")[0]+"/key", url.Values{
			"t": {tokenOf(pageURL)}, "provider": {"openai"}, "key": {"two words"},
		})
		page = body(t, resp, err)
	})
	if err == nil {
		t.Error("a malformed key was accepted")
	}
	if !strings.Contains(page, "doesn&#39;t look like an API key") {
		t.Errorf("page = %.200q, want the error shown with the form", page)
	}
}

// A browser posts a page's forms with "Origin: null" when the page's referrer
// policy is no-referrer, and the guard refuses that. The policy has to let the
// real origin through to our own server.
func TestChooserFormsWorkFromABrowser(t *testing.T) {
	choice, err := visit(t, Chooser{}, func(pageURL string, client *http.Client) {
		resp, err := client.Get(pageURL)
		if err != nil {
			t.Errorf("get: %v", err)
			return
		}
		resp.Body.Close()
		if got := resp.Header.Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("Referrer-Policy = %q, want same-origin", got)
		}
		base := strings.Split(pageURL, "/?")[0]
		form := url.Values{"t": {tokenOf(pageURL)}, "provider": {"openai"}, "key": {"sk-browser"}}
		post := func(origin string) int {
			req, _ := http.NewRequest("POST", base+"/key", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("post: %v", err)
				return 0
			}
			resp.Body.Close()
			return resp.StatusCode
		}
		if code := post("null"); code != http.StatusForbidden {
			t.Errorf("Origin null: status %d, want 403", code)
		}
		if code := post(base); code != http.StatusOK {
			t.Errorf("own origin: status %d, want 200", code)
		}
	})
	if err != nil || choice.APIKey != "sk-browser" {
		t.Fatalf("choice = %+v, err = %v", choice, err)
	}
}
