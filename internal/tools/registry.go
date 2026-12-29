package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/sandbox"
	"hex/internal/schedule"
	"hex/internal/verify"
)

const (
	read_bytes_max      int64  = 512 << 10
	read_lines_default  uint32 = 200
	read_lines_max      uint32 = 2000
	write_bytes_max     int64  = 1 << 20
	glob_results_max    uint32 = 200
	grep_output_max     int64  = 64 << 10
	bash_output_max     int64  = 256 << 10
	bash_timeout_ms_def uint32 = 30_000
	bash_timeout_ms_max uint32 = 120_000
	// bash_preview_bytes_max caps the streaming tail kept for the live echo, so
	// a chatty command cannot grow the snapshot the TUI copies every frame.
	bash_preview_bytes_max int = 4 << 10
	// bash_preview_interval is the shortest gap between two live echoes. Every
	// echo copies the whole engine snapshot, so sampling at write rate would
	// spend the CPU that a cheap live view is meant to save.
	bash_preview_interval time.Duration = 100 * time.Millisecond
)

type Registry struct {
	policy       sandbox.Policy
	hex_exe      string
	mu           sync.RWMutex
	todos        []engine.TodoItem
	on_todos     func([]engine.TodoItem)
	subagent_run SubagentRunner
	// agent_limits are the budgets every agent runs under: the orchestrator is
	// built with them and each delegated subagent inherits them, so one config
	// sets the ceiling for all agents instead of per-agent hardcoded values.
	agent_limits engine.Limits
	subagent_on  func(string, string, string, string)
	child_on     func(string, engine.Entry)
	// subagent_usage reports a running subagent's context-window usage against
	// its delegate call id, so the parent transcript can show it live.
	subagent_usage func(call_id string, tokens uint64)
	// tool_output streams a running tool's output to the transcript, when the
	// owner of the registry (the engine) asked for it.
	tool_output func(call_id string, output string)
	schedules   *schedule.Store
	verifier    VerifyFunc
	// mcp holds the remote MCP servers whose tools this registry exposes. Nil
	// until one is configured, so the tools stay opt-in by definition.
	mcp       *mcpTools
	verify_mu *sync.Mutex
	// edit_diagnostics_on reports whether write/edit run the per-file rule
	// checks inline, so rule violations surface on the edit that caused them.
	edit_diagnostics_on bool
}

func NewRegistry(work_dir string, hex_exe string) (*Registry, error) {
	policy, err := sandbox.DefaultPolicy(work_dir)
	if err != nil {
		return nil, err
	}
	return &Registry{
		policy:              policy,
		hex_exe:             hex_exe,
		edit_diagnostics_on: true,
	}, nil
}

func (reg *Registry) SetTodoCallback(callback func([]engine.TodoItem)) {
	reg.mu.Lock()
	reg.on_todos = callback
	reg.mu.Unlock()
}

func (reg *Registry) SetSubagentRunner(runner SubagentRunner) {
	reg.mu.Lock()
	reg.subagent_run = runner
	reg.mu.Unlock()
}

// SetAgentLimits sets the budgets every agent runs under: the orchestrator
// engine is built with the same values, and each delegated subagent inherits
// them, so one config bounds all agents.
func (reg *Registry) SetAgentLimits(limits engine.Limits) {
	reg.mu.Lock()
	reg.agent_limits = limits
	reg.mu.Unlock()
}

// SetToolOutput enables live output for running tools: every chunk a tool
// streams is handed to on_output along with the call id, so the transcript can
// show what a long command is printing while it runs. A nil callback turns it
// off again.
func (reg *Registry) SetToolOutput(on_output func(call_id string, output string)) {
	reg.mu.Lock()
	reg.tool_output = on_output
	reg.mu.Unlock()
}

// attachLiveOutput routes a running tool's output to the registered callback.
// The buffer keeps only the tail (bash_preview_bytes_max) because a live echo
// shows the newest lines, not the whole stream.
func (reg *Registry) attachLiveOutput(buf *cappedBuffer, call_id string) {
	reg.mu.RLock()
	callback := reg.tool_output
	reg.mu.RUnlock()
	if callback == nil {
		return
	}
	buf.preview_limit = bash_preview_bytes_max
	buf.on_output = func(preview string) {
		callback(call_id, preview)
	}
}

