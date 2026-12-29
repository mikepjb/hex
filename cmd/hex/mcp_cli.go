package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/mcp"
)

const mcp_usage = `usage: hex mcp <list|tools|login|logout|add>

  hex mcp list                   Configured servers, their auth state and tools
  hex mcp tools <name>           List a server's tools, allowlist marked
  hex mcp login <name>           Sign in to an oauth server
  hex mcp logout <name>          Forget a server's cached token
  hex mcp add <name> --url <url> Add a server to the config
`

// runMCP is the setup surface for remote MCP servers: connect once here, and
// every later session reads the same config and the same token cache.
func runMCP(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, mcp_usage)
		return 2
	}
	cfg_path, cfg, store, err := loadMCPConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex mcp: %v\n", err)
		return 1
	}
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex mcp: %v\n", err)
		return 1
	}
	switch args[0] {
	case "list":
		return runMCPList(cfg, store, data_dir)
	case "tools":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: hex mcp tools <name>")
			return 2
		}
		return runMCPTools(cfg, store, data_dir, args[1])
	case "login":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: hex mcp login <name>")
			return 2
		}
		return runMCPLogin(cfg, data_dir, args[1])
	case "logout":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: hex mcp logout <name>")
			return 2
		}
		return runMCPLogout(cfg, data_dir, args[1])
	case "add":
		return runMCPAdd(cfg_path, cfg, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "hex mcp: unknown subcommand %q\n", args[0])
		fmt.Fprint(os.Stderr, mcp_usage)
		return 2
	}
}

func loadMCPConfig() (string, config.Config, *auth.Store, error) {
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		return "", config.Config{}, nil, err
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		return "", config.Config{}, nil, err
	}
	store, err := auth.Open(auth.Path(cfg_path, os.Getenv))
	if err != nil {
		return "", config.Config{}, nil, err
	}
	return cfg_path, cfg, store, nil
}

// runMCPList prints one line per configured server. The auth state is read
// from local state only — the token cache and the environment — so listing
// never waits on a server, and never needs one to be up.
func runMCPList(cfg config.Config, store *auth.Store, data_dir string) int {
	if len(cfg.MCP) == 0 {
		fmt.Println("no MCP servers configured (try 'hex mcp add <name> --url <url>')")
		return 0
	}
	names := make([]string, 0, len(cfg.MCP))
	for name := range cfg.MCP {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		server := cfg.MCP[name]
		state := mcpAuthState(name, server, store, data_dir)
		tools := mcpAllowlistText(server)
		fmt.Printf("%-16s %-7s %-26s %s\n", name, mcpEnabledText(server.Disabled),
			state, tools)
		fmt.Printf("%-16s %s\n", "", server.URL)
	}
	return 0
}

func mcpEnabledText(disabled bool) string {
	if disabled {
		return "disabled"
	}
	return "enabled"
}

// mcpAuthState names where a server's credential comes from, or that it has
// none. An oauth server reports the cached token's state, which is the only
// part of the answer that can change without editing the config.
func mcpAuthState(
	name string,
	server config.MCPServer,
	store *auth.Store,
	data_dir string,
) string {
	switch {
	case server.OAuth != nil:
		token, ok := readMCPToken(name, server, data_dir)
		if !ok {
			return "oauth: not signed in"
		}
		if token.ExpiresAt.IsZero() {
			return "oauth: signed in"
		}
		if time.Now().UTC().After(token.ExpiresAt) {
			return "oauth: token expired"
		}
		return "oauth: valid for " + mcpDurationLabel(time.Until(token.ExpiresAt))
	case server.HeaderName != "":
		if _, ok := resolveMCPEnv(server.HeaderEnv, name, store); ok {
			return "header: set"
		}
		return "header: " + server.HeaderEnv + " unset"
	case server.TokenEnv != "":
		if _, ok := resolveMCPEnv(server.TokenEnv, name, store); ok {
			return "token: set"
		}
		return "token: " + server.TokenEnv + " unset"
	default:
		return "none"
	}
}

// mcpAllowlistText reports the read-only boundary a reader actually cares
// about: which tools are offered, or that every tool the server lists is.
func mcpAllowlistText(server config.MCPServer) string {
	if len(server.EnabledTools) == 0 {
		return "tools: all advertised"
	}
	return "tools: " + strings.Join(server.EnabledTools, ",")
}

// runMCPTools lists a server's tools and marks which the allowlist admits. It
// is the command that answers "what can Hex actually do with this server", and
// the one that needs the server to be up.
func runMCPTools(cfg config.Config, store *auth.Store, data_dir string, name string) int {
	server, ok := cfg.MCP[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "hex mcp tools: no server named %q\n", name)
		return 1
	}
	client, problem := buildMCPClient(name, server, data_dir, store)
	if problem != nil {
		fmt.Fprintf(os.Stderr, "hex mcp tools: %s\n", problem.Reason)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpCommandTimeout)
	defer cancel()
	tools, err := client.ListTools(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex mcp tools: %v\n", err)
		return 1
	}
	filtered := len(server.EnabledTools) > 0
	for _, tool := range tools {
		mark := " "
		if filtered && !allowsTool(server, tool.Name) {
			mark = "-"
		} else if filtered {
			mark = "+"
		}
		description := strings.ReplaceAll(strings.TrimSpace(tool.Description), "\n", " ")
		if len(description) > 72 {
			description = description[:71] + "…"
		}
		fmt.Printf("%s %-34s %s\n", mark, tool.Name, description)
	}
	return 0
}

// allowsTool reports whether the allowlist admits a tool. An empty allowlist
// admits everything, which is the read-only server's case.
func allowsTool(server config.MCPServer, tool_name string) bool {
	if len(server.EnabledTools) == 0 {
		return true
	}
	for _, allowed := range server.EnabledTools {
		if strings.TrimSpace(allowed) == tool_name {
			return true
		}
	}
	return false
}

