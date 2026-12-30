package login

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeOpenAI stands in for auth.openai.com: it publishes a signing key, and
// trades codes and refresh tokens for tokens.
type fakeOpenAI struct {
	t      *testing.T
	srv    *httptest.Server
	key    *rsa.PrivateKey
	scope  string
	nonce  string // set by the "browser" from the sign-in link
	sub    string
	grants []url.Values
}

func newFakeOpenAI(t *testing.T) *fakeOpenAI {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeOpenAI{t: t, key: key, scope: chatGPTScopes, sub: "user-1"}
	mux := http.NewServeMux()
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.grants = append(f.grants, r.PostForm)
		if r.PostForm.Get("refresh_token") == "revoked" {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error": "invalid_grant"}`))
			return
		}
		n := len(f.grants)
		json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "access-" + string(rune('0'+n)),
			"refresh_token": "refresh-" + string(rune('0'+n)),
			"id_token":      f.idToken(r.PostForm.Get("client_id"), f.nonce),
			"token_type":    "Bearer",
			"expires_in":    3600,
			"scope":         f.scope,
		})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOpenAI) idToken(aud, nonce string) string {
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	signed := enc(map[string]string{"alg": "RS256", "kid": "k1"}) + "." + enc(map[string]any{
		"iss": f.srv.URL, "sub": f.sub, "aud": aud, "nonce": nonce,
		"email": "me@example.com", "exp": time.Now().Add(time.Hour).Unix(),
	})
	digest := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// session is a ChatGPT pointed at the fake, whose "browser" answers the
// sign-in link with whatever reply returns.
func (f *fakeOpenAI) session(dir string, links *[]url.Values, reply func(q url.Values) url.Values) ChatGPT {
	return ChatGPT{
		Dir: dir, Timeout: 5 * time.Second,
		AuthURL: f.srv.URL + "/authorize", TokenURL: f.srv.URL + "/token",
		JWKSURL: f.srv.URL + "/jwks", Issuer: f.srv.URL,
		Open: func(link string) error {
			u, err := url.Parse(link)
			if err != nil {
				return err
			}
			q := u.Query()
			if links != nil {
				*links = append(*links, q)
			}
			f.nonce = q.Get("nonce")
			go func() {
				resp, err := http.Get(q.Get("redirect_uri") + "?" + reply(q).Encode())
				if err == nil {
					resp.Body.Close()
				}
			}()
			return nil
		},
	}
}

func approve(clientID string) func(url.Values) url.Values {
	return func(q url.Values) url.Values {
		v := url.Values{"code": {"the-code"}, "state": {q.Get("state")}}
		if clientID != "" {
			v.Set("client_id", clientID)
		}
		return v
	}
}

func TestChatGPTLogin(t *testing.T) {
	f := newFakeOpenAI(t)
	dir := t.TempDir()
	var links []url.Values
	creds, err := f.session(dir, &links, approve("oaiapp_123")).Login(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	q := links[0]
	for name, want := range map[string]string{
		"client_id": "dynamic_agent_client", "agent_name_hint": "ThinkingScript",
		"response_type": "code", "resource": "https://api.openai.com/v1",
		"code_challenge_method": "S256", "scope": chatGPTScopes,
	} {
		if q.Get(name) != want {
			t.Errorf("sign-in link %s = %q, want %q", name, q.Get(name), want)
		}
	}
	if !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") || !strings.HasSuffix(q.Get("redirect_uri"), "/auth/callback") {
		t.Errorf("redirect_uri = %q, want 127.0.0.1 and /auth/callback", q.Get("redirect_uri"))
	}
	if !strings.HasPrefix(q.Get("ext_agent_host_id"), "urn:uuid:") {
		t.Errorf("ext_agent_host_id = %q", q.Get("ext_agent_host_id"))
	}

	// The code is exchanged with the issued client ID and the PKCE verifier.
	g := f.grants[0]
	challenge := sha256.Sum256([]byte(g.Get("code_verifier")))
	if g.Get("client_id") != "oaiapp_123" || g.Get("code") != "the-code" ||
		base64.RawURLEncoding.EncodeToString(challenge[:]) != q.Get("code_challenge") ||
		g.Get("redirect_uri") != q.Get("redirect_uri") || g.Get("resource") != ChatGPTResource {
		t.Errorf("token request = %v", g)
	}

	if creds.ClientID != "oaiapp_123" || creds.Email != "me@example.com" || creds.Subject != "user-1" || creds.AccessToken != "access-1" {
		t.Errorf("credentials = %+v", creds)
	}
	info, err := os.Stat(filepath.Join(dir, "credentials.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Errorf("credentials file: %v, mode %v, want 0600", err, info.Mode().Perm())
	}

	// A second sign-in reuses the registration and the host ID.
	if _, err := f.session(dir, &links, approve("")).Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	again := links[1]
	if again.Get("client_id") != "oaiapp_123" || again.Get("agent_name_hint") != "" ||
		again.Get("login_hint") != "me@example.com" || again.Get("id_token_hint") == "" ||
		again.Get("ext_agent_host_id") != q.Get("ext_agent_host_id") {
		t.Errorf("second sign-in link = %v", again)
	}
}

func TestChatGPTLoginRejections(t *testing.T) {
	tests := []struct {
		name  string
		setup func(f *fakeOpenAI)
		reply func(q url.Values) url.Values
		want  string
	}{
		{"cancelled", nil, func(q url.Values) url.Values {
			return url.Values{"error": {"access_denied"}, "state": {q.Get("state")}}
		}, "not completed"},
		{"no registration", nil, approve(""), "client registration"},
		{"token for another attempt", func(f *fakeOpenAI) {
			f.srv.Config.Handler = swapNonce(f)
		}, approve("oaiapp_123"), "doesn't belong to this sign-in"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeOpenAI(t)
			if tt.setup != nil {
				tt.setup(f)
			}
			dir := t.TempDir()
			_, err := f.session(dir, nil, tt.reply).Login(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one containing %q", err, tt.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "credentials.json")); err == nil {
				t.Error("credentials were saved after a failed sign-in")
			}
		})
	}
}

// swapNonce makes the fake sign ID tokens for some other sign-in attempt.
func swapNonce(f *fakeOpenAI) http.Handler {
	inner := f.srv.Config.Handler
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.nonce = "someone-else"
		inner.ServeHTTP(w, r)
	})
}

