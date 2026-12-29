package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"hex/internal/engine"
	"hex/internal/mcp"
	"hex/internal/provider"
)

const (
	mcp_tool_prefix    = "mcp"
	mcp_tool_delimiter = "__"
	// mcp_tool_name_bytes_max is the name length a provider accepts. A server's
	// own name is kept when it fits, which it almost always does.
	mcp_tool_name_bytes_max = 128
	// mcp_tool_output_bytes_max caps one tool result before it reaches the
	// transcript, so a server answering with a megabyte cannot crowd out the
	// conversation. The client's own cap is the outer bound; this is the
	// display bound.
	mcp_tool_output_bytes_max = 32 << 10
)

// MCPServer is a remote MCP server the registry exposes tools for. The
// allowlist is the read-only guarantee: a tool not named here is neither
// offered to the model nor dispatched, whatever the server advertises.
type MCPServer struct {
	Client       *mcp.Client
	EnabledTools []string
}

// mcpTools is the snapshot the registry serves from. The tool list comes from
// a network call, so it is cached and refreshed only when the snapshot is
// empty: Specs runs every round, and a listing per round would put the server
// in the hot path.
type mcpTools struct {
	servers []MCPServer
	mu      sync.Mutex
	cached  []provider.ToolSpec
	by_name map[string]mcpToolRef
	loaded  bool
}

// mcpToolRef is where one model-visible tool lives on its server: which server
// and the server's own name for the tool.
type mcpToolRef struct {
	server    int
	tool_name string
}

func (reg *Registry) SetMCP(servers []MCPServer) {
	reg.mu.Lock()
	reg.mcp = &mcpTools{servers: servers}
	reg.mu.Unlock()
}

// mcpSpecs returns the tools every configured server offers, filtered by each
// server's allowlist. A server that fails to list its tools contributes
// nothing and does not stop the turn: an unreachable integration is reported
// when the model tries to use it, not as a failed session.
func (tools *mcpTools) specs(ctx context.Context) []provider.ToolSpec {
	tools.mu.Lock()
	defer tools.mu.Unlock()
	if tools.loaded {
		return tools.cached
	}
	var specs []provider.ToolSpec
	by_name := map[string]mcpToolRef{}
	for index, server := range tools.servers {
		listed, err := server.Client.ListTools(ctx)
		if err != nil {
			continue
		}
		for _, tool := range listed {
			if !server.allows(tool.Name) {
				continue
			}
			name := mcpToolName(server.Client.Name(), tool.Name)
			if _, taken := by_name[name]; taken {
				continue
			}
			by_name[name] = mcpToolRef{server: index, tool_name: tool.Name}
			specs = append(specs, provider.ToolSpec{
				Name:        name,
				Description: mcpToolDescription(server.Client.Name(), tool),
				Parameters:  mcpToolParameters(tool.InputSchema),
			})
		}
	}
	tools.cached = specs
	tools.by_name = by_name
	tools.loaded = len(specs) > 0
	return specs
}

// allows reports whether the server's allowlist admits a tool. An empty list
// admits everything, which is the right default for a server that only reads.
func (server MCPServer) allows(tool_name string) bool {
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

// mcpToolName is the model-visible name for one server tool: the namespace a
// reader expects, mcp__<server>__<tool>, cut to the provider's name limit.
func mcpToolName(server_name string, tool_name string) string {
	name := mcp_tool_prefix + mcp_tool_delimiter + server_name + mcp_tool_delimiter + tool_name
	if len(name) <= mcp_tool_name_bytes_max {
		return name
	}
	return name[:mcp_tool_name_bytes_max]
}

// mcpToolDescription says which server the tool belongs to, because a model
// seeing mcp__grafana__query_datasource should know that is where the answer
// comes from, and that it is a read.
func mcpToolDescription(server_name string, tool mcp.Tool) string {
	description := strings.TrimSpace(tool.Description)
	if description == "" {
		return fmt.Sprintf("%s (read-only tool on the %s MCP server)", tool.Name, server_name)
	}
	return fmt.Sprintf("%s\n\n(from the %s MCP server)", description, server_name)
}

// mcpToolParameters falls back to an empty object schema when the server sent
// none: a provider rejects a tool whose parameters are not a JSON schema.
func mcpToolParameters(schema json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(schema))
	if trimmed == "" || trimmed[0] != '{' {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return schema
}

// execMCPTool dispatches one namespaced tool to its server.
func (reg *Registry) execMCPTool(
	ctx context.Context,
	call provider.ToolCall,
) engine.ToolExecution {
	reg.mu.RLock()
	tools := reg.mcp
	reg.mu.RUnlock()
	if tools == nil {
		return toolError(call.Name, errors.New("no MCP server is configured"))
	}
	// specs fills the snapshot on first use; the lookup must happen under the
	// same lock the filling holds, so a call that arrives before the first
	// listing waits for it rather than reading an empty map.
	tools.specs(ctx)
	tools.mu.Lock()
	ref, ok := tools.by_name[call.Name]
	tools.mu.Unlock()
	if !ok {
		return toolError(call.Name, fmt.Errorf("unknown MCP tool %q", call.Name))
	}
	server := tools.servers[ref.server]
	result, err := server.Client.CallTool(ctx, ref.tool_name, json.RawMessage(call.Arguments))
	if err != nil {
		return toolError(call.Name, err)
	}
	output := capToolOutput(result.Text)
	execution := engine.ToolExecution{
		Output:  output,
		Summary: call.Name,
		IsError: result.IsError,
	}
	if result.IsError {
		execution.Output = "error: " + output
	}
	return execution
}

// capToolOutput bounds what a server's answer contributes to the transcript.
func capToolOutput(text string) string {
	if len(text) <= mcp_tool_output_bytes_max {
		return text
	}
	cut := text[:mcp_tool_output_bytes_max]
	if idx := strings.LastIndexByte(cut, '\n'); idx > 0 {
		cut = cut[:idx]
	}
	return cut + fmt.Sprintf("\n... truncated at %d bytes (narrow the query)",
		mcp_tool_output_bytes_max)
}
