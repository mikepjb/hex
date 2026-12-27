package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestHyperDeviceSignInAndRefresh(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/device/auth":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_code":      "dev-1",
				"user_code":        "HEX-1234",
				"verification_url": "https://hyper.charm.land/verify",
				"expires_in":       60,
				"interval":         1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/device/auth/dev-1":
			if polls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"refresh_token": "ref-abc"})
		case r.Method == http.MethodPost && r.URL.Path == "/token/exchange":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "hy-access-999",
				"refresh_token": "ref-xyz",
				"expires_in":    3600,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := HyperConfig{Origin: srv.URL, HTTPClient: srv.Client()}
	seen_code := ""
	sess, err := SignInHyper(
		context.Background(),
		cfg,
		func(string) error { return nil },
		func(code string, _ string) { seen_code = code },
	)
	if err != nil {
		t.Fatalf("SignInHyper failed: %v", err)
	}
	if seen_code != "HEX-1234" || sess.AccessToken != "hy-access-999" ||
		sess.RefreshToken != "ref-xyz" || !sess.Valid(time.Now().UTC()) {
		t.Fatalf("unexpected hyper session: code=%q sess=%+v", seen_code, sess)
	}

	refreshed, err := RefreshHyper(context.Background(), cfg, sess)
	if err != nil || refreshed.AccessToken != "hy-access-999" {
		t.Fatalf("RefreshHyper failed: %+v, err=%v", refreshed, err)
	}
}

// The authorization server answers a malformed parameter with a flat 400
// "Invalid authorize request" that names nothing, so the shape of the
// request is asserted here rather than left to be discovered by anyone
// running `hex auth login openai`.
func TestOpenAIAuthURLParameterSet(t *testing.T) {
	host_id := "urn:uuid:0b5f8e2c-1a44-4d3e-9f61-7c2d8ab9e410"
	parsed, err := url.Parse(
		buildOpenAIAuthURL(
			"https://auth.openai.com",
			openai_default_resource,
			"http://127.0.0.1:1455/auth/callback",
			"state-value",
			"verifier-value",
			host_id,
		),
	)
	if err != nil {
		t.Fatalf("buildOpenAIAuthURL returned an unparseable URL: %v", err)
	}
	if parsed.Path != "/api/accounts/authorize" {
		t.Fatalf("unexpected authorize path %q", parsed.Path)
	}
	q := parsed.Query()

	// agent_name_hint is undocumented but mandatory: without it the server
	// rejects the request the same way it rejects a bad host id.
	for _, want := range []string{
		"agent_name_hint", "client_id", "code_challenge",
		"code_challenge_method", "ext_agent_host_id", "nonce",
		"redirect_uri", "response_type", "resource", "scope", "state",
	} {
		if !q.Has(want) {
			t.Errorf("authorize URL is missing %q", want)
		}
	}
	if q.Get("client_id") != openai_dynamic_client_id {
		t.Errorf("client_id = %q, want %q", q.Get("client_id"), openai_dynamic_client_id)
	}
	if q.Get("code_challenge_method") != "S256" {
		t.Errorf("code_challenge_method = %q, want S256", q.Get("code_challenge_method"))
	}
	if q.Get("ext_agent_host_id") != host_id {
		t.Errorf("ext_agent_host_id = %q, want %q", q.Get("ext_agent_host_id"), host_id)
	}
	// The state doubles as the CSRF token the callback handler compares
	// against, so it has to round-trip verbatim.
	if q.Get("state") != "state-value" {
		t.Errorf("state = %q, want the value passed in", q.Get("state"))
	}
}

// An empty host id must drop the parameter rather than send it blank: the
// server rejects a blank one exactly as it rejects a malformed one.
func TestOpenAIAuthURLWithoutHostID(t *testing.T) {
	parsed, err := url.Parse(
		buildOpenAIAuthURL(
			"https://auth.openai.com",
			openai_default_resource,
			"http://127.0.0.1:1455/auth/callback",
			"state-value",
			"verifier-value",
			"",
		),
	)
	if err != nil {
		t.Fatalf("buildOpenAIAuthURL returned an unparseable URL: %v", err)
	}
	if parsed.Query().Has("ext_agent_host_id") {
		got := parsed.Query().Get("ext_agent_host_id")
		t.Errorf("ext_agent_host_id should be absent, got %q", got)
	}
}

