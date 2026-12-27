package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

type OpenAICompatClient struct {
	base_url        string
	api_key         string
	creds           CredentialSource
	http_client     *http.Client
	policy          retryPolicy
	promptCacheKey  bool
	reasoningEffort string
}

func NewOpenAICompatClient(
	base_url string,
	api_key string,
	http_client *http.Client,
) (*OpenAICompatClient, error) {
	normalized, err := NormalizeBaseURL(base_url)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(api_key)
	return &OpenAICompatClient{
		base_url:    normalized,
		api_key:     trimmed,
		creds:       StaticCredential(trimmed),
		http_client: http_client,
		policy:      defaultRetryPolicy(),
	}, nil
}

func (client *OpenAICompatClient) ListModels(ctx context.Context) ([]string, error) {
	return listOpenAIModels(ctx, client.http_client, client.base_url, client.creds, client.policy)
}

func (client *OpenAICompatClient) Stream(
	ctx context.Context,
	req Request,
	on_event func(Event),
) (Result, error) {
	req.ReasoningEffort = ResolveReasoningEffort(
		client.reasoningEffort, req.ReasoningEffort, req.Model,
	)
	payload, err := encodeCompatRequest(req, sessionPromptCacheKey(client.promptCacheKey, req.SessionID))
	if err != nil {
		return Result{}, err
	}
	endpoint := client.base_url + "/chat/completions"
	resp, err := doWithRetryAndAuth(ctx, client.http_client, func() (*http.Request, error) {
		http_req, req_err := http.NewRequestWithContext(
			ctx,
			http.MethodPost,
			endpoint,
			bytes.NewReader(payload),
		)
		if req_err != nil {
			return nil, req_err
		}
		http_req.Header.Set("Content-Type", "application/json")
		http_req.Header.Set("Accept", "text/event-stream")
		if token := client.creds.Token(ctx, false); token != "" {
			http_req.Header.Set("Authorization", "Bearer "+token)
		}
		return http_req, nil
	}, client.policy, client.creds)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	state := newCompatStreamState(req.Model, on_event)
	if err := readSSEEvents(resp.Body, stream_total_bytes_max, state.handleChunk); err != nil {
		emitEvent(on_event, Event{Kind: EventError, Error: err.Error()})
		return Result{}, err
	}
	return state.finalize()
}

type compatMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCalls  []compatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type compatToolCall struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Function compatToolFunc `json:"function"`
}

type compatToolFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type compatToolDef struct {
	Type     string         `json:"type"`
	Function compatToolSpec `json:"function"`
}

type compatToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type compatStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

type compatRequest struct {
	PromptCacheKey  string            `json:"prompt_cache_key,omitempty"`
	Model           string            `json:"model"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	Messages        []compatMessage   `json:"messages"`
	Tools           []compatToolDef   `json:"tools,omitempty"`
	MaxTokens       uint32            `json:"max_tokens,omitempty"`
	Stream          bool              `json:"stream"`
	StreamOptions   *compatStreamOpts `json:"stream_options,omitempty"`
}

func encodeCompatRequest(req Request, cacheKey string) ([]byte, error) {
	if strings.TrimSpace(req.Model) == "" {
		return nil, errors.New("provider request missing model")
	}
	messages := make([]compatMessage, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.SystemPrompt) != "" {
		messages = append(messages, compatMessage{
			Role:    RoleSystem,
			Content: req.SystemPrompt,
		})
	}
	for _, msg := range req.Messages {
		converted := compatMessage{
			Role:       msg.Role,
			Content:    msg.Content,
			ToolCallID: msg.ToolCallID,
		}
		for _, call := range msg.ToolCalls {
			converted.ToolCalls = append(converted.ToolCalls, compatToolCall{
				ID:   call.ID,
				Type: "function",
				Function: compatToolFunc{
					Name:      call.Name,
					Arguments: call.Arguments,
				},
			})
		}
		messages = append(messages, converted)
	}
	tools := make([]compatToolDef, 0, len(req.Tools))
	for _, spec := range req.Tools {
		tools = append(tools, compatToolDef{
			Type:     "function",
			Function: compatToolSpec(spec),
		})
	}
	body := compatRequest{
		PromptCacheKey:  cacheKey,
		Model:           req.Model,
		ReasoningEffort: req.ReasoningEffort,
		Messages:        messages,
		Tools:           tools,
		MaxTokens:       req.MaxOutputTokens,
		Stream:          true,
		StreamOptions:   &compatStreamOpts{IncludeUsage: true},
	}
	return json.Marshal(body)
}

type partialCall struct {
	id        string
	name      string
	arguments strings.Builder
}

type compatStreamState struct {
	model    string
	on_event func(Event)
	content  strings.Builder
	thinking strings.Builder
	partials map[int]*partialCall
	order    []int
	usage    Usage
}

func newCompatStreamState(model string, on_event func(Event)) *compatStreamState {
	return &compatStreamState{
		model:    model,
		on_event: on_event,
		partials: make(map[int]*partialCall),
	}
}

type compatChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *compatWireUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type compatWireUsage struct {
	PromptTokens          *uint64            `json:"prompt_tokens"`
	CompletionTokens      uint64             `json:"completion_tokens"`
	TotalTokens           uint64             `json:"total_tokens"`
	PromptTokensDetails   cachedTokenDetails `json:"prompt_tokens_details"`
	PromptCacheHitTokens  *uint64            `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens *uint64            `json:"prompt_cache_miss_tokens"`
}

