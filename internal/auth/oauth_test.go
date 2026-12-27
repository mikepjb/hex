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
