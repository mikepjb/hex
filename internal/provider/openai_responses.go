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

type OpenAIResponsesClient struct {
	base_url        string
	api_key         string
	creds           CredentialSource
	http_client     *http.Client
	policy          retryPolicy
	promptCacheKey  bool
	reasoningEffort string
}

func NewOpenAIResponsesClient(
	base_url string,
	api_key string,
	http_client *http.Client,
) (*OpenAIResponsesClient, error) {
	normalized, err := NormalizeBaseURL(base_url)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(api_key)
	return &OpenAIResponsesClient{
		base_url:    normalized,
		api_key:     trimmed,
		creds:       StaticCredential(trimmed),
		http_client: http_client,
		policy:      defaultRetryPolicy(),
	}, nil
}

func (client *OpenAIResponsesClient) ListModels(ctx context.Context) ([]string, error) {
	return listOpenAIModels(ctx, client.http_client, client.base_url, client.creds, client.policy)
}

func (client *OpenAIResponsesClient) Stream(
	ctx context.Context,
	req Request,
	on_event func(Event),
) (Result, error) {
	req.ReasoningEffort = ResolveReasoningEffort(
		client.reasoningEffort, req.ReasoningEffort, req.Model,
	)
	payload, err := encodeResponsesRequest(req, sessionPromptCacheKey(client.promptCacheKey, req.SessionID))
	if err != nil {
		return Result{}, err
	}
	endpoint := client.base_url + "/responses"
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

	state := newResponsesStreamState(req.Model, on_event)
	if err := readSSEEvents(resp.Body, stream_total_bytes_max, state.handleEvent); err != nil {
		emitEvent(on_event, Event{Kind: EventError, Error: err.Error()})
		return Result{}, err
	}
	return state.finalize()
}

