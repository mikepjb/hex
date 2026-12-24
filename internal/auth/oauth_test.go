package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

	// Persist inside encrypted vault and verify ResolveBearer returns the token.
	vault := fastTestVault(t)
	pass := []byte("vault-pass")
	if err := vault.Unlock(pass); err != nil {
		t.Fatal(err)
	}
	if err := vault.SetOAuth("openai", sess); err != nil {
		t.Fatal(err)
	}
	if err := vault.Save(pass); err != nil {
		t.Fatal(err)
	}

	reloaded := NewVault(vault.path)
	if err := reloaded.Unlock(pass); err != nil {
		t.Fatal(err)
	}
	tok, ok := reloaded.ResolveBearer(context.Background(), "openai", "OPENAI_API_KEY", nil)
	if !ok || tok != "oa-access-token" {
		t.Fatalf("expected oa-access-token from vault, got %q (ok=%v)", tok, ok)
	}
}
