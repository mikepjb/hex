package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// oauth_token_bytes_max bounds the token document, which is a few short
	// strings whatever the provider's claims look like.
	oauth_token_bytes_max int64 = 64 << 10
	// oauth_expiry_skew refreshes a token this long before it expires, so a
	// call that starts just under the wire does not spend its whole budget
	// being rejected once.
	oauth_expiry_skew = 60 * time.Second
	oauth_timeout     = 15 * time.Second
)

// OAuthSpec says how a server's bearer is obtained. The two shapes cover the
// providers an internal MCP server is likely to use: a client-credentials grant
// for a service identity, and an authorization-code grant for a server that
// authenticates a human. The token is cached on disk beside the auth store, so
// a sign-in survives the session and a refresh survives the process.
type OAuthSpec struct {
	// TokenURL is the provider's token endpoint.
	TokenURL string
	// ClientID and ClientSecret come from the provider's app registration.
	// A public client (one that cannot keep a secret) leaves the secret empty.
	ClientID     string
	ClientSecret string
	// Scopes is sent as a single space-separated scope parameter when set.
	Scopes []string
	// Issuer is the authorization server this deployment trusts, checked
	// against the authorized server's metadata to discover its endpoints.
	Issuer string
	// AuthorizationEndpoint is where the interactive sign-in sends the browser.
	// It is filled by discovery when only Issuer is configured.
	AuthorizationEndpoint string
	// RedirectURI is registered with the provider; it must be a loopback
	// address the callback listener can bind.
	RedirectURI string
	// TokenCachePath is where the access and refresh tokens are kept. Empty
	// keeps them in memory only, which is right for a test and for a
	// credential that is not worth persisting.
	TokenCachePath string
	// HTTPClient overrides the client used for token requests, so a test can
	// point at a local provider.
	HTTPClient *http.Client
}

