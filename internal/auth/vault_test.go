package auth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fastTestVault(t *testing.T) *Vault {
	t.Helper()
	vault := NewVault(filepath.Join(t.TempDir(), "auth.enc"))
	vault.params = KDFParams{Time: 1, MemoryKiB: 8 * 1024, Threads: 1}
	return vault
}

func TestVaultSaveUnlockLockAndWrongPassphrase(t *testing.T) {
	vault := fastTestVault(t)
	passphrase := []byte("correct-horse-battery")

	if err := vault.Set("openai", "sk-secret"); !errors.Is(err, ErrVaultLocked) {
		t.Fatalf("expected ErrVaultLocked before unlock, got %v", err)
	}
	if err := vault.Unlock(passphrase); err != nil {
		t.Fatalf("initial Unlock failed: %v", err)
	}
	if err := vault.Set("openai", "sk-openai-123"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if err := vault.Set("hyper", "hy-secret-456"); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	if err := vault.Save(passphrase); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	// Ensure secrets are not plaintext on disk and never appear in fmt output.
	disk_bytes, err := os.ReadFile(vault.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(disk_bytes), "sk-openai-123") {
		t.Fatal("plaintext secret leaked to encrypted vault file")
	}
	if strings.Contains(fmt.Sprintf("%v %#v", vault, vault), "sk-openai-123") {
		t.Fatal("secret leaked in String/GoString output")
	}

	reloaded := NewVault(vault.path)
	if err := reloaded.Unlock([]byte("wrong-passphrase")); !errors.Is(err, ErrInvalidPassphrase) {
		t.Fatalf("expected ErrInvalidPassphrase, got %v", err)
	}
	if err := reloaded.Unlock(passphrase); err != nil {
		t.Fatalf("reloaded Unlock failed: %v", err)
	}
	got, ok := reloaded.Resolve("openai", "OPENAI_API_KEY", func(string) string { return "" })
	if !ok || got != "sk-openai-123" {
		t.Fatalf("expected sk-openai-123, got %q (ok=%v)", got, ok)
	}

	reloaded.Lock()
	if reloaded.IsUnlocked() {
		t.Fatal("expected vault to be locked after Lock()")
	}
	if _, ok := reloaded.Resolve("openai", "", nil); ok {
		t.Fatal("expected locked vault not to return stored secret")
	}
}

func TestVaultResolveFallsBackToEnv(t *testing.T) {
	vault := fastTestVault(t)
	env := func(key string) string {
		if key == "GEMINI_API_KEY" {
			return "env-gemini-key"
		}
		return ""
	}
	got, ok := vault.Resolve("google", "GEMINI_API_KEY", env)
	if !ok || got != "env-gemini-key" {
		t.Fatalf("expected env fallback, got %q (ok=%v)", got, ok)
	}

	if err := vault.Unlock([]byte("pass")); err != nil {
		t.Fatal(err)
	}
	if err := vault.Set("google", "vault-gemini-key"); err != nil {
		t.Fatal(err)
	}
	got, ok = vault.Resolve("google", "GEMINI_API_KEY", env)
	if !ok || got != "vault-gemini-key" {
		t.Fatalf("expected vault to take precedence over env, got %q (ok=%v)", got, ok)
	}
}