type responsesInputItem struct {
	Role      string `json:"role,omitempty"`
	Content   string `json:"content,omitempty"`
	Type      string `json:"type,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Output    string `json:"output,omitempty"`
}

type responsesToolDef struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type responsesRequest struct {
	PromptCacheKey  string               `json:"prompt_cache_key,omitempty"`
	Model           string               `json:"model"`
	Reasoning       *responsesReasoning  `json:"reasoning,omitempty"`
	Input           []responsesInputItem `json:"input"`
	Tools           []responsesToolDef   `json:"tools,omitempty"`
	MaxOutputTokens uint32               `json:"max_output_tokens,omitempty"`
	Store           bool                 `json:"store"`
	Stream          bool                 `json:"stream"`
}

// responsesReasoning carries effort on the Responses API, which nests it under
// `reasoning` rather than taking a flat reasoning_effort field.
type responsesReasoning struct {
	Effort string `json:"effort,omitempty"`
}

func encodeResponsesRequest(req Request, cacheKey string) ([]byte, error) {
	if strings.TrimSpace(req.Model) == "" {
		return nil, errors.New("provider request missing model")
	}
	items := make([]responsesInputItem, 0, len(req.Messages)+1)
	if strings.TrimSpace(req.SystemPrompt) != "" {
		items = append(items, responsesInputItem{Role: "developer", Content: req.SystemPrompt})
	}
	for _, msg := range req.Messages {
		switch msg.Role {
		case RoleSystem:
			items = append(items, responsesInputItem{Role: "developer", Content: msg.Content})
		case RoleUser:
			items = append(items, responsesInputItem{Role: RoleUser, Content: msg.Content})
		case RoleAssistant:
			if msg.Content != "" {
				items = append(items, responsesInputItem{Role: RoleAssistant, Content: msg.Content})
			}
			for _, call := range msg.ToolCalls {
				items = append(items, responsesInputItem{
					Type:      "function_call",
					CallID:    call.ID,
					Name:      call.Name,
					Arguments: call.Arguments,
				})
			}
		case RoleTool:
			items = append(items, responsesInputItem{
				Type:   "function_call_output",
				CallID: msg.ToolCallID,
				Output: msg.Content,
			})
		default:
			return nil, fmt.Errorf("unsupported message role %q", msg.Role)
		}
	}
	tools := make([]responsesToolDef, 0, len(req.Tools))
	for _, spec := range req.Tools {
		tools = append(tools, responsesToolDef{
			Type:        "function",
			Name:        spec.Name,
			Description: spec.Description,
			Parameters:  spec.Parameters,
		})
	}
	body := responsesRequest{
		PromptCacheKey:  cacheKey,
		Model:           req.Model,
		Reasoning:       responsesEffort(req.ReasoningEffort),
		Input:           items,
		Tools:           tools,
		MaxOutputTokens: req.MaxOutputTokens,
		Store:           false,
		Stream:          true,
	}
	return json.Marshal(body)
}

// responsesEffort wraps a resolved effort for the Responses payload, leaving
// the whole reasoning block out when there is nothing to send.
func responsesEffort(effort string) *responsesReasoning {
	if strings.TrimSpace(effort) == "" {
		return nil
	}
	return &responsesReasoning{Effort: effort}
}

type responsesWireItem struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type responsesWireUsage struct {
	InputTokens        *uint64            `json:"input_tokens"`
	InputTokensDetails cachedTokenDetails `json:"input_tokens_details"`
	OutputTokens       uint64             `json:"output_tokens"`
	TotalTokens        uint64             `json:"total_tokens"`
}

type responsesWireEvent struct {
	Type        string             `json:"type"`
	Delta       string             `json:"delta"`
	Arguments   string             `json:"arguments"`
	ItemID      string             `json:"item_id"`
	OutputIndex *int               `json:"output_index"`
	Item        *responsesWireItem `json:"item"`
	Response    struct {
		Output []responsesWireItem `json:"output"`
		Usage  *responsesWireUsage `json:"usage"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"response"`
}

type responsesStreamState struct {
	model    string
	on_event func(Event)
	content  strings.Builder
	thinking strings.Builder
	calls    map[string]*partialCall
	order    []string
	by_index map[int]string
	usage    Usage
}

func newResponsesStreamState(model string, on_event func(Event)) *responsesStreamState {
	return &responsesStreamState{
		model:    model,
		on_event: on_event,
		calls:    make(map[string]*partialCall),
		by_index: make(map[int]string),
	}
}

func (state *responsesStreamState) handleEvent(raw string) error {
	var ev responsesWireEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil || ev.Type == "" {
		return errors.New("invalid responses API SSE event")
	}
	switch ev.Type {
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		state.thinking.WriteString(ev.Delta)
		emitEvent(state.on_event, Event{Kind: EventThinkingDelta, Text: ev.Delta})
	case "response.output_text.delta", "response.refusal.delta":
		state.content.WriteString(ev.Delta)
		emitEvent(state.on_event, Event{Kind: EventTextDelta, Text: ev.Delta})
	case "response.output_item.added", "response.output_item.done":
		return state.handleOutputItem(ev)
	case "response.function_call_arguments.delta":
		return state.handleArgsDelta(ev)
	case "response.function_call_arguments.done":
		return state.handleArgsDone(ev)
	case "response.completed":
		return state.handleCompleted(ev)
	case "response.failed", "error":
		return errors.New("responses API stream failed")
	}
	return nil
}

func (state *responsesStreamState) callFor(key string) (*partialCall, error) {
	if existing, ok := state.calls[key]; ok {
		return existing, nil
	}
	if uint32(len(state.calls)) >= tool_calls_max {
		return nil, errors.New("too many tool calls in response")
	}
	created := &partialCall{}
	state.calls[key] = created
	state.order = append(state.order, key)
	return created, nil
}

func (state *responsesStreamState) handleOutputItem(ev responsesWireEvent) error {
	if ev.Item == nil || ev.Item.Type != "function_call" {
		return nil
	}
	key := responsesItemKey(*ev.Item, ev.OutputIndex)
	if key == "" {
		return nil
	}
	call, err := state.callFor(key)
	if err != nil {
		return err
	}
	if ev.OutputIndex != nil {
		state.by_index[*ev.OutputIndex] = key
	}
	mergeResponsesItem(call, *ev.Item, ev.Type == "response.output_item.done")
	return nil
}

func (state *responsesStreamState) handleArgsDelta(ev responsesWireEvent) error {
	key := ev.ItemID
	if key == "" && ev.OutputIndex != nil {
		key = state.by_index[*ev.OutputIndex]
	}
	if key == "" {
		return nil
	}
	call, err := state.callFor(key)
	if err != nil {
		return err
	}
	if uint32(call.arguments.Len()+len(ev.Delta)) > tool_call_args_bytes_max {
		return errors.New("tool call arguments exceed size limit")
	}
	call.arguments.WriteString(ev.Delta)
	return nil
}

func (state *responsesStreamState) handleArgsDone(ev responsesWireEvent) error {
	key := ev.ItemID
	if key == "" && ev.OutputIndex != nil {
		key = state.by_index[*ev.OutputIndex]
	}
	if key == "" {
		return nil
	}
	value := ev.Arguments
	if value == "" {
		value = ev.Delta
	}
	if call := state.calls[key]; call != nil && value != "" {
		call.arguments.Reset()
		call.arguments.WriteString(value)
	}
	return nil
}

func (state *responsesStreamState) handleCompleted(ev responsesWireEvent) error {
	for _, item := range ev.Response.Output {
		if item.Type != "function_call" {
			continue
		}
		key := responsesItemKey(item, nil)
		if key == "" {
			continue
		}
		call, err := state.callFor(key)
		if err != nil {
			return err
		}
		mergeResponsesItem(call, item, true)
	}
	if ev.Response.Usage != nil {
		u := ev.Response.Usage
		input, total := tokenCount(u.InputTokens), u.TotalTokens
		read := u.InputTokensDetails.CachedTokens
		if total == 0 {
			total = input + u.OutputTokens
		}
		usage := Usage{
			InputTokens:     input,
			CacheReadTokens: read,
			CacheMissTokens: cacheMissTokens(u.InputTokens, read, nil),
			OutputTokens:    u.OutputTokens,
			TotalTokens:     total,
		}
		usage.CostUSD = CalculateCost(state.model, usage)
		state.usage = usage
		emitEvent(state.on_event, Event{Kind: EventUsage, Usage: &usage})
	}
	return nil
}

func (state *responsesStreamState) finalize() (Result, error) {
	result := Result{
		Content:  state.content.String(),
		Thinking: state.thinking.String(),
		Usage:    state.usage,
	}
	for seq, key := range state.order {
		partial := state.calls[key]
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

func responsesItemKey(item responsesWireItem, output_index *int) string {
	if item.ID != "" {
		return item.ID
	}
	if item.CallID != "" {
		return item.CallID
	}
	if output_index != nil {
		return fmt.Sprintf("index:%d", *output_index)
	}
	return ""
}

func mergeResponsesItem(call *partialCall, item responsesWireItem, overwrite_args bool) {
	if item.CallID != "" {
		call.id = item.CallID
	} else if call.id == "" && item.ID != "" {
		call.id = item.ID
	}
	if item.Name != "" {
		call.name = item.Name
	}
	if item.Arguments != "" && (overwrite_args || call.arguments.Len() == 0) {
		call.arguments.Reset()
		call.arguments.WriteString(item.Arguments)
	}
}