func (state *compatStreamState) handleChunk(raw string) error {
	var chunk compatChunk
	if err := json.Unmarshal([]byte(raw), &chunk); err != nil {
		return errors.New("invalid chat completions SSE JSON")
	}
	if chunk.Error != nil {
		return errors.New("provider stream returned an error")
	}
	if chunk.Usage != nil {
		state.recordUsage(*chunk.Usage)
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	delta := chunk.Choices[0].Delta
	reasoning := delta.ReasoningContent
	if reasoning == "" {
		reasoning = delta.Reasoning
	}
	if reasoning != "" {
		state.thinking.WriteString(reasoning)
		emitEvent(state.on_event, Event{Kind: EventThinkingDelta, Text: reasoning})
	}
	if delta.Content != "" {
		state.content.WriteString(delta.Content)
		emitEvent(state.on_event, Event{Kind: EventTextDelta, Text: delta.Content})
	}
	for _, frag := range delta.ToolCalls {
		idx := 0
		if frag.Index != nil {
			idx = *frag.Index
		}
		if err := state.appendToolDelta(
			idx,
			frag.ID,
			frag.Function.Name,
			frag.Function.Arguments,
		); err != nil {
			return err
		}
	}
	return nil
}

func (state *compatStreamState) recordUsage(wire compatWireUsage) {
	input, total := tokenCount(wire.PromptTokens), wire.TotalTokens
	if total == 0 {
		total = input + wire.CompletionTokens
	}
	read := wire.PromptTokensDetails.CachedTokens
	if read == nil {
		read = wire.PromptCacheHitTokens
	}
	usage := Usage{
		InputTokens:     input,
		OutputTokens:    wire.CompletionTokens,
		TotalTokens:     total,
		CacheReadTokens: read,
		CacheMissTokens: cacheMissTokens(wire.PromptTokens, read, wire.PromptCacheMissTokens),
	}
	usage.CostUSD = CalculateCost(state.model, usage)
	state.usage = usage
	emitEvent(state.on_event, Event{Kind: EventUsage, Usage: &usage})
}

func (state *compatStreamState) appendToolDelta(
	idx int,
	id string,
	name string,
	args string,
) error {
	partial, exists := state.partials[idx]
	if !exists {
		if uint32(len(state.partials)) >= tool_calls_max {
			return errors.New("too many tool calls in response")
		}
		partial = &partialCall{}
		state.partials[idx] = partial
		state.order = append(state.order, idx)
	}
	if id != "" {
		partial.id = id
	}
	if name != "" {
		partial.name = name
	}
	if args != "" {
		if uint32(partial.arguments.Len()+len(args)) > tool_call_args_bytes_max {
			return errors.New("tool call arguments exceed size limit")
		}
		partial.arguments.WriteString(args)
	}
	return nil
}

func (state *compatStreamState) finalize() (Result, error) {
	result := Result{
		Content:  state.content.String(),
		Thinking: state.thinking.String(),
		Usage:    state.usage,
	}
	for seq, idx := range state.order {
		partial := state.partials[idx]
		if partial.name == "" {
			return Result{}, errors.New("tool call missing function name")
		}
		call_id := partial.id
		if call_id == "" {
			call_id = fmt.Sprintf("call_%d", seq)
		}
		call := ToolCall{
			ID:        call_id,
			Name:      partial.name,
			Arguments: partial.arguments.String(),
		}
		result.ToolCalls = append(result.ToolCalls, call)
		emitEvent(state.on_event, Event{Kind: EventToolCall, ToolCall: &call})
	}
	if strings.TrimSpace(result.Content) == "" && len(result.ToolCalls) == 0 {
		return Result{}, errors.New("provider returned empty response")
	}
	emitEvent(state.on_event, Event{Kind: EventDone})
	return result, nil
}
