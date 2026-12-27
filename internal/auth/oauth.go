package auth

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
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const (
	hyper_default_origin     = "https://hyper.charm.land"
	openai_default_issuer    = "https://auth.openai.com"
	openai_default_resource  = "https://api.openai.com/v1"
	openai_dynamic_client_id = "dynamic_agent_client"
	openai_scopes            = "openid profile email offline_access resource.invoke " +
		"chatgpt.tokens.use.direct"
	oauth_resp_bytes_max   int64 = 1 << 20
	oauth_req_timeout_sec        = 30
	oauth_poll_default_sec       = 5
)

// refresh_origin_override, when non-empty, redirects the background token
// refreshes (the ones driven by auth.Store with no config to carry an origin)
// to a different OAuth origin. It exists so a test can exercise the refresh
// path without reaching the real provider; normal builds never set it.
var refresh_origin_override string

func OpenBrowser(target_url string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", target_url)
	} else {
		cmd = exec.Command("xdg-open", target_url)
	}
	return cmd.Start()
}

type HyperConfig struct {
	Origin     string
	HTTPClient *http.Client
}

func SignInHyper(
	ctx context.Context,
	cfg HyperConfig,
	open func(string) error,
	show_code func(user_code string, verify_url string),
) (OAuthSession, error) {
	origin := strings.TrimRight(cfg.Origin, "/")
	if origin == "" {
		origin = hyper_default_origin
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: oauth_req_timeout_sec * time.Second}
	}
	host_name, _ := os.Hostname()
	device_name := "Hex"
	if host_name != "" {
		device_name = "Hex (" + host_name + ")"
	}

	var device struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURL string `json:"verification_url"`
		ExpiresIn       int64  `json:"expires_in"`
		Interval        int64  `json:"interval"`
	}
	if err := doOAuthJSON(
		ctx,
		client,
		http.MethodPost,
		origin+"/device/auth",
		map[string]string{"device_name": device_name},
		&device,
	); err != nil {
		return OAuthSession{}, fmt.Errorf("start Hyper device sign-in: %w", err)
	}
	if device.DeviceCode == "" || device.UserCode == "" || device.VerificationURL == "" {
		return OAuthSession{}, errors.New("invalid Hyper device authorization response")
	}
	if show_code != nil {
		show_code(device.UserCode, device.VerificationURL)
	}
	if open != nil {
		_ = open(device.VerificationURL)
	}

	refresh_token, err := pollHyperDevice(
		ctx,
		client,
		origin,
		device.DeviceCode,
		device.Interval,
		device.ExpiresIn,
	)
	if err != nil {
		return OAuthSession{}, err
	}
	return exchangeHyperToken(ctx, client, origin, refresh_token)
}

func pollHyperDevice(
	ctx context.Context,
	client *http.Client,
	origin string,
	device_code string,
	interval_sec int64,
	expires_sec int64,
) (string, error) {
	if interval_sec <= 0 {
		interval_sec = oauth_poll_default_sec
	}
	if expires_sec <= 0 {
		expires_sec = 600
	}
	poll_ctx, cancel := context.WithTimeout(ctx, time.Duration(expires_sec)*time.Second)
	defer cancel()

	endpoint := origin + "/device/auth/" + url.PathEscape(device_code)
	interval := time.Duration(interval_sec) * time.Second
	for {
		timer := time.NewTimer(interval)
		select {
		case <-poll_ctx.Done():
			timer.Stop()
			return "", poll_ctx.Err()
		case <-timer.C:
		}
		var resp struct {
			RefreshToken string `json:"refresh_token"`
			Error        string `json:"error"`
			Interval     int64  `json:"interval"`
		}
		status, err := doOAuthJSONStatus(poll_ctx, client, http.MethodGet, endpoint, nil, &resp)
		if err != nil {
			return "", err
		}
		switch resp.Error {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 5 * time.Second
			continue
		case "access_denied":
			return "", errors.New("hyper sign-in was denied")
		case "expired_token":
			return "", errors.New("hyper device code expired")
		case "":
			if status >= 200 && status < 300 && strings.TrimSpace(resp.RefreshToken) != "" {
				return resp.RefreshToken, nil
			}
			return "", fmt.Errorf("unexpected hyper device poll status %d", status)
		default:
			return "", fmt.Errorf("hyper sign-in failed: %s", resp.Error)
		}
	}
}

func RefreshHyper(ctx context.Context, cfg HyperConfig, sess OAuthSession) (OAuthSession, error) {
	origin := strings.TrimRight(cfg.Origin, "/")
	if origin == "" {
		origin = hyper_default_origin
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: oauth_req_timeout_sec * time.Second}
	}
	return exchangeHyperToken(ctx, client, origin, sess.RefreshToken)
}

