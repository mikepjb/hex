package main

import (
	"path/filepath"
	"testing"

	"hex/internal/auth"
	"hex/internal/config"
)

func TestProviderAuthStatusReportsTheCommandSource(t *testing.T) {
	// A provider whose bearer comes from a command is not unauthenticated: the
	// store knows nothing about it, so its own view would say "none".
	store, err := auth.Open(filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatalf("auth.Open failed: %v", err)
	}
	vertex := config.Provider{
		BaseURL:           "https://us-central1-aiplatform.googleapis.com/v1/x",
		CredentialCommand: []string{"gcloud", "auth", "print-access-token"},
	}
	if got := providerAuthStatus(store, "vertex", vertex); got != "command" {
		t.Fatalf("status = %q, want command", got)
	}
	// Every other provider keeps the store's answer, so nothing about the
	// existing listings changes.
	plain := config.Provider{BaseURL: "https://api.openai.com/v1", APIKeyEnv: "NO_SUCH_KEY"}
	if got := providerAuthStatus(store, "openai", plain); got != "none" {
		t.Fatalf("status = %q, want none", got)
	}
}
