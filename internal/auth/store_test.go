package auth

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreSaveReloadRedactionAndEnvFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open missing file failed: %v", err)
	}

	env := func(key string) string {
		if key == "GEMINI_API_KEY" {
			return "env-gemini-key"
		}
		return ""
	}
	if got, ok := store.Resolve("google", "GEMINI_API_KEY", env); !ok || got != "env-gemini-key" {
		t.Fatalf("expected env fallback, got %q (ok=%v)", got, ok)
	}

	if err := store.Set("openai", "sk-openai-123"); err != nil {
		t.Fatal(err)
	}
	if err := store.Set("google", "stored-gemini-key"); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on auth.json, got %v (err=%v)", info.Mode().Perm(), err)
	}
	if strings.Contains(fmt.Sprintf("%v %#v", store, store), "sk-openai-123") {
		t.Fatal("secret leaked in String/GoString output")
	}

	reloaded, err := Open(path)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	got, ok := reloaded.Resolve("google", "GEMINI_API_KEY", env)
	if !ok || got != "stored-gemini-key" {
		t.Fatalf("expected stored key precedence over env, got %q (ok=%v)", got, ok)
	}
}

// The agent host identity has to survive restarts: the authorization server
// keys per-host attribution off it, so a fresh urn:uuid per sign-in would
// look like a new machine every time.
func TestStoreHostIDIsStableAcrossReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first := store.HostID()
	if !strings.HasPrefix(first, "urn:uuid:") {
		t.Fatalf("HostID = %q, want a urn:uuid", first)
	}
	if again := store.HostID(); again != first {
		t.Fatalf("HostID changed within a process: %q then %q", first, again)
	}
	if err := store.Save(); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.HostID(); got != first {
		t.Fatalf("HostID changed across reload: %q then %q", first, got)
	}
}

// Two hex sessions share one auth.json. A long-running session used to hold a
// snapshot taken at startup, so a sign-in or a refresh token rotation done by
// the other session was invisible to it — and its own Save deleted that entry.
func TestStoreReloadsAcrossProcessesAndMergesOnSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	long_running, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	// The sibling signs in to hyper while the first session is already up.
	if err := sibling.SetOAuth("hyper", OAuthSession{
		AccessToken:  "hy-from-sibling",
		RefreshToken: "ref-sibling",
		ExpiresAt:    time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := sibling.Save(); err != nil {
		t.Fatal(err)
	}

	if token, ok := long_running.ResolveBearer(
		context.Background(), "hyper", "HYPER_API_KEY", func(string) string { return "" },
	); !ok || token != "hy-from-sibling" {
		t.Fatalf("long-running session did not see the sibling sign-in: %q (ok=%v)", token, ok)
	}

	// The sibling then rotates the refresh token and persists it; the next
	// resolve must pick up the new pair rather than exchange the spent one.
	if err := sibling.SetOAuth("hyper", OAuthSession{
		AccessToken:  "hy-rotated",
		RefreshToken: "ref-rotated",
		ExpiresAt:    time.Now().UTC().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := sibling.Save(); err != nil {
		t.Fatal(err)
	}
	long_running.ReloadIfChanged()
	if sess, _ := long_running.GetOAuth("hyper"); sess.AccessToken != "hy-rotated" ||
		sess.RefreshToken != "ref-rotated" {
		t.Fatalf("long-running session kept a spent refresh token: %+v", sess)
	}

	// A save from the stale snapshot must not delete the sibling's provider:
	// the long-running session only knows about its own API key.
	if err := long_running.Set("google", "google-key"); err != nil {
		t.Fatal(err)
	}
	if err := long_running.Save(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.GetOAuth("hyper"); !ok {
		t.Fatal("Save from a stale snapshot deleted the sibling's hyper session")
	}
	if got, ok := reloaded.Resolve("google", "GEMINI_API_KEY", nil); !ok || got != "google-key" {
		t.Fatalf("expected the saved google key, got %q (ok=%v)", got, ok)
	}
}