func exchangeHyperToken(
	ctx context.Context,
	client *http.Client,
	origin string,
	refresh_token string,
) (OAuthSession, error) {
	if strings.TrimSpace(refresh_token) == "" {
		return OAuthSession{}, errors.New("missing Hyper refresh token")
	}
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
		ExpiresAt    int64  `json:"expires_at"`
		Expiry       string `json:"expiry"`
	}
	if err := doOAuthJSON(
		ctx,
		client,
		http.MethodPost,
		origin+"/token/exchange",
		map[string]string{"refresh_token": refresh_token},
		&token,
	); err != nil {
		return OAuthSession{}, fmt.Errorf("exchange Hyper token: %w", err)
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return OAuthSession{}, errors.New("hyper token exchange returned empty access token")
	}
	if token.RefreshToken != "" {
		refresh_token = token.RefreshToken
	}
	expires_at := parseTokenExpiry(token.ExpiresIn, token.ExpiresAt, token.Expiry)
	return OAuthSession{
		AccessToken:  token.AccessToken,
		RefreshToken: refresh_token,
		ExpiresAt:    expires_at,
	}, nil
}

type OpenAIConfig struct {
	Issuer     string
	Resource   string
	HTTPClient *http.Client
	// HostID is the urn:uuid this machine is registered under with the
	// authorization server. Empty skips ext_agent_host_id, which the
	// server also accepts but which loses per-host attribution.
	HostID string
}

func SignInOpenAI(
	ctx context.Context,
	cfg OpenAIConfig,
	open func(string) error,
	show_url func(auth_url string),
) (OAuthSession, error) {
	issuer, resource, client := normalizeOpenAIConfig(cfg)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return OAuthSession{}, fmt.Errorf("start OAuth loopback listener: %w", err)
	}
	defer func() { _ = listener.Close() }()

	redirect_uri := "http://" + listener.Addr().String() + "/auth/callback"
	state, verifier := randomToken(), randomToken()
	auth_url := buildOpenAIAuthURL(issuer, resource, redirect_uri, state, verifier, cfg.HostID)

	code_ch, stop_srv := serveOAuthCallback(listener, state)
	defer stop_srv()

	if show_url != nil {
		show_url(auth_url)
	}
	if open != nil {
		_ = open(auth_url)
	}

	var cb oauthCallbackResult
	select {
	case <-ctx.Done():
		return OAuthSession{}, ctx.Err()
	case cb = <-code_ch:
	}
	if cb.err != nil {
		return OAuthSession{}, cb.err
	}
	client_id := cb.client_id
	if client_id == "" {
		client_id = openai_dynamic_client_id
	}
	return exchangeOpenAIToken(ctx, client, issuer, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {client_id},
		"code":          {cb.code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirect_uri},
		"resource":      {resource},
	}, client_id)
}

func normalizeOpenAIConfig(cfg OpenAIConfig) (string, string, *http.Client) {
	issuer := strings.TrimRight(cfg.Issuer, "/")
	if issuer == "" {
		issuer = openai_default_issuer
	}
	resource := cfg.Resource
	if resource == "" {
		resource = openai_default_resource
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: oauth_req_timeout_sec * time.Second}
	}
	return issuer, resource, client
}

func buildOpenAIAuthURL(
	issuer string,
	resource string,
	redirect_uri string,
	state string,
	verifier string,
	host_id string,
) string {
	challenge := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id":             {openai_dynamic_client_id},
		"redirect_uri":          {redirect_uri},
		"response_type":         {"code"},
		"scope":                 {openai_scopes},
		"resource":              {resource},
		"state":                 {state},
		"nonce":                 {randomToken()},
		"code_challenge_method": {"S256"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		// agent_name_hint is not optional: the authorization server rejects
		// the request outright when it is missing, and it is not a
		// parameter RFC 6749 knows about, so nothing else prompts for it.
		"agent_name_hint": {"Hex"},
	}
	// ext_agent_host_id identifies the machine, not the request: the
	// authorization server answers an opaque token with the same flat 400
	// as a missing parameter, and only a urn:uuid is accepted.
	if host_id != "" {
		query.Set("ext_agent_host_id", host_id)
	}
	return issuer + "/api/accounts/authorize?" + query.Encode()
}

func RefreshOpenAI(ctx context.Context, cfg OpenAIConfig, sess OAuthSession) (OAuthSession, error) {
	issuer := strings.TrimRight(cfg.Issuer, "/")
	if issuer == "" {
		issuer = openai_default_issuer
	}
	resource := cfg.Resource
	if resource == "" {
		resource = openai_default_resource
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: oauth_req_timeout_sec * time.Second}
	}
	if sess.ClientID == "" || sess.RefreshToken == "" {
		return OAuthSession{}, errors.New("missing OpenAI refresh credentials; sign in again")
	}
	return exchangeOpenAIToken(ctx, client, issuer, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {sess.ClientID},
		"refresh_token": {sess.RefreshToken},
		"resource":      {resource},
	}, sess.ClientID)
}

