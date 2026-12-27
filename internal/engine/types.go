package engine

import (
	"context"
	"time"

	"hex/internal/provider"
	"hex/internal/verify"
)

const (
	session_file_bytes_max int64  = 16 << 20
	verify_rounds_max      uint32 = 3
	tool_rounds_default    uint32 = 64
	context_tokens_max     uint64 = 150_000
	subscriber_buffer_cap  uint32 = 64
)

type EntryKind string

const (
	EntryUser      EntryKind = "user"
	EntryAssistant EntryKind = "assistant"
	EntryTool      EntryKind = "tool"
	EntryVerify    EntryKind = "verify"
	EntrySubagent  EntryKind = "subagent"
)

type Entry struct {
	Kind       EntryKind           `json:"kind"`
	Content    string              `json:"content,omitempty"`
	Thinking   string              `json:"thinking,omitempty"`
	ToolCalls  []provider.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string              `json:"tool_call_id,omitempty"`
	ToolName   string              `json:"tool_name,omitempty"`
	Summary    string              `json:"summary,omitempty"`
	Diff       string              `json:"diff,omitempty"`
	IsError    bool                `json:"is_error,omitempty"`
	Label      string              `json:"label,omitempty"`
	Access     string              `json:"access,omitempty"`
	Task       string              `json:"task,omitempty"`
	Model      string              `json:"model,omitempty"`
	Running    bool                `json:"running,omitempty"`
	Children   []Entry             `json:"children,omitempty"`
	Timestamp  time.Time           `json:"timestamp"`
	// Handoff marks a verify entry that closes an over-budget block: the block
	// is complete and handed back, not broken, so the transcript can style it
	// as a handoff instead of as a defect report.
	Handoff bool `json:"handoff,omitempty"`
}

type SessionUsage struct {
	ContextTokens uint64 `json:"context_tokens"`
	ContextWindow uint64 `json:"context_window"`
	// AnchorTokens is the prompt-side token count the provider reported for the
	// last request, and AnchorEntries is how many transcript entries that
	// request replayed. ContextTokens is derived from this pair (see
	// contextTokensLocked), which keeps the request guard and the status bar on
	// one number that cannot fall as the transcript grows.
	AnchorTokens      uint64  `json:"anchor_tokens,omitempty"`
	AnchorEntries     int     `json:"anchor_entries,omitempty"`
	TotalInputTokens  uint64  `json:"total_input_tokens"`
	TotalOutputTokens uint64  `json:"total_output_tokens"`
	CostUSD           float64 `json:"cost_usd"`
	CacheReadTokens   uint64  `json:"cache_read_tokens,omitempty"`
	CacheMissTokens   uint64  `json:"cache_miss_tokens,omitempty"`
	CacheUsageRounds  uint64  `json:"cache_usage_rounds,omitempty"`
}

type TodoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

type Session struct {
	ID          string       `json:"id"`
	Title       string       `json:"title"`
	Profile     string       `json:"profile,omitempty"`
	Provider    string       `json:"provider"`
	Model       string       `json:"model"`
	WorkDir     string       `json:"work_dir"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	Entries     []Entry      `json:"entries"`
	ReplayStart uint64       `json:"replay_start,omitempty"`
	Checkpoint  string       `json:"checkpoint,omitempty"`
	Todos       []TodoItem   `json:"todos,omitempty"`
	Usage       SessionUsage `json:"usage"`
}

type SessionMeta struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	UpdatedAt time.Time `json:"updated_at"`
	Entries   uint32    `json:"entries"`
}

type ToolStatus string

const (
	ToolRunning ToolStatus = "running"
	ToolDone    ToolStatus = "done"
	ToolFailed  ToolStatus = "failed"
)

type ToolActivity struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Summary  string     `json:"summary"`
	Preview  string     `json:"preview,omitempty"`
	Diff     string     `json:"diff,omitempty"`
	Label    string     `json:"label,omitempty"`
	Access   string     `json:"access,omitempty"`
	Task     string     `json:"task,omitempty"`
	Model    string     `json:"model,omitempty"`
	Children []Entry    `json:"children,omitempty"`
	Status   ToolStatus `json:"status"`
}

type LayoutRect struct {
	Name   string `json:"name"`
	X      uint32 `json:"x"`
	Y      uint32 `json:"y"`
	Width  uint32 `json:"width"`
	Height uint32 `json:"height"`
}

type LayoutFrame struct {
	Sequence uint64       `json:"sequence"`
	Width    uint32       `json:"width"`
	Height   uint32       `json:"height"`
	Rects    []LayoutRect `json:"rects"`
}

type StateSnapshot struct {
	Session       Session        `json:"session"`
	Streaming     bool           `json:"streaming"`
	QueuedPrompts []string       `json:"queued_prompts,omitempty"`
	LiveThinking  string         `json:"live_thinking,omitempty"`
	LiveContent   string         `json:"live_content,omitempty"`
	ActiveTools   []ToolActivity `json:"active_tools,omitempty"`
	ActiveModal   string         `json:"active_modal,omitempty"`
	SidebarOpen   bool           `json:"sidebar_open"`
	LastError     string         `json:"last_error,omitempty"`
	LastVerify    *verify.Report `json:"last_verify,omitempty"`
	Layout        *LayoutFrame   `json:"layout,omitempty"`
}

type Command struct {
	Action    string       `json:"action"`
	Prompt    string       `json:"prompt,omitempty"`
	SessionID string       `json:"session_id,omitempty"`
	Modal     string       `json:"modal,omitempty"`
	Provider  string       `json:"provider,omitempty"`
	Model     string       `json:"model,omitempty"`
	TodoID    string       `json:"todo_id,omitempty"`
	Layout    *LayoutFrame `json:"layout,omitempty"`
}

type CommandResult struct {
	OK       bool           `json:"ok"`
	Message  string         `json:"message,omitempty"`
	Sessions []SessionMeta  `json:"sessions,omitempty"`
	State    *StateSnapshot `json:"state,omitempty"`
}

type ToolExecution struct {
	Output     string
	Summary    string
	Diff       string
	Mutated    bool
	IsError    bool
	UsageDelta *provider.Usage
}

type ToolExecutor interface {
	Specs() []provider.ToolSpec
	Execute(ctx context.Context, call provider.ToolCall) ToolExecution
}

type VerifierFunc func(ctx context.Context, work_dir string) (verify.Report, error)

type Update struct {
	Kind  string        `json:"kind"`
	State StateSnapshot `json:"state"`
}