// accessToken is one cached credential: the bearer and when it stops working.
// The refresh token is what makes a session survive the access token's life,
// and the client id the token was issued to is kept so a cache written for one
// app is not replayed to another.
type accessToken struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ClientID     string    `json:"client_id,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
	TokenType    string    `json:"token_type,omitempty"`
}

// valid reports whether the access token can be used now, with enough life
// left for the call it is about to authenticate.
func (token accessToken) valid(now time.Time) bool {
	if strings.TrimSpace(token.AccessToken) == "" {
		return false
	}
	if token.ExpiresAt.IsZero() {
		// A provider that states no expiry issued a token that does not
		// expire; trusting it is the only reading that works.
		return true
	}
	return token.ExpiresAt.After(now.Add(oauth_expiry_skew))
}

// oauthCredential resolves and renews one server's bearer. Callers ask for a
// token and never for a grant: which grant is used is the spec's business.
type oauthCredential struct {
	spec   OAuthSpec
	http   *http.Client
	mu     sync.Mutex
	token  accessToken
	loaded bool
}

func newOAuthCredential(spec OAuthSpec) (*oauthCredential, error) {
	if strings.TrimSpace(spec.TokenURL) == "" {
		return nil, errors.New("mcp: oauth needs a token url")
	}
	parsed, err := url.Parse(strings.TrimSpace(spec.TokenURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" {
		return nil, errors.New("mcp: oauth token url must be a valid http or https URL")
	}
	if strings.TrimSpace(spec.ClientID) == "" {
		return nil, errors.New("mcp: oauth needs a client id")
	}
	client := spec.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: oauth_timeout}
	}
	return &oauthCredential{
		spec: spec,
		http: client,
	}, nil
}

// bearer returns a usable token, fetching or refreshing one when the cached
// value is missing or expiring. The mutex covers the whole exchange so two
// tools called in parallel do not spend the same refresh token twice.
func (credential *oauthCredential) bearer(ctx context.Context) (string, error) {
	credential.mu.Lock()
	defer credential.mu.Unlock()
	credential.loadLocked()
	now := time.Now().UTC()
	if credential.token.valid(now) {
		return credential.token.AccessToken, nil
	}
	refreshed, err := credential.renewLocked(ctx)
	if err != nil {
		return "", err
	}
	if !refreshed.valid(now) {
		return "", errors.New("mcp: oauth provider returned an unusable token")
	}
	credential.token = refreshed
	credential.persistLocked()
	return refreshed.AccessToken, nil
}

// invalidate drops a token the server rejected, so the next call fetches a new
// one instead of replaying the bearer that was just refused.
func (credential *oauthCredential) invalidate(rejected string) {
	credential.mu.Lock()
	defer credential.mu.Unlock()
	if credential.token.AccessToken == rejected {
		credential.token = accessToken{ClientID: credential.token.ClientID}
	}
}

// loadLocked reads the cached token once. A cache written for another client
// id, or one that will not parse, is ignored rather than fatal: fetching a
// fresh token is always the correct recovery.
func (credential *oauthCredential) loadLocked() {
	if credential.loaded {
		return
	}
	credential.loaded = true
	path := credential.spec.TokenCachePath
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var cached accessToken
	if err := json.Unmarshal(raw, &cached); err != nil {
		return
	}
	if cached.ClientID != "" && cached.ClientID != credential.spec.ClientID {
		return
	}
	credential.token = cached
}

// persistLocked writes the cache. A failed write is not an error the caller can
// act on: the token in memory still authenticates this session, and the cost
// is one extra fetch next time.
func (credential *oauthCredential) persistLocked() {
	path := credential.spec.TokenCachePath
	if path == "" {
		return
	}
	if dir := filepath.Dir(path); dir != "" {
		_ = os.MkdirAll(dir, 0o700)
	}
	payload, err := json.MarshalIndent(credential.token, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, payload, 0o600)
}

// renewLocked spends the refresh token when there is one and falls back to a
// client-credentials grant otherwise. A provider that issues no refresh token
// is the service-identity case, where a fresh grant is the refresh.
func (credential *oauthCredential) renewLocked(ctx context.Context) (accessToken, error) {
	if credential.token.RefreshToken != "" {
		token, err := credential.grant(ctx, url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {credential.token.RefreshToken},
		})
		if err == nil {
			if token.RefreshToken == "" {
				// A provider that rotates or omits the refresh token still
				// leaves the old one usable unless it says otherwise.
				token.RefreshToken = credential.token.RefreshToken
			}
			return token, nil
		}
		// A refused refresh token means the grant is gone, not that the
		// provider is down: fall through and ask for a new one.
	}
	return credential.grant(ctx, url.Values{"grant_type": {"client_credentials"}})
}

// grant performs one token request. Only the fields common to the grants the
// spec supports are sent; a provider that wants more is a provider that needs a
// different integration, not a longer parameter list here.
func (credential *oauthCredential) grant(
	ctx context.Context,
	form url.Values,
) (accessToken, error) {
	form.Set("client_id", credential.spec.ClientID)
	if credential.spec.ClientSecret != "" {
		form.Set("client_secret", credential.spec.ClientSecret)
	}
	if len(credential.spec.Scopes) > 0 {
		form.Set("scope", strings.Join(credential.spec.Scopes, " "))
	}
	if credential.spec.RedirectURI != "" && form.Get("grant_type") == "authorization_code" {
		form.Set("redirect_uri", credential.spec.RedirectURI)
	}
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		credential.spec.TokenURL,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return accessToken{}, err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	response, err := credential.http.Do(request)
	if err != nil {
		return accessToken{}, fmt.Errorf("mcp: oauth token request failed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, oauth_token_bytes_max))
	if err != nil {
		return accessToken{}, fmt.Errorf("mcp: read oauth response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return accessToken{}, fmt.Errorf(
			"mcp: oauth provider returned HTTP %d", response.StatusCode)
	}
	return decodeAccessToken(body, credential.spec.ClientID)
}

// decodeAccessToken reads a token response. expiry_in and expires_in are both
// seen in the wild; expires_at is what this client stores, since a duration is
// only meaningful at the moment it was received.
func decodeAccessToken(body []byte, client_id string) (accessToken, error) {
	var raw struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    any    `json:"expires_in"`
		ExpiryIn     any    `json:"expiry_in"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return accessToken{}, fmt.Errorf("mcp: decode oauth token: %w", err)
	}
	if strings.TrimSpace(raw.AccessToken) == "" {
		return accessToken{}, errors.New("mcp: oauth provider returned no access token")
	}
	token := accessToken{
		AccessToken:  raw.AccessToken,
		RefreshToken: raw.RefreshToken,
		TokenType:    raw.TokenType,
		ClientID:     client_id,
	}
	seconds := durationSeconds(raw.ExpiresIn)
	if seconds <= 0 {
		seconds = durationSeconds(raw.ExpiryIn)
	}
	if seconds > 0 {
		token.ExpiresAt = time.Now().UTC().Add(time.Duration(seconds) * time.Second)
	}
	return token, nil
}

// durationSeconds reads a lifetime that may be a JSON number or a string, since
// providers disagree about which.
func durationSeconds(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0
		}
		var seconds float64
		if _, err := fmt.Sscanf(trimmed, "%g", &seconds); err != nil {
			return 0
		}
		return seconds
	default:
		return 0
	}
}

// TokenState is the part of a cached token a caller outside this package can
// act on: whether a bearer is there and when it stops working. The credential
// itself stays inside the client, so a caller that wants to show "signed in"
// cannot accidentally print or forward the token.
type TokenState struct {
	AccessToken string    `json:"access_token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// ReadTokenState reads the cached token for one spec without building a client
// or touching the network. It is what the CLI's "am I signed in" and the modal
// report from: local state, so the answer costs nothing when the server is
// down.
func ReadTokenState(spec OAuthSpec) (TokenState, bool) {
	path := strings.TrimSpace(spec.TokenCachePath)
	if path == "" {
		return TokenState{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return TokenState{}, false
	}
	var cached accessToken
	if err := json.Unmarshal(raw, &cached); err != nil {
		return TokenState{}, false
	}
	if strings.TrimSpace(cached.AccessToken) == "" {
		return TokenState{}, false
	}
	return TokenState{AccessToken: cached.AccessToken, ExpiresAt: cached.ExpiresAt}, true
}