type oauthCallbackResult struct {
	code      string
	client_id string
	err       error
}

func serveOAuthCallback(
	listener net.Listener,
	expected_state string,
) (<-chan oauthCallbackResult, func()) {
	ch := make(chan oauthCallbackResult, 1)
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/auth/callback" {
				http.NotFound(w, r)
				return
			}
			q := r.URL.Query()
			if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(expected_state)) != 1 {
				http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
				return
			}
			if err_code := q.Get("error"); err_code != "" {
				http.Error(w, "Authorization declined", http.StatusBadRequest)
				ch <- oauthCallbackResult{err: fmt.Errorf("OAuth failed: %s", err_code)}
				return
			}
			code := strings.TrimSpace(q.Get("code"))
			if code == "" {
				http.Error(w, "Missing authorization code", http.StatusBadRequest)
				ch <- oauthCallbackResult{err: errors.New("missing OAuth authorization code")}
				return
			}
			_, _ = fmt.Fprintln(w, "Authorization received. Return to Hex.")
			ch <- oauthCallbackResult{code: code, client_id: strings.TrimSpace(q.Get("client_id"))}
		}),
	}
	go func() { _ = srv.Serve(listener) }()
	return ch, func() {
		shutdown_ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown_ctx)
	}
}

func exchangeOpenAIToken(
	ctx context.Context,
	client *http.Client,
	issuer string,
	form url.Values,
	client_id string,
) (OAuthSession, error) {
	endpoint := issuer + "/api/accounts/oauth/token"
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		endpoint,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return OAuthSession{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return OAuthSession{}, fmt.Errorf("OpenAI OAuth token request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, oauth_resp_bytes_max))
	if err != nil {
		return OAuthSession{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return OAuthSession{}, fmt.Errorf("OpenAI OAuth token returned HTTP %d", resp.StatusCode)
	}
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &token); err != nil ||
		strings.TrimSpace(token.AccessToken) == "" {
		return OAuthSession{}, errors.New("invalid OpenAI OAuth token response")
	}
	refresh := token.RefreshToken
	if refresh == "" {
		refresh = form.Get("refresh_token")
	}
	return OAuthSession{
		AccessToken:  token.AccessToken,
		RefreshToken: refresh,
		ClientID:     client_id,
		ExpiresAt:    parseTokenExpiry(token.ExpiresIn, 0, ""),
	}, nil
}

func refreshProviderSession(
	ctx context.Context,
	provider string,
	sess OAuthSession,
) (OAuthSession, error) {
	var hyper_cfg HyperConfig
	var openai_cfg OpenAIConfig
	if override := strings.TrimRight(refresh_origin_override, "/"); override != "" {
		hyper_cfg.Origin = override
		openai_cfg.Issuer = override
	}
	switch provider {
	case "hyper":
		return RefreshHyper(ctx, hyper_cfg, sess)
	case "openai":
		return RefreshOpenAI(ctx, openai_cfg, sess)
	default:
		return OAuthSession{}, fmt.Errorf("no OAuth refresh handler for %q", provider)
	}
}

func doOAuthJSON(
	ctx context.Context,
	client *http.Client,
	method string,
	endpoint string,
	body_obj any,
	out any,
) error {
	status, err := doOAuthJSONStatus(ctx, client, method, endpoint, body_obj, out)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("HTTP %d", status)
	}
	return nil
}

func doOAuthJSONStatus(
	ctx context.Context,
	client *http.Client,
	method string,
	endpoint string,
	body_obj any,
	out any,
) (int, error) {
	var body io.Reader
	if body_obj != nil {
		raw, err := json.Marshal(body_obj)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, oauth_resp_bytes_max))
	if err != nil {
		return resp.StatusCode, err
	}
	if len(data) > 0 && out != nil {
		_ = json.Unmarshal(data, out)
	}
	return resp.StatusCode, nil
}

func parseTokenExpiry(expires_in int64, expires_at int64, rfc3339 string) time.Time {
	now := time.Now().UTC()
	switch {
	case expires_in > 0:
		return now.Add(time.Duration(expires_in) * time.Second)
	case expires_at > 0:
		return time.Unix(expires_at, 0).UTC()
	case rfc3339 != "":
		if parsed, err := time.Parse(time.RFC3339, rfc3339); err == nil {
			return parsed.UTC()
		}
	}
	return now.Add(time.Hour)
}

func randomToken() string {
	buf := make([]byte, 32)
	_, _ = io.ReadFull(rand.Reader, buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// randomUUID returns a random RFC 4122 version 4 UUID.
func randomUUID() string {
	var b [16]byte
	_, _ = io.ReadFull(rand.Reader, b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
