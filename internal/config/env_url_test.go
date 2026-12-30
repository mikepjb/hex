package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// vertexConfig is the shape a Vertex provider is written in: the project id is
// a ${VAR} reference so it never lands in the config file.
const vertexConfig string = `
models:
  - vertex/gemini-2.5-pro
providers:
  vertex:
    base_url: https://us-central1-aiplatform.googleapis.com/v1/projects/` +
	`${VERTEX_PROJECT}/locations/us-central1/endpoints/openapi
    credential_command: [gcloud, auth, print-access-token]
`

func TestLoadExpandsEnvRefsInBaseURL(t *testing.T) {
	cfg_path := writeConfig(t, vertexConfig)
	t.Setenv("VERTEX_PROJECT", "my-work-project")
	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	url := cfg.Providers["vertex"].BaseURL
	if !strings.Contains(url, "/projects/my-work-project/") {
		t.Fatalf("expected the expanded project, got %q", url)
	}
	if strings.Contains(url, "${") {
		t.Fatalf("a reference must be resolved, got %q", url)
	}
}

func TestLoadRejectsAnUnsetEnvRef(t *testing.T) {
	// An unset variable must fail the load rather than expand to "" and send a
	// credential to an endpoint nobody named.
	cfg_path := writeConfig(t, vertexConfig)
	t.Setenv("VERTEX_PROJECT", "")
	_, err := Load(cfg_path)
	if err == nil {
		t.Fatal("expected an error for an unset ${VAR} in base_url")
	}
	if !strings.Contains(err.Error(), "VERTEX_PROJECT") {
		t.Fatalf("the error must name the variable, got %v", err)
	}
}

func TestLoadRejectsAMalformedEnvRef(t *testing.T) {
	cfg_path := writeConfig(t, `
providers:
  vertex:
    base_url: https://us-central1-aiplatform.googleapis.com/v1/projects/${VERTEX_PROJECT
`)
	if _, err := Load(cfg_path); err == nil {
		t.Fatal("expected an error for an unterminated ${ reference")
	}
}

func TestSaveKeepsTheReferenceNotTheValue(t *testing.T) {
	// A profile edit saves the whole config back. The expanded URL must not be
	// what lands on disk: the project id would be baked into config.yaml, which
	// is the thing the reference exists to avoid.
	cfg_path := writeConfig(t, vertexConfig)
	t.Setenv("VERTEX_PROJECT", "my-work-project")
	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if err := Save(cfg_path, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	saved, err := os.ReadFile(cfg_path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "my-work-project") {
		t.Fatalf("the project id was written to config:\n%s", saved)
	}
	if !strings.Contains(string(saved), "${VERTEX_PROJECT}") {
		t.Fatalf("the reference must survive a save:\n%s", saved)
	}
}

func TestDisplayURLMasksTheResourcePath(t *testing.T) {
	provider := Provider{
		BaseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/" +
			"my-work-project/locations/us-central1/endpoints/openapi",
	}
	displayed := provider.DisplayURL()
	if strings.Contains(displayed, "my-work-project") {
		t.Fatalf("the project id must not be displayed: %q", displayed)
	}
	if !strings.HasPrefix(displayed, "https://us-central1-aiplatform.googleapis.com") {
		t.Fatalf("the host must stay, got %q", displayed)
	}
	if !strings.Contains(displayed, "/v1") {
		t.Fatalf("the API version is not a secret, got %q", displayed)
	}
}

func TestDisplayURLKeepsAPlainVersionedEndpoint(t *testing.T) {
	// A base_url that is only an API version names no resource, so the listing
	// reads exactly as before.
	for _, url := range []string{
		"http://127.0.0.1:7777/v1",
		"https://api.openai.com/v1",
	} {
		provider := Provider{BaseURL: url}
		if displayed := provider.DisplayURL(); displayed != url {
			t.Fatalf("DisplayURL(%q) = %q, want it unchanged", url, displayed)
		}
	}
	// Anything deeper is masked, because a path segment is where a tenant or
	// deployment name lives. Masking a harmless one costs a few characters;
	// missing a sensitive one puts it in a screenshot.
	deeper := Provider{BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai"}
	if displayed := deeper.DisplayURL(); displayed !=
		"https://generativelanguage.googleapis.com/v1beta/…" {
		t.Fatalf("expected the tail masked, got %q", displayed)
	}
}

// writeConfig writes a config file into a temp dir and returns its path.
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
