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
	tool_rounds_default    uint32 = 128
	// context_tokens_max is the hard ceiling the engine guard clamps to and
	// compaction fires at.
	context_tokens_max uint64 = 256_000
	// ContextWarnTokens is where a context readout turns yellow: past it an
	// agent is close enough to the ceiling that the user should see it, while
	// still well short of silent compaction.
	ContextWarnTokens     uint64 = 128_000
	subscriber_buffer_cap uint32 = 64
)

// Limits are the per-agent turn budgets, shared by the orchestrator and every
// delegated subagent so no agent is given a smaller allowance than another.
type Limits struct {
	ToolRoundsMax    uint32
	ContextTokensMax uint64
}

// WithDefaults fills any zero budget from the built-in defaults, so a caller
// that configures only one budget still gets a bounded value for the other.
func (limits Limits) WithDefaults() Limits {
	if limits.ToolRoundsMax == 0 {
		limits.ToolRoundsMax = tool_rounds_default
	}
	if limits.ContextTokensMax == 0 {
		limits.ContextTokensMax = context_tokens_max
	}
	return limits
}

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
	// ContextTokens is the subagent's own context-window usage, streamed live
	// while it runs and kept for the finished block so the title can show it.
	ContextTokens uint64 `json:"context_tokens,omitempty"`
	// Handoff marks a verify entry that closes an over-budget block: the block
	// is complete and handed back, not broken, so the transcript can style it
	// as a handoff instead of as a defect report.
	Handoff bool `json:"handoff,omitempty"`
	// AddedLines and AddedLinesMax are the added-line count and the budget it
	// was measured against, kept on a handoff entry so the transcript header
	// can say "412 of 300 lines" long after the live verify report is gone.
	AddedLines    uint32 `json:"added_lines,omitempty"`
	AddedLinesMax uint32 `json:"added_lines_max,omitempty"`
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
	// ContextTokens mirrors the running subagent's context usage for its title.
	ContextTokens uint64 `json:"context_tokens,omitempty"`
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

// frame_ring_cap_default bounds the retained TUI frame window so frame history
// cannot grow with session length or terminal size.
const frame_ring_cap_default uint32 = 24

// frame_rows_max bounds the rows and per-row width measurements copied into a
// single frame record, so a pathological render cannot grow the ring unbounded.
const frame_rows_max uint32 = 256

// input_queue_max caps queued synthetic inputs. A caller that floods the socket
// gets a rejected command instead of an unbounded backlog the TUI would replay
// long after the harness stopped driving it.
const input_queue_max uint32 = 256

// FrameRecord is one rendered screen captured for debugging over the JSON API.
// Rows are plain text (ANSI stripped) and RowVisibleWidths holds the terminal
// columns each row actually occupies, so an LLM can catch width jank, clipped
// rows, and unstable rects without vision.
type FrameRecord struct {
	Sequence         uint64       `json:"sequence"`
	Time             time.Time    `json:"time"`
	Width            uint32       `json:"width"`
	Height           uint32       `json:"height"`
	Rects            []LayoutRect `json:"rects"`
	Rows             []string     `json:"rows"`
	RowVisibleWidths []uint32     `json:"row_visible_widths"`
	CursorRow        uint32       `json:"cursor_row"`
	CursorCol        uint32       `json:"cursor_col"`
	CursorVisible    bool         `json:"cursor_visible"`
	Streaming        bool         `json:"streaming"`
	ActiveModal      string       `json:"active_modal,omitempty"`
}

type StateSnapshot struct {
	Session Session `json:"session"`
	// TranscriptRev identifies the transcript this snapshot carries: it moves
	// whenever the entries could render differently, so a renderer holding the
	// rows for the revision it last saw can skip comparing entries one by one.
	TranscriptRev uint64         `json:"-"`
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
	// Key, Text, Width and Height drive a live TUI from the outside: send_key
	// replays one named key, type_text types a literal string, and resize
	// changes the geometry the next frame is laid out for.
	Key    string `json:"key,omitempty"`
	Text   string `json:"text,omitempty"`
	Width  uint32 `json:"width,omitempty"`
	Height uint32 `json:"height,omitempty"`
	// Step is the direction a cycle_profile command moves in: +1 for the next
	// profile, -1 for the previous one. Zero means "next".
	Step int `json:"step,omitempty"`
}

// InputKind names one synthetic TUI input event queued over the JSON API.
type InputKind string

const (
	InputKey    InputKind = "key"
	InputResize InputKind = "resize"
)

// InputEvent is one piece of TUI input submitted through POST /command. The
// engine only queues it; the TUI render loop drains the queue on its own
// goroutine, so a remote caller never touches app state directly.
type InputEvent struct {
	Kind   InputKind `json:"kind"`
	Key    string    `json:"key,omitempty"`
	Text   string    `json:"text,omitempty"`
	Width  uint32    `json:"width,omitempty"`
	Height uint32    `json:"height,omitempty"`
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

// ToolCallSummarizer is implemented by executors that can name a call from its
// arguments alone, so the transcript can show what a running tool is doing
// instead of just its name.
type ToolCallSummarizer interface {
	CallSummary(call provider.ToolCall) string
}

type VerifierFunc func(ctx context.Context, work_dir string) (verify.Report, error)

// PassVerifierFunc runs the end-of-pass checks (the project's own test suite)
// once a turn's work is finished. It is separate from VerifierFunc because the
// two run on different schedules: the verifier is asked after every edit round,
// the pass verifier once when the agent is done.
type PassVerifierFunc func(ctx context.Context, work_dir string) verify.Report

type Update struct {
	Kind  string        `json:"kind"`
	State StateSnapshot `json:"state"`
}
