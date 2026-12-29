package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/provider"
	"hex/internal/tools"
)

// mcpSpecs filters the registry's whole tool list down to the MCP ones: the
// core tools are always present, and a test is asking what the server added.
func mcpSpecs(specs []provider.ToolSpec) []provider.ToolSpec {
	var mcp_specs []provider.ToolSpec
	for _, spec := range specs {
		if strings.HasPrefix(spec.Name, "mcp__") {
			mcp_specs = append(mcp_specs, spec)
		}
	}
	return mcp_specs
}

// fakeMCPServer answers the three methods the client speaks. It records the
// last Authorization header it saw, which is how the tests assert that a
// configured token actually reached the wire.
type fakeMCPServer struct {
	server   *httptest.Server
	tools    []string
	lastAuth string
}

func newFakeMCPServer(t *testing.T, tool_names ...string) *fakeMCPServer {
	t.Helper()
	fake := &fakeMCPServer{tools: tool_names}
	fake.server = httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		fake.lastAuth = request.Header.Get("Authorization")
		var payload struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(writer, "bad request", http.StatusBadRequest)
			return
		}
		if payload.Method == "notifications/initialized" {
			writer.WriteHeader(http.StatusAccepted)
			return
		}
		result := map[string]any{}
		switch payload.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18"}
		case "tools/list":
			listed := make([]map[string]any, 0, len(fake.tools))
			for _, name := range fake.tools {
				listed = append(listed, map[string]any{
					"name":        name,
					"description": "a read tool",
				})
			}
			result = map[string]any{"tools": listed}
		case "tools/call":
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "42 rows"}},
			}
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      payload.ID,
			"result":  result,
		})
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func TestBuildMCPServersSkipsDisabledAndResolvesTheStore(t *testing.T) {
	fake := newFakeMCPServer(t, "query_datasource", "update_dashboard")
	store, err := auth.Open(filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("grafana-mcp", "stored-secret"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{MCP: map[string]config.MCPServer{
		"grafana": {
			URL:          fake.server.URL,
			TokenEnv:     "GRAFANA_MCP_TOKEN",
			EnabledTools: []string{"query_datasource"},
		},
		"off": {
			URL:      fake.server.URL,
			Disabled: true,
		},
	}}

	servers, problems := buildMCPServers(cfg, t.TempDir(), store)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %+v", problems)
	}
	if len(servers) != 1 {
		t.Fatalf("expected the enabled server only, got %d", len(servers))
	}

	registry, err := tools.NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	registry.SetMCP(servers)
	specs := mcpSpecs(registry.Specs())
	if len(specs) != 1 || specs[0].Name != "mcp__grafana__query_datasource" {
		t.Fatalf("expected only the allowlisted tool, got %+v", specs)
	}
	if fake.lastAuth != "Bearer stored-secret" {
		t.Fatalf("expected the auth-store token on the wire, got %q", fake.lastAuth)
	}

	execution := registry.Execute(context.Background(), provider.ToolCall{
		Name:      "mcp__grafana__query_datasource",
		Arguments: `{"datasourceUid":"prom"}`,
	})
	if execution.IsError || execution.Output != "42 rows" {
		t.Fatalf("unexpected execution %+v", execution)
	}
}

// A server whose token env var is missing contributes no tools and is reported
// rather than failing the session.
func TestBuildMCPServersReportsAMissingCredential(t *testing.T) {
	fake := newFakeMCPServer(t, "query_datasource")
	cfg := config.Config{MCP: map[string]config.MCPServer{
		"grafana": {URL: fake.server.URL, TokenEnv: "HEX_TEST_ABSENT_TOKEN"},
	}}
	servers, problems := buildMCPServers(cfg, t.TempDir(), nil)
	if len(servers) != 0 {
		t.Fatalf("expected no servers, got %d", len(servers))
	}
	if len(problems) != 1 || problems[0].Server != "grafana" {
		t.Fatalf("expected one problem for grafana, got %+v", problems)
	}
}

// A server with no credential at all still connects: an internal MCP server
// behind the network is the common case.
func TestBuildMCPServersAllowsAnUnauthenticatedServer(t *testing.T) {
	fake := newFakeMCPServer(t, "list_datasources")
	cfg := config.Config{MCP: map[string]config.MCPServer{
		"grafana": {URL: fake.server.URL},
	}}
	servers, problems := buildMCPServers(cfg, t.TempDir(), nil)
	if len(problems) != 0 || len(servers) != 1 {
		t.Fatalf("expected one unauthenticated server, got %+v %+v", servers, problems)
	}
	registry, err := tools.NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	registry.SetMCP(servers)
	specs := mcpSpecs(registry.Specs())
	if len(specs) != 1 || specs[0].Name != "mcp__grafana__list_datasources" {
		t.Fatalf("respecting an empty allowlist as allow-all: %+v", specs)
	}
	if fake.lastAuth != "" {
		t.Fatalf("expected no Authorization header, got %q", fake.lastAuth)
	}
}

// The oauth path is built from config through the one mapping, and a missing
// client id env is a named problem rather than a silent skip.
func TestBuildMCPServersOAuthNeedsTheClientIDEnv(t *testing.T) {
	fake := newFakeMCPServer(t, "query_datasource")
	cfg := config.Config{MCP: map[string]config.MCPServer{
		"grafana": {
			URL: fake.server.URL,
			OAuth: &config.MCPOAuth{
				Issuer:      fake.server.URL,
				ClientIDEnv: "HEX_TEST_ABSENT_CLIENT_ID",
			},
		},
	}}
	servers, problems := buildMCPServers(cfg, t.TempDir(), nil)
	if len(servers) != 0 || len(problems) != 1 {
		t.Fatalf("expected a named problem, got %+v %+v", servers, problems)
	}
	if problems[0].Reason == "" {
		t.Fatal("expected the problem to name the missing variable")
	}
}
