package login

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// OpenAI's Sign in with ChatGPT, for open-source tools that run on the user's
// own machine: https://developers.openai.com/siwc. The user signs in at
// OpenAI, which registers this installation as a client of their account and
// lets it spend from their ChatGPT plan. No API key and no client secret.
const (
	chatGPTAuthURL  = "https://auth.openai.com/api/accounts/authorize"
	chatGPTTokenURL = "https://auth.openai.com/api/accounts/oauth/token"
	chatGPTJWKSURL  = "https://auth.openai.com/.well-known/jwks.json"
	chatGPTIssuer   = "https://auth.openai.com"
	// ChatGPTResource is the API the tokens are for.
	ChatGPTResource = "https://api.openai.com/v1"
	// ChatGPTUsageURL is where a user reviews and limits what apps spend.
	ChatGPTUsageURL = "https://chatgpt.com/settings/usage"

	chatGPTPlanScope = "chatgpt.tokens.use.direct"
	chatGPTScopes    = "openid profile email offline_access resource.invoke " + chatGPTPlanScope
	chatGPTAgentName = "ThinkingScript"
	// The registration entry point; the real client ID comes back on the callback.
	chatGPTDynamicClient = "dynamic_agent_client"
	chatGPTCallbackPath  = "/auth/callback"
	chatGPTCallbackPort  = 1455
)

// ErrChatGPTPlanDeclined means the sign-in worked but the user didn't let this
// app use their plan.
var ErrChatGPTPlanDeclined = errors.New("signed in, but use of your ChatGPT plan wasn't allowed")

