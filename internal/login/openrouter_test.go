package login

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeOpenRouter stands in for the key-exchange endpoint and checks PKCE the
// way the real one does: the verifier must hash to the challenge from step 1.
func fakeOpenRouter(t *testing.T, challenge *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		sum := sha256.Sum256([]byte(body["code_verifier"]))
		if r.Method != http.MethodPost || body["code"] != "the-code" ||
			body["code_challenge_method"] != "S256" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != *challenge {
			http.Error(w, `{"error": "Invalid code or code_verifier"}`, http.StatusForbidden)
			return
		}
		io.WriteString(w, `{"key": "sk-or-v1-test"}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// browser plays the user: it reads the sign-in URL and hits the callback with
// whatever query the test wants OpenRouter to have sent back.
func browser(t *testing.T, challenge *string, reply func(signIn *url.URL) url.Values) func(string) error {
	return func(raw string) error {
		signIn, err := url.Parse(raw)
		if err != nil {
			t.Errorf("sign-in URL %q: %v", raw, err)
			return err
		}
		q := signIn.Query()
		*challenge = q.Get("code_challenge")
		callback := q.Get("callback_url")
		go func() {
			resp, err := http.Get(callback + "?" + reply(signIn).Encode())
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
}

func TestOpenRouterLogin(t *testing.T) {
	var challenge string
	var signIn *url.URL
	srv := fakeOpenRouter(t, &challenge)
	var out bytes.Buffer

	key, err := OpenRouter{
		KeyLabel: "thinkingscript",
		AuthURL:  "https://openrouter.example/auth",
		KeysURL:  srv.URL,
		Out:      &out,
		Timeout:  5 * time.Second,
		Open: browser(t, &challenge, func(u *url.URL) url.Values {
			signIn = u
			return url.Values{"code": {"the-code"}, "state": {u.Query().Get("state")}}
		}),
	}.Login(context.Background())

	if err != nil {
		t.Fatalf("Login() error = %v", err)
	}
	if key != "sk-or-v1-test" {
		t.Errorf("key = %q, want the key from the exchange", key)
	}
	q := signIn.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("key_label") != "thinkingscript" {
		t.Errorf("sign-in query = %v, want S256 and the key label", q)
	}
	if cb := q.Get("callback_url"); !strings.HasPrefix(cb, "http://localhost:") || !strings.HasSuffix(cb, "/callback") {
		t.Errorf("callback_url = %q, want a localhost callback", cb)
	}
	if strings.Contains(signIn.String(), "code_verifier") {
		t.Error("the verifier must never appear in the sign-in URL")
	}
	if !strings.Contains(out.String(), signIn.String()) {
		t.Error("the sign-in URL was not printed for users whose browser doesn't open")
	}
}

// A callback that doesn't carry our state is someone else's redirect: it must
// not complete the sign-in, and the real one must still work afterwards.
func TestOpenRouterLoginIgnoresForgedCallback(t *testing.T) {
	var challenge string
	srv := fakeOpenRouter(t, &challenge)

	key, err := OpenRouter{
		KeysURL: srv.URL,
		Timeout: 5 * time.Second,
		Open: func(raw string) error {
			signIn, _ := url.Parse(raw)
			q := signIn.Query()
			challenge = q.Get("code_challenge")
			go func() {
				forged, err := http.Get(q.Get("callback_url") + "?code=attacker-code&state=wrong")
				if err != nil {
					t.Errorf("forged callback: %v", err)
					return
				}
				forged.Body.Close()
				if forged.StatusCode != http.StatusBadRequest {
					t.Errorf("forged callback got HTTP %d, want 400", forged.StatusCode)
				}
				real, err := http.Get(q.Get("callback_url") + "?code=the-code&state=" + q.Get("state"))
				if err == nil {
					real.Body.Close()
				}
			}()
			return nil
		},
	}.Login(context.Background())

	if err != nil || key != "sk-or-v1-test" {
		t.Errorf("Login() = %q, %v; want the real callback to complete sign-in", key, err)
	}
}

func TestOpenRouterLoginCancelled(t *testing.T) {
	var challenge string
	srv := fakeOpenRouter(t, &challenge)

	_, err := OpenRouter{
		KeysURL: srv.URL,
		Timeout: 5 * time.Second,
		Open: browser(t, &challenge, func(u *url.URL) url.Values {
			return url.Values{"state": {u.Query().Get("state")}} // no code: the user said no
		}),
	}.Login(context.Background())

	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Errorf("Login() error = %v, want a cancelled error", err)
	}
}

func TestOpenRouterLoginRejectedCode(t *testing.T) {
	var challenge string
	srv := fakeOpenRouter(t, &challenge)

	_, err := OpenRouter{
		KeysURL: srv.URL,
		Timeout: 5 * time.Second,
		Open: browser(t, &challenge, func(u *url.URL) url.Values {
			return url.Values{"code": {"stale-code"}, "state": {u.Query().Get("state")}}
		}),
	}.Login(context.Background())

	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("Login() error = %v, want the rejection surfaced", err)
	}
}

func TestOpenRouterLoginTimesOut(t *testing.T) {
	_, err := OpenRouter{Timeout: 50 * time.Millisecond}.Login(context.Background())
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("Login() error = %v, want a timeout", err)
	}
}