func TestOpenAIOAuthPKCESignInAndVaultPersistence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/accounts/oauth/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "oa-access-token",
			"refresh_token": "oa-refresh-token",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()

	cfg := OpenAIConfig{Issuer: srv.URL, HTTPClient: srv.Client()}
	open_fn := func(auth_url string) error {
		parsed, err := url.Parse(auth_url)
		if err != nil {
			return err
		}
		q := parsed.Query()
		cb := q.Get("redirect_uri") + "?state=" + url.QueryEscape(q.Get("state")) +
			"&code=auth-code-1&client_id=issued-client-7"
		go func() {
			resp, req_err := http.Get(cb) //nolint:gosec
			if req_err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}

	sess, err := SignInOpenAI(context.Background(), cfg, open_fn, nil)
	if err != nil {
		t.Fatalf("SignInOpenAI failed: %v", err)
	}
	if sess.AccessToken != "oa-access-token" || sess.ClientID != "issued-client-7" {
		t.Fatalf("unexpected OpenAI session: %+v", sess)
	}

	// Persist inside auth.json and verify ResolveBearer returns the token.
	path := filepath.Join(t.TempDir(), "auth.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetOAuth("openai", sess); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	tok, ok := reloaded.ResolveBearer(context.Background(), "openai", "OPENAI_API_KEY", nil)
	if !ok || tok != "oa-access-token" {
		t.Fatalf("expected oa-access-token from auth.json, got %q (ok=%v)", tok, ok)
	}
}

// A bearer that expired mid-session is recovered by forcing a refresh and
// persisting the result, so the next process start does not repeat the work.
func TestRefreshBearerRefreshesStaleToken(t *testing.T) {
	var exchanges atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token/exchange" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		exchanges.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "hy-fresh-1",
			"refresh_token": "ref-2",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()
	withRefreshOrigin(t, srv.URL)

	path := filepath.Join(t.TempDir(), "auth.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	stale := OAuthSession{
		AccessToken:  "hy-stale",
		RefreshToken: "ref-1",
		ExpiresAt:    time.Now().UTC().Add(time.Hour),
	}
	if err := store.SetOAuth("hyper", stale); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}

	// The session still looks valid locally (it expires in an hour), yet the
	// bearer was rejected: the caller names the rejected token and the store
	// refreshes instead of trusting its own expiry.
	if token, ok := store.RefreshBearer(context.Background(), "hyper", "hy-stale"); !ok ||
		token != "hy-fresh-1" {
		t.Fatalf("expected hy-fresh-1 after forced refresh, got %q (ok=%v)", token, ok)
	}
	if exchanges.Load() != 1 {
		t.Fatalf("expected one token exchange, got %d", exchanges.Load())
	}
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if sess, ok := reloaded.GetOAuth("hyper"); !ok || sess.AccessToken != "hy-fresh-1" ||
		sess.RefreshToken != "ref-2" {
		t.Fatalf("refreshed session not persisted: %+v", sess)
	}

	// A second caller holding the same rejected token reuses the store's new
	// token instead of exchanging again.
	if token, ok := store.RefreshBearer(context.Background(), "hyper", "hy-stale"); !ok ||
		token != "hy-fresh-1" {
		t.Fatalf("expected hy-fresh-1 from cache, got %q (ok=%v)", token, ok)
	}
	if exchanges.Load() != 1 {
		t.Fatalf("expected no second token exchange, got %d", exchanges.Load())
	}
}

func TestRefreshBearerWithoutOAuthSession(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if token, ok := store.RefreshBearer(context.Background(), "openrouter", "key"); ok ||
		token != "" {
		t.Fatalf("expected no refresh for an API-key provider, got %q (ok=%v)", token, ok)
	}
}

// withRefreshOrigin points the store-driven refresh path at a test server for
// the duration of one test, so no request leaves for the real provider.
func withRefreshOrigin(t *testing.T, origin string) {
	t.Helper()
	previous := refresh_origin_override
	refresh_origin_override = origin
	t.Cleanup(func() { refresh_origin_override = previous })
}
