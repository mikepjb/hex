package provider

import (
	"context"
	"encoding/json"
	"strings"
)

const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Thinking   string     `json:"thinking,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Usage struct {
	CacheReadTokens *uint64 `json:"cache_read_tokens,omitempty"`
	CacheMissTokens *uint64 `json:"cache_miss_tokens,omitempty"`
	InputTokens     uint64  `json:"input_tokens"`
	OutputTokens    uint64  `json:"output_tokens"`
	TotalTokens     uint64  `json:"total_tokens"`
	CostUSD         float64 `json:"cost_usd"`
}

type EventKind string

const (
	EventTextDelta     EventKind = "text_delta"
	EventThinkingDelta EventKind = "thinking_delta"
	EventToolCall      EventKind = "tool_call"
	EventUsage         EventKind = "usage"
	EventDone          EventKind = "done"
	EventError         EventKind = "error"
)

type Event struct {
	Kind     EventKind `json:"kind"`
	Text     string    `json:"text,omitempty"`
	ToolCall *ToolCall `json:"tool_call,omitempty"`
	Usage    *Usage    `json:"usage,omitempty"`
	Error    string    `json:"error,omitempty"`
}

// CredentialSource hands out the bearer token for one provider request.
// rejected is the bearer the caller found refused; "" means "just resolve the
// current one". Passing the refused token lets the source tell a genuinely
// stale bearer from one another request has already refreshed.
type CredentialSource interface {
	Token(ctx context.Context, rejected string) string
}

// StaticCredential wraps a plain API key as a CredentialSource.
func StaticCredential(token string) CredentialSource {
	return staticCredential(strings.TrimSpace(token))
}

type staticCredential string

func (token staticCredential) Token(context.Context, string) string { return string(token) }

type Request struct {
	SessionID       string
	Model           string
	SystemPrompt    string
	Messages        []Message
	Tools           []ToolSpec
	MaxOutputTokens uint32
	// ReasoningEffort is the resolved value for this request; "" omits the
	// reasoning_effort field from the wire payload entirely.
	ReasoningEffort string
}

type Result struct {
	Content   string
	Thinking  string
	ToolCalls []ToolCall
	Usage     Usage
}

type Client interface {
	Stream(ctx context.Context, req Request, on_event func(Event)) (Result, error)
	ListModels(ctx context.Context) ([]string, error)
}

func emitEvent(on_event func(Event), event Event) {
	if on_event != nil {
		on_event(event)
	}
}