// ChatGPTCredentials is one signed-in ChatGPT account, as saved on disk.
type ChatGPTCredentials struct {
	Email        string    `json:"email"`
	Issuer       string    `json:"issuer"`
	Subject      string    `json:"subject"`
	ClientID     string    `json:"client_id"`
	HostID       string    `json:"ext_agent_host_id"`
	IDToken      string    `json:"id_token"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	ExpiresIn    int       `json:"expires_in"`
	Scopes       []string  `json:"scopes"`
	SavedAt      time.Time `json:"saved_at"`
}

func (c *ChatGPTCredentials) expiresAt() time.Time {
	return c.SavedAt.Add(time.Duration(c.ExpiresIn) * time.Second)
}

// ChatGPT signs in with ChatGPT and keeps the resulting session fresh.
type ChatGPT struct {
	// Dir holds the credentials and this machine's host ID.
	Dir  string
	Open func(url string) error
	Out  io.Writer
	// Timeout bounds the browser visit. Zero means ten minutes.
	Timeout time.Duration

	// Overrides for tests.
	AuthURL, TokenURL, JWKSURL, Issuer string
}

func (c ChatGPT) credentialsPath() string { return filepath.Join(c.Dir, "credentials.json") }

func (c ChatGPT) endpoints() (auth, token, jwks, issuer string) {
	auth, token, jwks, issuer = chatGPTAuthURL, chatGPTTokenURL, chatGPTJWKSURL, chatGPTIssuer
	if c.AuthURL != "" {
		auth = c.AuthURL
	}
	if c.TokenURL != "" {
		token = c.TokenURL
	}
	if c.JWKSURL != "" {
		jwks = c.JWKSURL
	}
	if c.Issuer != "" {
		issuer = c.Issuer
	}
	return
}

// Load reads the saved account, or returns an error wrapping os.ErrNotExist.
func (c ChatGPT) Load() (*ChatGPTCredentials, error) {
	data, err := os.ReadFile(c.credentialsPath())
	if err != nil {
		return nil, err
	}
	var creds ChatGPTCredentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("reading ChatGPT credentials: %w", err)
	}
	return &creds, nil
}

// save writes the credentials atomically, readable only by the owner.
func (c ChatGPT) save(creds *ChatGPTCredentials) error {
	if err := os.MkdirAll(c.Dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(c.Dir, "credentials-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.credentialsPath())
}

// hostID returns this machine's stable, opaque identifier, creating it on
// first use. It is not a credential.
func (c ChatGPT) hostID() (string, error) {
	path := filepath.Join(c.Dir, "host-id")
	if data, err := os.ReadFile(path); err == nil && strings.HasPrefix(string(data), "urn:uuid:") {
		return strings.TrimSpace(string(data)), nil
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 9562 variant
	id := fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	if err := os.MkdirAll(c.Dir, 0700); err != nil {
		return "", err
	}
	return id, os.WriteFile(path, []byte(id+"\n"), 0600)
}

// Login runs the browser sign-in and saves the account. A machine that has
// signed in before reuses its registration instead of creating another.
func (c ChatGPT) Login(ctx context.Context) (*ChatGPTCredentials, error) {
	authURL, _, _, _ := c.endpoints()
	out := c.Out
	if out == nil {
		out = io.Discard
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}

	host, err := c.hostID()
	if err != nil {
		return nil, fmt.Errorf("preparing sign-in: %w", err)
	}
	previous, _ := c.Load()

	// The callback must be on 127.0.0.1 (not localhost) at this exact path;
	// only the port may differ between sign-ins.
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", chatGPTCallbackPort))
	if err != nil {
		listener, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("starting sign-in listener: %w", err)
		}
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d%s", listener.Addr().(*net.TCPAddr).Port, chatGPTCallbackPath)

	state, err1 := randomToken()
	nonce, err2 := randomToken()
	verifier, err3 := randomToken()
	if err := errors.Join(err1, err2, err3); err != nil {
		listener.Close()
		return nil, err
	}
	challenge := sha256.Sum256([]byte(verifier))

	params := url.Values{
		"response_type":         {"code"},
		"redirect_uri":          {redirect},
		"scope":                 {chatGPTScopes},
		"resource":              {ChatGPTResource},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"ext_agent_host_id":     {host},
	}
	clientID := ""
	if previous != nil && previous.ClientID != "" {
		clientID = previous.ClientID
		params.Set("client_id", clientID)
		if previous.IDToken != "" {
			params.Set("id_token_hint", previous.IDToken)
		}
		if previous.Email != "" {
			params.Set("login_hint", previous.Email)
		}
	} else {
		params.Set("client_id", chatGPTDynamicClient)
		params.Set("agent_name_hint", chatGPTAgentName)
	}

	type result struct {
		code, clientID string
		err            error
	}
	got := make(chan result, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+chatGPTCallbackPath, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, page("Sign-in didn't match", "This link doesn't belong to the sign-in thinkingscript started. Run `thought login chatgpt` again."))
			return
		}
		res := result{code: q.Get("code"), clientID: q.Get("client_id")}
		switch {
		case q.Get("error") != "":
			res.err = fmt.Errorf("sign-in was not completed (%s)", q.Get("error"))
		case res.code == "":
			res.err = errors.New("sign-in returned no code")
		}
		if res.err != nil {
			io.WriteString(w, page("Sign-in cancelled", "Nothing was connected. You can close this tab and try again from your terminal."))
		} else {
			io.WriteString(w, page("Signed in with ChatGPT", "You can close this tab and go back to your terminal."))
		}
		select {
		case got <- res:
		default:
		}
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go server.Serve(listener)
	defer func() {
		shut, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		server.Shutdown(shut)
	}()

	// The URL can carry an ID token hint, so it is opened but never printed in full.
	target := authURL + "?" + params.Encode()
	fmt.Fprintln(out, "\n  Opening your browser to sign in with ChatGPT.")
	opened := c.Open != nil && c.Open(target) == nil
	if !opened {
		fmt.Fprintf(out, "  Couldn't open a browser. Visit this link on this computer:\n\n  %s\n\n", target)
	}

	var res result
	select {
	case res = <-got:
	case <-time.After(timeout):
		return nil, fmt.Errorf("timed out after %s waiting for the ChatGPT sign-in", timeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if res.err != nil {
		return nil, res.err
	}
	switch {
	case clientID == "" && res.clientID == "":
		return nil, errors.New("sign-in didn't return a client registration")
	case clientID == "":
		clientID = res.clientID
	case res.clientID != "" && res.clientID != clientID:
		return nil, errors.New("sign-in came back for a different registration than the one saved here")
	}

	tokens, err := c.exchange(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {res.code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirect},
		"resource":      {ChatGPTResource},
	})
	if err != nil {
		return nil, err
	}
	claims, err := c.verifyIDToken(ctx, tokens.IDToken, clientID, nonce)
	if err != nil {
		return nil, fmt.Errorf("checking the sign-in: %w", err)
	}
	if previous != nil && previous.Subject != "" && previous.ClientID == clientID && previous.Subject != claims.Subject {
		return nil, errors.New("that is a different ChatGPT account from the one saved here; remove " + c.credentialsPath() + " to switch accounts")
	}

	creds := tokens.credentials(clientID, host)
	creds.Email, creds.Subject, creds.Issuer = claims.Email, claims.Subject, claims.Issuer
	if err := c.save(creds); err != nil {
		return nil, fmt.Errorf("saving ChatGPT credentials: %w", err)
	}
	if !slices.Contains(creds.Scopes, chatGPTPlanScope) {
		return creds, ErrChatGPTPlanDeclined
	}
	return creds, nil
}

// AccessToken returns a token that is good for at least a few minutes,
// renewing the session first if it is about to expire.
func (c ChatGPT) AccessToken(ctx context.Context) (string, error) {
	creds, err := c.Load()
	if err != nil {
		return "", err
	}
	if !slices.Contains(creds.Scopes, chatGPTPlanScope) {
		return "", ErrChatGPTPlanDeclined
	}
	if time.Until(creds.expiresAt()) > 5*time.Minute {
		return creds.AccessToken, nil
	}

	// Refresh tokens rotate, so two runs must not renew at the same time.
	unlock, err := c.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	if creds, err = c.Load(); err != nil { // another run may have renewed it meanwhile
		return "", err
	}
	if time.Until(creds.expiresAt()) > 5*time.Minute {
		return creds.AccessToken, nil
	}

	tokens, err := c.exchange(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {creds.ClientID},
		"refresh_token": {creds.RefreshToken},
		"resource":      {ChatGPTResource},
	})
	if err != nil {
		return "", fmt.Errorf("your ChatGPT sign-in could not be renewed (%w) — run `thought login chatgpt` again", err)
	}
	renewed := tokens.credentials(creds.ClientID, creds.HostID)
	renewed.Email, renewed.Subject, renewed.Issuer = creds.Email, creds.Subject, creds.Issuer
	if renewed.IDToken == "" {
		renewed.IDToken = creds.IDToken
	}
	if renewed.RefreshToken == "" {
		renewed.RefreshToken = creds.RefreshToken
	}
	if len(renewed.Scopes) == 0 {
		renewed.Scopes = creds.Scopes
	}
	if err := c.save(renewed); err != nil {
		return "", fmt.Errorf("saving ChatGPT credentials: %w", err)
	}
	return renewed.AccessToken, nil
}

// lock takes a simple cross-process lock on the credentials.
func (c ChatGPT) lock(ctx context.Context) (func(), error) {
	path := filepath.Join(c.Dir, "refresh.lock")
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		// A lock left behind by a run that died is ignored after a while.
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > 30*time.Second {
			os.Remove(path)
			continue
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

type chatGPTTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

func (t *chatGPTTokens) credentials(clientID, host string) *ChatGPTCredentials {
	return &ChatGPTCredentials{
		ClientID:     clientID,
		HostID:       host,
		IDToken:      t.IDToken,
		AccessToken:  t.AccessToken,
		RefreshToken: t.RefreshToken,
		TokenType:    t.TokenType,
		ExpiresIn:    t.ExpiresIn,
		Scopes:       strings.Fields(t.Scope),
		SavedAt:      time.Now().UTC(),
	}
}

// exchange posts a grant to the token endpoint.
func (c ChatGPT) exchange(ctx context.Context, form url.Values) (*chatGPTTokens, error) {
	_, tokenURL, _, _ := c.endpoints()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reaching OpenAI: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &failure)
		if failure.Error == "" {
			failure.Error = resp.Status
		}
		return nil, fmt.Errorf("OpenAI refused the sign-in: %s", strings.TrimSpace(failure.Error+" "+failure.Description))
	}
	var tokens chatGPTTokens
	if err := json.Unmarshal(body, &tokens); err != nil || tokens.AccessToken == "" {
		return nil, errors.New("OpenAI returned no access token")
	}
	return &tokens, nil
}

type idClaims struct {
	Issuer  string
	Subject string
	Email   string
}

// verifyIDToken checks the ID token's RS256 signature against OpenAI's
// published keys, and that it was issued to this client, for this attempt, and
// hasn't expired.
func (c ChatGPT) verifyIDToken(ctx context.Context, token, clientID, nonce string) (*idClaims, error) {
	_, _, jwksURL, issuer := c.endpoints()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("the ID token is malformed")
	}
	var header struct{ Alg, Kid string }
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(headerJSON, &header) != nil || header.Alg != "RS256" || header.Kid == "" {
		return nil, errors.New("the ID token isn't signed the expected way")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("the ID token is malformed")
	}

	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching OpenAI's signing keys: %w", err)
	}
	defer resp.Body.Close()
	var jwks struct {
		Keys []struct{ Kty, Kid, Alg, Use, N, E string }
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&jwks); err != nil {
		return nil, errors.New("OpenAI's signing keys could not be read")
	}
	var key *rsa.PublicKey
	for _, k := range jwks.Keys {
		if k.Kid != header.Kid || k.Kty != "RSA" || (k.Alg != "" && k.Alg != "RS256") || (k.Use != "" && k.Use != "sig") {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(n) < 256 { // at least 2048 bits
			continue
		}
		key = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if key == nil {
		return nil, errors.New("the ID token was signed with a key OpenAI doesn't publish")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		return nil, errors.New("the ID token's signature is not valid")
	}

	var claims struct {
		Iss   string          `json:"iss"`
		Sub   string          `json:"sub"`
		Aud   json.RawMessage `json:"aud"`
		Exp   int64           `json:"exp"`
		Nonce string          `json:"nonce"`
		Email string          `json:"email"`
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		return nil, errors.New("the ID token is malformed")
	}
	var audiences []string
	var single string
	if json.Unmarshal(claims.Aud, &single) == nil {
		audiences = []string{single}
	} else {
		_ = json.Unmarshal(claims.Aud, &audiences)
	}
	switch {
	case claims.Iss != issuer:
		return nil, errors.New("the ID token came from the wrong issuer")
	case !slices.Contains(audiences, clientID):
		return nil, errors.New("the ID token was issued to a different client")
	case time.Now().After(time.Unix(claims.Exp, 0).Add(5 * time.Second)):
		return nil, errors.New("the ID token has expired")
	case subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonce)) != 1:
		return nil, errors.New("the ID token doesn't belong to this sign-in")
	case claims.Sub == "":
		return nil, errors.New("the ID token names no account")
	}
	return &idClaims{Issuer: claims.Iss, Subject: claims.Sub, Email: claims.Email}, nil
}

// ChatGPTModels lists the models the signed-in account can use on its plan.
func ChatGPTModels(ctx context.Context, baseURL, accessToken string) ([]Model, error) {
	if baseURL == "" {
		baseURL = ChatGPTResource
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listing models: %s", resp.Status)
	}
	var list struct {
		Models []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Visibility  string `json:"visibility"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("listing models: %w", err)
	}
	var models []Model
	for _, m := range list.Models {
		if m.Visibility == "list" && m.Slug != "" {
			models = append(models, Model{ID: m.Slug, Label: m.DisplayName})
		}
	}
	return models, nil
}
