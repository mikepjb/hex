package main

import (
	"os"
	"sort"
	"strings"
	"time"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/mcp"
	"hex/internal/tools"
)

const mcp_timeout_default = 30 * time.Second

// buildMCPServers turns the config's mcp: block into the servers the registry
// exposes tools for. Disabled entries are dropped here rather than at call
// time, so a switched-off server appears in no tool list at all.
//
// A server whose credential cannot be resolved contributes nothing and does not
// fail the session: an integration the user has not signed in to yet is a
// missing tool, not a broken harness. The reason is kept per server so the
// modal and the CLI can say why.
func buildMCPServers(
	cfg config.Config,
	data_dir string,
	store *auth.Store,
) ([]tools.MCPServer, []MCPProblem) {
	names := make([]string, 0, len(cfg.MCP))
	for name := range cfg.MCP {
		names = append(names, name)
	}
	sort.Strings(names)

	var servers []tools.MCPServer
	var problems []MCPProblem
	for _, name := range names {
		server_cfg := cfg.MCP[name]
		if server_cfg.Disabled {
			continue
		}
		client, problem := buildMCPClient(name, server_cfg, data_dir, store)
		if problem != nil {
			problems = append(problems, *problem)
			continue
		}
		servers = append(servers, tools.MCPServer{
			Client:       client,
			EnabledTools: server_cfg.EnabledTools,
		})
	}
	return servers, problems
}

// MCPProblem is one configured server that could not be built, with the reason
// a reader can act on: usually an env var to export or a sign-in to run.
type MCPProblem struct {
	Server string
	Reason string
}

// buildMCPClient resolves one server's credential and builds its client.
//
// The credential paths are exclusive, which config already enforces: an oauth
// client that fetches and renews its own bearer, a static token from the env
// var the config names, or a header of the server's own choosing. A server on
// an internal network needs none of them.
func buildMCPClient(
	name string,
	server_cfg config.MCPServer,
	data_dir string,
	store *auth.Store,
) (*mcp.Client, *MCPProblem) {
	timeout := mcp_timeout_default
	if server_cfg.TimeoutMs > 0 {
		timeout = time.Duration(server_cfg.TimeoutMs) * time.Millisecond
	}
	options := mcp.Options{
		Name:    name,
		URL:     server_cfg.URL,
		Timeout: timeout,
	}
	if server_cfg.OAuth != nil {
		spec, err := config.MCPOAuthSpec(name, server_cfg, data_dir, os.Getenv)
		if err != nil {
			return nil, &MCPProblem{Server: name, Reason: err.Error()}
		}
		options.OAuth = spec
	}
	if strings.TrimSpace(server_cfg.TokenEnv) != "" {
		secret, ok := resolveMCPEnv(server_cfg.TokenEnv, name, store)
		if !ok {
			return nil, &MCPProblem{
				Server: name,
				Reason: "mcp " + name + ": " + server_cfg.TokenEnv + " is not set",
			}
		}
		options.Bearer = secret
	}
	if server_cfg.HeaderName != "" {
		secret, ok := resolveMCPEnv(server_cfg.HeaderEnv, name, store)
		if !ok {
			return nil, &MCPProblem{
				Server: name,
				Reason: "mcp " + name + ": " + server_cfg.HeaderEnv + " is not set",
			}
		}
		options.HeaderName = server_cfg.HeaderName
		options.HeaderValue = secret
	}
	client, err := mcp.New(options)
	if err != nil {
		return nil, &MCPProblem{Server: name, Reason: err.Error()}
	}
	return client, nil
}

// resolveMCPEnv reads a server's secret from the auth store first and the
// environment second, the same precedence a provider key has: `hex auth set
// grafana-mcp` is then the durable way to hold it, and an exported variable
// still works for a one-off session.
func resolveMCPEnv(env_name string, server_name string, store *auth.Store) (string, bool) {
	trimmed := strings.TrimSpace(env_name)
	if trimmed == "" {
		return "", false
	}
	if store != nil {
		return store.Resolve(mcpAuthStoreName(server_name), trimmed, os.Getenv)
	}
	secret := strings.TrimSpace(os.Getenv(trimmed))
	return secret, secret != ""
}

// mcpAuthStoreName is the auth-store key for a server's static token, so
// `hex auth set grafana-mcp` and `token_env: GRAFANA_MCP_TOKEN` name the same
// secret. The "-mcp" suffix keeps an MCP server's token from colliding with a
// model provider of the same name.
func mcpAuthStoreName(server_name string) string {
	return server_name + "-mcp"
}