func TestChatGPTLoginIgnoresForgedCallback(t *testing.T) {
	f := newFakeOpenAI(t)
	s := f.session(t.TempDir(), nil, func(q url.Values) url.Values {
		return url.Values{"code": {"stolen"}, "state": {"guess"}, "client_id": {"oaiapp_evil"}}
	})
	s.Timeout = 300 * time.Millisecond
	if _, err := s.Login(context.Background()); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if len(f.grants) != 0 {
		t.Errorf("a forged callback reached the token endpoint: %v", f.grants)
	}
}

func TestChatGPTLoginWithoutPlanAccess(t *testing.T) {
	f := newFakeOpenAI(t)
	f.scope = "openid profile email offline_access"
	s := f.session(t.TempDir(), nil, approve("oaiapp_123"))
	if _, err := s.Login(context.Background()); !errors.Is(err, ErrChatGPTPlanDeclined) {
		t.Fatalf("Login err = %v, want ErrChatGPTPlanDeclined", err)
	}
	if _, err := s.AccessToken(context.Background()); !errors.Is(err, ErrChatGPTPlanDeclined) {
		t.Fatalf("AccessToken err = %v, want ErrChatGPTPlanDeclined", err)
	}
}

func TestChatGPTAccessTokenRenews(t *testing.T) {
	f := newFakeOpenAI(t)
	s := f.session(t.TempDir(), nil, approve("oaiapp_123"))
	if _, err := s.Login(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Fresh: used as is.
	if token, err := s.AccessToken(context.Background()); err != nil || token != "access-1" {
		t.Fatalf("token = %q, %v; want access-1", token, err)
	}
	if len(f.grants) != 1 {
		t.Fatalf("a fresh token was renewed: %v", f.grants)
	}

	// Nearly expired: renewed with the refresh token, and the rotation saved.
	creds, _ := s.Load()
	creds.SavedAt = time.Now().Add(-58 * time.Minute)
	if err := s.save(creds); err != nil {
		t.Fatal(err)
	}
	if token, err := s.AccessToken(context.Background()); err != nil || token != "access-2" {
		t.Fatalf("token = %q, %v; want access-2", token, err)
	}
	g := f.grants[1]
	if g.Get("grant_type") != "refresh_token" || g.Get("refresh_token") != "refresh-1" || g.Get("client_id") != "oaiapp_123" {
		t.Errorf("refresh request = %v", g)
	}
	creds, _ = s.Load()
	if creds.RefreshToken != "refresh-2" || creds.Email != "me@example.com" {
		t.Errorf("saved after renewal = %+v", creds)
	}

	// A session OpenAI no longer honours says how to fix it.
	creds.RefreshToken, creds.SavedAt = "revoked", time.Now().Add(-2*time.Hour)
	s.save(creds)
	if _, err := s.AccessToken(context.Background()); err == nil || !strings.Contains(err.Error(), "thought login chatgpt") {
		t.Errorf("err = %v, want one pointing at `thought login chatgpt`", err)
	}
}

func TestChatGPTRejectsBadIDTokens(t *testing.T) {
	f := newFakeOpenAI(t)
	s := f.session(t.TempDir(), nil, nil)
	good := f.idToken("oaiapp_123", "n1")
	if _, err := s.verifyIDToken(context.Background(), good, "oaiapp_123", "n1"); err != nil {
		t.Fatalf("a good token was rejected: %v", err)
	}

	parts := strings.Split(good, ".")
	forged, _ := json.Marshal(map[string]any{"iss": f.srv.URL, "sub": "victim", "aud": "oaiapp_123", "nonce": "n1", "exp": time.Now().Add(time.Hour).Unix()})
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","kid":"k1"}`))
	for name, token := range map[string]string{
		"edited payload": parts[0] + "." + base64.RawURLEncoding.EncodeToString(forged) + "." + parts[2],
		"alg none":       unsigned + "." + parts[1] + ".",
		"other client":   f.idToken("oaiapp_other", "n1"),
	} {
		if _, err := s.verifyIDToken(context.Background(), token, "oaiapp_123", "n1"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestChatGPTModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"models": [
          {"slug": "gpt-a", "display_name": "GPT A", "visibility": "list"},
          {"slug": "gpt-hidden", "display_name": "Hidden", "visibility": "hide"}]}`))
	}))
	defer srv.Close()
	models, err := ChatGPTModels(context.Background(), srv.URL, "tok")
	if err != nil || len(models) != 1 || models[0].ID != "gpt-a" || models[0].Label != "GPT A" {
		t.Errorf("models = %+v, %v", models, err)
	}
}
