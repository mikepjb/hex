package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// login_timeout bounds the whole interactive sign-in: a browser left open
	// on a tab nobody finished should not hold a listener for the afternoon.
	login_timeout = 5 * time.Minute
	// login_state_bytes is the CSRF nonce in the authorization request.
	login_state_bytes = 16
	// login_verifier_bytes is the PKCE secret; 32 bytes is the RFC's minimum
	// recommended entropy for an S256 verifier.
	login_verifier_bytes = 32
	// discovery_bytes_max bounds the authorization server metadata document.
	discovery_bytes_max int64 = 64 << 10
)

// Discovery is the subset of an authorization server's metadata Hex needs:
// where to send the browser, and where to exchange the code it brings back.
type Discovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
}

// DiscoverAuthorizationServer reads the metadata a server publishes at its
// issuer, which is how an MCP server that is its own authorization server says
// where to sign in. It is read from the issuer itself rather than from a path
// the MCP server chose, because the issuer is the identity being trusted.
func DiscoverAuthorizationServer(
	ctx context.Context,
	issuer string,
	http_client *http.Client,
) (Discovery, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(issuer), "/")
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" {
		return Discovery{}, errors.New("mcp: oauth issuer must be a valid http or https URL")
	}
	if http_client == nil {
		http_client = &http.Client{Timeout: oauth_timeout}
	}
	endpoint := trimmed + "/.well-known/oauth-authorization-server"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Discovery{}, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := http_client.Do(request)
	if err != nil {
		return Discovery{}, fmt.Errorf("mcp: oauth discovery failed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, discovery_bytes_max))
	if err != nil {
		return Discovery{}, fmt.Errorf("mcp: read oauth discovery: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return Discovery{}, fmt.Errorf(
			"mcp: oauth discovery returned HTTP %d", response.StatusCode)
	}
	var metadata Discovery
	if err := json.Unmarshal(body, &metadata); err != nil {
		return Discovery{}, fmt.Errorf("mcp: decode oauth discovery: %w", err)
	}
	// A metadata document that names a different issuer is a document for
	// another server, and following it would send the code somewhere else.
	if metadata.Issuer != "" && metadata.Issuer != trimmed &&
		metadata.Issuer != issuer {
		return Discovery{}, fmt.Errorf(
			"mcp: oauth discovery issuer mismatch: %q", metadata.Issuer)
	}
	if metadata.AuthorizationEndpoint == "" || metadata.TokenEndpoint == "" {
		return Discovery{}, errors.New(
			"mcp: oauth discovery named no authorization or token endpoint")
	}
	return metadata, nil
}

// LoginOptions is one interactive sign-in. The browser is a callback rather
// than a hardcoded launcher, so a headless session can print the URL instead,
// and a test can drive the flow without a browser at all.
type LoginOptions struct {
	// Spec supplies the client id, scopes, redirect URI and cache path. A
	// TokenURL left empty is discovered from Issuer.
	Spec OAuthSpec
	// OpenBrowser launches the authorization URL. Empty falls back to OnURL.
	OpenBrowser func(target_url string) error
	// OnURL prints the URL for a session where no browser can be opened.
	OnURL func(target_url string)
	// HTTPClient overrides the client used for discovery and the exchange.
	HTTPClient *http.Client
}

// SignIn runs the authorization-code flow with PKCE and returns the token. The
// token is cached at Spec.TokenCachePath, so later sessions read it through the
// same oauthCredential path a refresh would use.
func SignIn(ctx context.Context, opts LoginOptions) (accessToken, error) {
	spec := opts.Spec
	if strings.TrimSpace(spec.ClientID) == "" {
		return accessToken{}, errors.New("mcp: oauth sign-in needs a client id")
	}
	redirect, err := parseLoopbackRedirect(spec.RedirectURI)
	if err != nil {
		return accessToken{}, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: oauth_timeout}
	}
	if strings.TrimSpace(spec.TokenURL) == "" {
		discovery, disc_err := DiscoverAuthorizationServer(ctx, spec.Issuer, client)
		if disc_err != nil {
			return accessToken{}, disc_err
		}
		spec.TokenURL = discovery.TokenEndpoint
		spec.AuthorizationEndpoint = discovery.AuthorizationEndpoint
	}
	verifier, err := randomToken(login_verifier_bytes)
	if err != nil {
		return accessToken{}, err
	}
	state, err := randomToken(login_state_bytes)
	if err != nil {
		return accessToken{}, err
	}
	target, err := authorizationURL(spec, redirect, verifier, state)
	if err != nil {
		return accessToken{}, err
	}
	code, err := awaitAuthorizationCode(ctx, redirect, target, state, opts)
	if err != nil {
		return accessToken{}, err
	}
	credential, err := newOAuthCredential(spec)
	if err != nil {
		return accessToken{}, err
	}
	token, err := credential.exchangeCode(ctx, code, verifier)
	if err != nil {
		return accessToken{}, err
	}
	credential.token = token
	credential.loaded = true
	credential.persistLocked()
	return token, nil
}