// runMCPLogin runs the browser sign-in for an oauth server. The token lands in
// the cache the runtime reads, so the next session is signed in with no
// further step.
func runMCPLogin(cfg config.Config, data_dir string, name string) int {
	server, ok := cfg.MCP[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "hex mcp login: no server named %q\n", name)
		return 1
	}
	if server.OAuth == nil {
		fmt.Fprintf(os.Stderr,
			"hex mcp login: %q has no oauth block (use 'hex auth set %s')\n",
			name, mcpAuthStoreName(name))
		return 1
	}
	spec, err := config.MCPOAuthSpec(name, server, data_dir, os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex mcp login: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpLoginTimeout)
	defer cancel()
	token, err := mcp.SignIn(ctx, mcp.LoginOptions{
		Spec:        *spec,
		OpenBrowser: auth.OpenBrowser,
		OnURL: func(target_url string) {
			fmt.Printf("Open this URL to sign in:\n%s\n", target_url)
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex mcp login: %v\n", err)
		return 1
	}
	if token.ExpiresAt.IsZero() {
		fmt.Printf("signed in to %s\n", name)
	} else {
		fmt.Printf("signed in to %s, token valid for %s\n",
			name, mcpDurationLabel(time.Until(token.ExpiresAt)))
	}
	return 0
}

// runMCPLogout deletes a server's cached token, which is the whole of "sign
// out" for a client that holds nothing else.
func runMCPLogout(cfg config.Config, data_dir string, name string) int {
	server, ok := cfg.MCP[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "hex mcp logout: no server named %q\n", name)
		return 1
	}
	path := mcpTokenCachePath(name, server, data_dir)
	if path == "" {
		fmt.Fprintf(os.Stderr, "hex mcp logout: %q keeps no token cache\n", name)
		return 1
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "hex mcp logout: %v\n", err)
		return 1
	}
	fmt.Printf("signed out of %s\n", name)
	return 0
}

// runMCPAdd writes one server into the config file, so connecting a server is
// a command rather than an edit. It refuses to overwrite an existing entry: a
// second add for the same name would otherwise silently drop whatever the
// first one configured.
func runMCPAdd(cfg_path string, cfg config.Config, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr,
			"usage: hex mcp add <name> --url <url> [--tools a,b] [--token-env VAR]")
		return 2
	}
	name := strings.TrimSpace(args[0])
	server := config.MCPServer{}
	for idx := 1; idx < len(args); idx++ {
		switch args[idx] {
		case "--url":
			idx++
			server.URL = argValue(args, idx)
		case "--tools":
			idx++
			server.EnabledTools = splitToolList(argValue(args, idx))
		case "--token-env":
			idx++
			server.TokenEnv = argValue(args, idx)
		default:
			fmt.Fprintf(os.Stderr, "hex mcp add: unknown flag %q\n", args[idx])
			return 2
		}
	}
	if name == "" || strings.TrimSpace(server.URL) == "" {
		fmt.Fprintln(os.Stderr, "hex mcp add: a server name and --url are required")
		return 2
	}
	if _, exists := cfg.MCP[name]; exists {
		fmt.Fprintf(os.Stderr, "hex mcp add: %q is already configured\n", name)
		return 1
	}
	if cfg.MCP == nil {
		cfg.MCP = map[string]config.MCPServer{}
	}
	cfg.MCP[name] = server
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "hex mcp add: %v\n", err)
		return 1
	}
	if err := config.Save(cfg_path, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "hex mcp add: %v\n", err)
		return 1
	}
	fmt.Printf("added MCP server %q\n", name)
	return 0
}

func argValue(args []string, idx int) string {
	if idx >= len(args) {
		return ""
	}
	return args[idx]
}

// splitToolList reads a comma-separated allowlist, dropping the empties a
// trailing comma leaves behind.
func splitToolList(raw string) []string {
	var tools []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			tools = append(tools, trimmed)
		}
	}
	return tools
}

const (
	mcpCommandTimeout = 30 * time.Second
	mcpLoginTimeout   = 5 * time.Minute
)

// mcpDurationLabel renders a token's remaining life in the one unit a reader
// needs: minutes under an hour, hours under a day, days after that.
func mcpDurationLabel(remaining time.Duration) string {
	switch {
	case remaining <= 0:
		return "expired"
	case remaining < time.Minute:
		return fmt.Sprintf("%ds", int(remaining.Seconds()))
	case remaining < time.Hour:
		return fmt.Sprintf("%dm", int(remaining.Minutes()))
	case remaining < 24*time.Hour:
		return fmt.Sprintf("%dh", int(remaining.Hours()))
	default:
		return fmt.Sprintf("%dd", int(remaining.Hours()/24))
	}
}

// mcpTokenCachePath is where this build keeps a server's oauth token: the
// config's own path when it states one, otherwise the data directory's.
func mcpTokenCachePath(name string, server config.MCPServer, data_dir string) string {
	if server.OAuth == nil {
		return ""
	}
	if path := strings.TrimSpace(server.OAuth.TokenCachePath); path != "" {
		return path
	}
	if data_dir == "" {
		return ""
	}
	return config.MCPTokenCachePath(data_dir, name)
}

// readMCPToken reads the cached token for the listing's auth state. A file that
// is absent or unreadable is simply "not signed in".
func readMCPToken(name string, server config.MCPServer, data_dir string) (mcp.TokenState, bool) {
	path := mcpTokenCachePath(name, server, data_dir)
	if path == "" {
		return mcp.TokenState{}, false
	}
	return mcp.ReadTokenState(mcp.OAuthSpec{TokenCachePath: path})
}