func (reg *Registry) SetSubagentCallbacks(
	on_start func(call_id string, label string, access string, task string),
	on_child func(call_id string, entry engine.Entry),
	on_usage func(call_id string, tokens uint64),
) {
	reg.mu.Lock()
	reg.subagent_on = on_start
	reg.child_on = on_child
	reg.subagent_usage = on_usage
	reg.mu.Unlock()
}

func (reg *Registry) emitSubagentStart(call_id, label, access, task string) {
	reg.mu.RLock()
	callback := reg.subagent_on
	reg.mu.RUnlock()
	if callback != nil {
		callback(call_id, label, access, task)
	}
}

func (reg *Registry) emitSubagentChild(call_id string, entry engine.Entry) {
	reg.mu.RLock()
	callback := reg.child_on
	reg.mu.RUnlock()
	if callback != nil {
		callback(call_id, entry)
	}
}

// emitSubagentUsage forwards a running subagent's context usage to the engine.
func (reg *Registry) emitSubagentUsage(call_id string, tokens uint64) {
	reg.mu.RLock()
	callback := reg.subagent_usage
	reg.mu.RUnlock()
	if callback != nil {
		callback(call_id, tokens)
	}
}

// SetVerifier enables the `verify` chat tool so the model can run Hex's
// verification checks mid-turn instead of waiting for the post-turn pass.
func (reg *Registry) SetVerifier(verifier VerifyFunc) {
	reg.mu.Lock()
	reg.verifier = verifier
	reg.mu.Unlock()
}

// verifyMutex returns the mutex guarding verify runs. Subagents share one
// registry, so two concurrent verifications would otherwise shell out to git
// against the same working tree at once.
func (reg *Registry) verifyMutex() *sync.Mutex {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.verify_mu == nil {
		reg.verify_mu = &sync.Mutex{}
	}
	return reg.verify_mu
}

// runVerifier serialises verification runs so two subagents cannot shell out to
// git against the same working tree at once.
func (reg *Registry) runVerifier(
	ctx context.Context,
	work_dir string,
) (verify.Report, error) {
	mutex := reg.verifyMutex()
	mutex.Lock()
	defer mutex.Unlock()
	reg.mu.RLock()
	verifier := reg.verifier
	reg.mu.RUnlock()
	if verifier == nil {
		return verify.Report{}, errors.New("verifier is not configured")
	}
	return verifier(ctx, work_dir)
}

func (reg *Registry) SetScheduleStore(store *schedule.Store) {
	reg.mu.Lock()
	reg.schedules = store
	reg.mu.Unlock()
}

func (reg *Registry) scheduleStore() *schedule.Store {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.schedules
}

func (reg *Registry) Todos() []engine.TodoItem {
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return slices.Clone(reg.todos)
}

func (reg *Registry) Specs() []provider.ToolSpec {
	specs := coreToolSpecs()
	reg.mu.RLock()
	has_subagent := reg.subagent_run != nil
	has_verifier := reg.verifier != nil
	has_schedules := reg.schedules != nil
	reg.mu.RUnlock()
	if has_subagent {
		specs = append(specs, delegateSubagentSpec())
	}
	if has_verifier {
		specs = append(specs, verifyToolSpec())
	}
	if has_schedules {
		specs = append(specs, scheduleToolSpecs()...)
	}
	reg.mu.RLock()
	mcp_servers := reg.mcp
	reg.mu.RUnlock()
	if mcp_servers != nil {
		specs = append(specs, mcp_servers.specs(context.Background())...)
	}
	return specs
}

