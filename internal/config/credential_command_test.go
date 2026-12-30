package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCredentialCommandForVertex(t *testing.T) {
	// The shape a Vertex provider is written in: an OpenAI-compatible endpoint
	// and a command that prints a Google access token, with no api_key_env at
	// all. The built-in google entry must not fill one in behind it, or the
	// provider would fail its own one-credential-source check.
	vertex_url := "https://us-central1-aiplatform.googleapis.com/v1/projects/p/" +
		"locations/us-central1/endpoints/openapi"
	yaml_text := `
models:
  - vertex/gemini-2.5-pro
profiles:
  work:
    providers: [vertex]
    orchestrator: vertex/gemini-2.5-pro
providers:
  vertex:
    base_url: ` + vertex_url + `
    credential_command: [gcloud, auth, print-access-token]
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	vertex := cfg.Providers["vertex"]
	if len(vertex.CredentialCommand) != 3 || vertex.CredentialCommand[0] != "gcloud" {
		t.Fatalf("credential_command = %v, want [gcloud auth print-access-token]",
			vertex.CredentialCommand)
	}
	if vertex.APIKeyEnv != "" {
		t.Fatalf("api_key_env = %q, want empty beside a credential_command",
			vertex.APIKeyEnv)
	}
}

func TestLoadGoogleCredentialCommandDoesNotInheritAPIKeyEnv(t *testing.T) {
	// google is a built-in provider with a default api_key_env. Naming a
	// credential command on it replaces that source rather than sitting beside
	// it, so the default must not be merged in.
	vertex_url := "https://us-central1-aiplatform.googleapis.com/v1/projects/p/" +
		"locations/us-central1/endpoints/openapi"
	yaml_text := `
models:
  - google/gemini-2.5-pro
providers:
  google:
    base_url: ` + vertex_url + `
    credential_command: [gcloud, auth, print-access-token]
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got := cfg.Providers["google"].APIKeyEnv; got != "" {
		t.Fatalf("google api_key_env = %q, want empty beside a credential_command", got)
	}
}

func TestLoadRejectsTwoCredentialSources(t *testing.T) {
	// Both a key and a command is ambiguous about which bearer wins, so it is
	// rejected at load the way an MCP server with both a token and oauth is.
	vertex_url := "https://us-central1-aiplatform.googleapis.com/v1/projects/p/" +
		"locations/us-central1/endpoints/openapi"
	yaml_text := `
models:
  - vertex/gemini-2.5-pro
providers:
  vertex:
    base_url: ` + vertex_url + `
    api_key_env: VERTEX_KEY
    credential_command: [gcloud, auth, print-access-token]
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(cfg_path)
	if err == nil {
		t.Fatal("expected an error for a provider with two credential sources")
	}
	if !strings.Contains(err.Error(), "credential_command") {
		t.Fatalf("the error must name the key at fault, got %v", err)
	}
}

func TestLoadRejectsEmptyCredentialCommandArgument(t *testing.T) {
	// An empty argument is a typo in the command rather than a working one, and
	// it would be passed to exec as an argument.
	vertex_url := "https://us-central1-aiplatform.googleapis.com/v1/projects/p/" +
		"locations/us-central1/endpoints/openapi"
	yaml_text := `
models:
  - vertex/gemini-2.5-pro
providers:
  vertex:
    base_url: ` + vertex_url + `
    credential_command: [gcloud, ""]
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(cfg_path); err == nil {
		t.Fatal("expected an error for an empty credential_command argument")
	}
}