// authorizationURL builds the browser target: the code challenge, never the
// verifier, so the request the browser carries cannot be replayed as a code.
func authorizationURL(
	spec OAuthSpec,
	redirect string,
	verifier string,
	state string,
) (string, error) {
	endpoint := strings.TrimSpace(spec.AuthorizationEndpoint)
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" {
		return "", errors.New("mcp: oauth authorization endpoint is not a valid URL")
	}
	query := parsed.Query()
	query.Set("response_type", "code")
	query.Set("client_id", spec.ClientID)
	query.Set("redirect_uri", redirect)
	query.Set("state", state)
	query.Set("code_challenge", codeChallenge(verifier))
	query.Set("code_challenge_method", "S256")
	if len(spec.Scopes) > 0 {
		query.Set("scope", strings.Join(spec.Scopes, " "))
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// codeChallenge is the S256 transformation: base64url without padding of the
// verifier's SHA-256 digest.
func codeChallenge(verifier string) string {
	digest := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

// awaitAuthorizationCode starts the loopback listener, sends the user to the
// authorization URL, and returns the code the browser brings back.
func awaitAuthorizationCode(
	ctx context.Context,
	redirect string,
	target_url string,
	state string,
	opts LoginOptions,
) (string, error) {
	parsed, err := url.Parse(redirect)
	if err != nil {
		return "", err
	}
	listener, err := net.Listen("tcp", parsed.Host)
	if err != nil {
		return "", fmt.Errorf("mcp: oauth callback listener: %w", err)
	}
	defer func() { _ = listener.Close() }()

	codes := make(chan string, 1)
	failures := make(chan error, 1)
	server := &http.Server{
		ReadHeaderTimeout: oauth_timeout,
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			code, handler_err := authorizationResult(request, redirect, state)
			if handler_err != nil {
				http.Error(writer, "sign-in failed", http.StatusBadRequest)
				select {
				case failures <- handler_err:
				default:
				}
				return
			}
			_, _ = io.WriteString(writer, "sign-in complete; you can close this tab")
			select {
			case codes <- code:
			default:
			}
		}),
	}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()

	if opts.OpenBrowser != nil {
		if browser_err := opts.OpenBrowser(target_url); browser_err != nil && opts.OnURL != nil {
			opts.OnURL(target_url)
		}
	} else if opts.OnURL != nil {
		opts.OnURL(target_url)
	}

	timer := time.NewTimer(login_timeout)
	defer timer.Stop()
	select {
	case code := <-codes:
		return code, nil
	case failure := <-failures:
		return "", failure
	case <-timer.C:
		return "", errors.New("mcp: oauth sign-in timed out")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// authorizationResult reads the callback request: the path must be the
// registered redirect path, the state must be the one this sign-in sent, and an
// error parameter is a refusal rather than an internal failure.
func authorizationResult(
	request *http.Request,
	redirect string,
	state string,
) (string, error) {
	expected, err := url.Parse(redirect)
	if err != nil {
		return "", err
	}
	if request.URL.Path != expected.Path {
		return "", errors.New("mcp: oauth callback arrived at an unexpected path")
	}
	query := request.URL.Query()
	if refusal := strings.TrimSpace(query.Get("error")); refusal != "" {
		return "", fmt.Errorf("mcp: oauth authorization refused: %s", refusal)
	}
	if query.Get("state") != state {
		return "", errors.New("mcp: oauth callback state did not match")
	}
	code := strings.TrimSpace(query.Get("code"))
	if code == "" {
		return "", errors.New("mcp: oauth callback carried no code")
	}
	return code, nil
}

// exchangeCode spends the authorization code. The verifier is what proves this
// process is the one that started the sign-in.
func (credential *oauthCredential) exchangeCode(
	ctx context.Context,
	code string,
	verifier string,
) (accessToken, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
	}
	credential.mu.Lock()
	defer credential.mu.Unlock()
	return credential.grant(ctx, form)
}

// parseLoopbackRedirect accepts only a loopback redirect, which is what makes
// the code interception story work: a listener on this machine is reachable
// only from this machine.
func parseLoopbackRedirect(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("mcp: oauth sign-in needs a redirect uri")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Port() == "" {
		return "", errors.New("mcp: oauth redirect uri needs an explicit port")
	}
	host := strings.TrimSpace(parsed.Hostname())
	address := net.ParseIP(host)
	loopback := strings.EqualFold(host, "localhost") || (address != nil && address.IsLoopback())
	if parsed.Scheme != "http" || !loopback {
		return "", errors.New("mcp: oauth redirect uri must be http on loopback")
	}
	return trimmed, nil
}

// randomToken returns a URL-safe secret of n bytes, used for the PKCE verifier
// and the CSRF state.
func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("mcp: generate oauth secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