func coreToolSpecs() []provider.ToolSpec {
	return []provider.ToolSpec{
		{
			Name:        "read",
			Description: "Read a file up to 512 KiB. Use zero-based offset and limit for numbered lines, or zero-based byte_offset and byte_limit for long lines (default/max 8192 bytes, rounded forward to UTF-8 boundaries).",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"path":{"type":"string"},` +
					`"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":0},` +
					`"byte_offset":{"type":"integer","minimum":0},"byte_limit":{"type":"integer","minimum":0}},` +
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
			Description: todo_tool_description,
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"items":{"type":"array","items":` +
					`{"type":"object","properties":{"id":{"type":"string"},` +
					`"content":{"type":"string"},"status":{"type":"string",` +
					`"enum":["pending","in_progress","completed","cancelled"]}},` +
					`"required":["content","status"]}}},"required":["items"]}`,
			),
		},
	}
}

const todo_tool_description = `Create or replace the session task list shown to the user in the UI.

Send the full list on every call, and only when the list changes. Mark an item
in_progress when you start it and completed when it is done; keep exactly one
in_progress until all are complete. Use cancelled for dropped items.`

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
		return reg.execBash(ctx, call)
	case "todo":
		return reg.execTodo(call.Arguments)
	case "verify":
		return reg.execVerify(ctx)
	case "delegate_subagent":
		return reg.execDelegateSubagent(ctx, call)
	case "schedule_create":
		return reg.execScheduleCreate(call.Arguments)
	case "schedule_list":
		return reg.execScheduleList()
	case "schedule_delete":
		return reg.execScheduleDelete(call.Arguments)
	default:
		if strings.HasPrefix(call.Name, mcp_tool_prefix+mcp_tool_delimiter) {
			return reg.execMCPTool(ctx, call)
		}
		return toolError(call.Name, fmt.Errorf("unknown tool %q", call.Name))
	}
}

func (reg *Registry) execTodo(raw_args string) engine.ToolExecution {
	var args struct {
		Items []engine.TodoItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("todo", err)
	}
	cleaned := make([]engine.TodoItem, 0, len(args.Items))
	for idx, item := range args.Items {
		content := strings.TrimSpace(item.Content)
		if content == "" {
			continue
		}
		status, err := normalizeTodoStatus(item.Status)
		if err != nil {
			return toolError("todo", err)
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = fmt.Sprintf("task-%d", idx+1)
		}
		cleaned = append(cleaned, engine.TodoItem{ID: id, Content: content, Status: status})
	}
	reg.mu.Lock()
	reg.todos = cleaned
	callback := reg.on_todos
	reg.mu.Unlock()
	if callback != nil {
		callback(cleaned)
	}

	summary := todoCountsText(cleaned)
	return engine.ToolExecution{
		Output:  summary + ". Continue using the todo tool to track progress.",
		Summary: fmt.Sprintf("todo (%d items)", len(cleaned)),
	}
}

// normalizeTodoStatus maps the model's status words onto the four supported
// states so a stray "done" or "" never reaches the UI as an unknown status.
func normalizeTodoStatus(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "pending", "todo":
		return "pending", nil
	case "in_progress", "in-progress", "active", "doing":
		return "in_progress", nil
	case "completed", "complete", "done":
		return "completed", nil
	case "cancelled", "canceled", "skipped":
		return "cancelled", nil
	default:
		return "", fmt.Errorf("invalid todo status %q", raw)
	}
}

// todoCountsText reports the list state so the model can see progress without
// the harness echoing the whole list back into the transcript.
func todoCountsText(items []engine.TodoItem) string {
	counts := map[string]uint32{}
	var active []string
	for _, item := range items {
		counts[item.Status]++
		if item.Status == "in_progress" {
			active = append(active, fmt.Sprintf("%q", item.Content))
		}
	}
	parts := []string{fmt.Sprintf("%d/%d completed", counts["completed"], len(items))}
	if counts["in_progress"] > 0 {
		parts = append(parts, fmt.Sprintf("%d in progress: %s",
			counts["in_progress"], strings.Join(active, ", ")))
	}
	for _, status := range []string{"pending", "cancelled"} {
		if counts[status] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[status], status))
		}
	}
	return strings.Join(parts, ", ")
}

func toolError(summary string, err error) engine.ToolExecution {
	return engine.ToolExecution{
		Output:  "error: " + err.Error(),
		Summary: summary,
		IsError: true,
	}
}
