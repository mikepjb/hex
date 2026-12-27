package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
