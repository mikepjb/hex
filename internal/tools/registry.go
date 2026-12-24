package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/sandbox"
)

const (
	read_bytes_max      int64  = 512 << 10
	read_lines_default  uint32 = 200
	read_lines_max      uint32 = 2000
	write_bytes_max     int64  = 1 << 20
	glob_results_max    uint32 = 200
	grep_output_max     int64  = 64 << 10
	bash_output_max     int64  = 64 << 10
	bash_timeout_ms_def uint32 = 30_000
	bash_timeout_ms_max uint32 = 120_000
)

type TodoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

type Registry struct {
	policy  sandbox.Policy
	hex_exe string
	mu      sync.RWMutex
	todos   []TodoItem
}

func NewRegistry(work_dir string, hex_exe string) (*Registry, error) {
	policy, err := sandbox.DefaultPolicy(work_dir)
	if err != nil {
		return nil, err
	}
	return &Registry{
		policy:  policy,
		hex_exe: hex_exe,
	}, nil
}

func (reg *Registry) Todos() []TodoItem {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return slices.Clone(reg.todos)
}

func (reg *Registry) Specs() []provider.ToolSpec {
	return []provider.ToolSpec{
		{
			Name:        "read",
			Description: "Read a file with line numbers (optional offset and limit).",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"path":{"type":"string"},` +
					`"offset":{"type":"integer"},"limit":{"type":"integer"}},` +
					`"required":["path"]}`,
			),
		},
		{
			Name:        "write",
			Description: "Create or overwrite a file inside the workspace.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"path":{"type":"string"},` +
					`"content":{"type":"string"}},"required":["path","content"]}`,
			),
		},
		{
			Name:        "edit",
			Description: "Replace an exact string in a workspace file.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"path":{"type":"string"},` +
					`"old_string":{"type":"string"},"new_string":{"type":"string"},` +
					`"replace_all":{"type":"boolean"}},` +
					`"required":["path","old_string","new_string"]}`,
			),
		},
		{
			Name:        "glob",
			Description: "Find files matching a glob pattern.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"pattern":{"type":"string"},` +
					`"path":{"type":"string"}},"required":["pattern"]}`,
			),
		},
		{
			Name:        "grep",
			Description: "Search file contents with ripgrep.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"pattern":{"type":"string"},` +
					`"path":{"type":"string"},"include":{"type":"string"}},` +
					`"required":["pattern"]}`,
			),
		},
		{
			Name:        "bash",
			Description: "Run a shell command inside Hex's OS sandbox.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"command":{"type":"string"},` +
					`"timeout_ms":{"type":"integer"}},"required":["command"]}`,
			),
		},
		{
			Name:        "todo",
			Description: "Replace the current structured task list.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"items":{"type":"array","items":` +
					`{"type":"object","properties":{"id":{"type":"string"},` +
					`"content":{"type":"string"},"status":{"type":"string"}},` +
					`"required":["content","status"]}}},"required":["items"]}`,
			),
		},
	}
}

func (reg *Registry) Execute(ctx context.Context, call provider.ToolCall) engine.ToolExecution {
	switch call.Name {
	case "read":
		return reg.execRead(call.Arguments)
	case "write":
		return reg.execWrite(call.Arguments)
	case "edit":
		return reg.execEdit(call.Arguments)
	case "glob":
		return reg.execGlob(call.Arguments)
	case "grep":
		return reg.execGrep(ctx, call.Arguments)
	case "bash":
		return reg.execBash(ctx, call.Arguments)
	case "todo":
		return reg.execTodo(call.Arguments)
	default:
		return toolError(call.Name, fmt.Errorf("unknown tool %q", call.Name))
	}
}

func (reg *Registry) execTodo(raw_args string) engine.ToolExecution {
	var args struct {
		Items []TodoItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("todo", err)
	}
	cleaned := make([]TodoItem, 0, len(args.Items))
	for idx, item := range args.Items {
		content := strings.TrimSpace(item.Content)
		if content == "" {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = fmt.Sprintf("task-%d", idx+1)
		}
		status := strings.TrimSpace(item.Status)
		if status == "" {
			status = "pending"
		}
		cleaned = append(cleaned, TodoItem{ID: id, Content: content, Status: status})
	}
	reg.mu.Lock()
	reg.todos = cleaned
	reg.mu.Unlock()

	return engine.ToolExecution{
		Output:  fmt.Sprintf("updated %d todo items", len(cleaned)),
		Summary: fmt.Sprintf("todo (%d items)", len(cleaned)),
	}
}

func toolError(summary string, err error) engine.ToolExecution {
	return engine.ToolExecution{
		Output:  "error: " + err.Error(),
		Summary: summary,
		IsError: true,
	}
}
