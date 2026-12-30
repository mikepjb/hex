package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hex/internal/config"
)

// TestVertexProviderStreamsOverTheCredentialCommand is the Vertex AI wire path
// end to end against a fake endpoint: the URL shape a Vertex provider is
// configured with, a bearer printed by a command (gcloud's job in real life),
// a /models listing that 404s because Vertex publishes none, and a streamed
// reply.
func TestVertexProviderStreamsOverTheCredentialCommand(t *testing.T) {
	token_script := writeTokenScript(t)
	var authorized string
	var sent_model string
	server := newVertexFake(t, &authorized, &sent_model)
	defer server.Close()

	cfg := config.Provider{
		BaseURL: server.URL +
			"/v1/projects/demo-proj/locations/us-central1/endpoints/openapi",
		CredentialCommand: []string{token_script},
	}
	client, err := NewClientWithCredential(
		cfg, NewCommandCredential(cfg.CredentialCommand), nil)
	if err != nil {
		t.Fatalf("building the client failed: %v", err)
	}

	// The catalog is absent, and that is fine: it is a 404 a caller can tell
	// apart from a broken endpoint.
	if _, err := client.ListModels(context.Background()); !IsNotFound(err) {
		t.Fatalf("ListModels err = %v, want a 404 the caller can classify", err)
	}

	result, err := client.Stream(context.Background(), Request{
		Model:        "google/gemini-2.5-pro",
		SystemPrompt: "be brief",
		Messages:     []Message{{Role: RoleUser, Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	if result.Content != "hello vertex" {
		t.Fatalf("content = %q, want %q", result.Content, "hello vertex")
	}
	if authorized != "Bearer ya29.vertex-token" {
		t.Fatalf("authorization = %q, want the command's token as a bearer", authorized)
	}
	if sent_model != "google/gemini-2.5-pro" {
		t.Fatalf("model sent = %q, want it passed through", sent_model)
	}
}

// TestVertexProviderWithoutACredentialSendsNoBearer pins the failure mode: with
// no command configured the request still goes out, unauthenticated, and the
// provider's own 401 is the error the user sees.
func TestVertexProviderWithoutACredentialSendsNoBearer(t *testing.T) {
	var authorized string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorized = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"missing credential"}}`)
	}))
	defer server.Close()

	cfg := config.Provider{BaseURL: server.URL + "/v1/projects/p/endpoints/openapi"}
	client, err := NewClientWithCredential(cfg, NewCommandCredential(nil), nil)
	if err != nil {
		t.Fatalf("building the client failed: %v", err)
	}
	_, err = client.Stream(context.Background(), Request{
		Model:    "google/gemini-2.5-pro",
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
	}, nil)
	if err == nil {
		t.Fatal("expected the provider's 401 to surface")
	}
	if authorized != "" {
		t.Fatalf("no credential must mean no Authorization header, got %q", authorized)
	}
}

// newVertexFake stands in for Vertex's OpenAI-compatible endpoint: a /models
// listing that does not exist, and a chat endpoint that streams a reply.
func newVertexFake(
	t *testing.T,
	authorized *string,
	sent_model *string,
) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*authorized = r.Header.Get("Authorization")
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"message":"not found"}}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		*sent_model, _ = body["model"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join([]string{
			`data: {"choices":[{"delta":{"content":"hello "}}]}`,
			"",
			`data: {"choices":[{"delta":{"content":"vertex"}}]}`,
			"",
			"data: [DONE]",
			"",
		}, "\n"))
	}))
}

// writeTokenScript is the stand-in for `gcloud auth print-access-token`.
func writeTokenScript(t *testing.T) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "token.sh")
	if err := os.WriteFile(script,
		[]byte("#!/bin/sh\necho ya29.vertex-token\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}
