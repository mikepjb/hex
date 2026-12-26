package provider

import "strings"

const (
	context_window_default uint64  = 128_000
	message_overhead_toks  uint64  = 4
	bytes_per_token_est    uint64  = 4
	tokens_per_million     float64 = 1_000_000.0
)

type ModelInfo struct {
	ContextWindow        uint64
	InputCostPerMillion  float64
	OutputCostPerMillion float64
}

func LookupModelInfo(model string) ModelInfo {
	lower := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(lower, "claude"):
		return ModelInfo{
			ContextWindow:        200_000,
			InputCostPerMillion:  3.0,
			OutputCostPerMillion: 15.0,
		}
	case strings.Contains(lower, "gemini"):
		return ModelInfo{
			ContextWindow:        1_000_000,
			InputCostPerMillion:  1.25,
			OutputCostPerMillion: 10.0,
		}
	case strings.Contains(lower, "luna") ||
		strings.Contains(lower, "sol") ||
		strings.Contains(lower, "gpt-"):
		return ModelInfo{
			ContextWindow:        200_000,
			InputCostPerMillion:  2.5,
			OutputCostPerMillion: 10.0,
		}
	default:
		// Local or unrecognized models default to zero API cost.
		return ModelInfo{
			ContextWindow:        context_window_default,
			InputCostPerMillion:  0.0,
			OutputCostPerMillion: 0.0,
		}
	}
}

func CalculateCost(model string, usage Usage) float64 {
	info := LookupModelInfo(model)
	input_cost := (float64(usage.InputTokens) / tokens_per_million) * info.InputCostPerMillion
	output_cost := (float64(usage.OutputTokens) / tokens_per_million) * info.OutputCostPerMillion
	return input_cost + output_cost
}

// EstimateMessageTokens approximates the wire cost of one message. Thinking is
// deliberately excluded: no encoder replays reasoning text to the provider
// (compatMessage has no reasoning field, encodeResponsesRequest drops
// msg.Thinking), so counting it would bill the context window for bytes that
// are never transmitted.
func EstimateMessageTokens(msg Message) uint64 {
	total_bytes := uint64(len(msg.Content) + len(msg.ToolCallID))
	for _, call := range msg.ToolCalls {
		total_bytes += uint64(len(call.ID) + len(call.Name) + len(call.Arguments))
	}
	return message_overhead_toks + (total_bytes+bytes_per_token_est-1)/bytes_per_token_est
}

func EstimateTotalTokens(messages []Message) uint64 {
	var total uint64
	for _, msg := range messages {
		total += EstimateMessageTokens(msg)
	}
	return total
}

// EstimateRequestTokens approximates the prompt-side cost of a full request:
// system prompt, replayed transcript and tool specs — everything the encoders
// actually put on the wire. This is the number the context window charges, and
// the one the engine guard and the status bar must agree on.
func EstimateRequestTokens(req Request) uint64 {
	var total uint64
	if strings.TrimSpace(req.SystemPrompt) != "" {
		total += EstimateMessageTokens(Message{Role: RoleSystem, Content: req.SystemPrompt})
	}
	total += EstimateTotalTokens(req.Messages)
	for _, spec := range req.Tools {
		total += EstimateMessageTokens(Message{
			Content: spec.Name + spec.Description + string(spec.Parameters),
		})
	}
	return total
}

// PromptTokens is the token count the provider reports for the prompt side of
// a request — what actually occupies the model's context window. Providers that
// omit prompt_tokens fall back to total minus completion.
func PromptTokens(usage Usage) uint64 {
	if usage.InputTokens > 0 {
		return usage.InputTokens
	}
	if usage.TotalTokens > usage.OutputTokens {
		return usage.TotalTokens - usage.OutputTokens
	}
	return 0
}

// TrimMessages keeps system messages and the most recent message groups within
// budget_tokens_max without breaking assistant tool_call / tool result pairs.
func TrimMessages(messages []Message, budget_tokens_max uint64) []Message {
	if len(messages) == 0 || budget_tokens_max == 0 {
		return messages
	}

	var systems []Message
	var non_systems []Message
	var system_tokens uint64
	for _, msg := range messages {
		if msg.Role == RoleSystem {
			systems = append(systems, msg)
			system_tokens += EstimateMessageTokens(msg)
		} else {
			non_systems = append(non_systems, msg)
		}
	}
	if len(non_systems) == 0 {
		return systems
	}

	groups := groupMessages(non_systems)
	var kept_groups [][]Message
	used_tokens := system_tokens

	for index := len(groups) - 1; index >= 0; index-- {
		group := groups[index]
		group_tokens := EstimateTotalTokens(group)
		if len(kept_groups) > 0 && used_tokens+group_tokens > budget_tokens_max {
			break
		}
		kept_groups = append(kept_groups, group)
		used_tokens += group_tokens
	}

	result := make([]Message, 0, len(messages))
	result = append(result, systems...)
	for index := len(kept_groups) - 1; index >= 0; index-- {
		result = append(result, kept_groups[index]...)
	}
	return result
}

func groupMessages(messages []Message) [][]Message {
	var groups [][]Message
	for index := 0; index < len(messages); index++ {
		msg := messages[index]
		if msg.Role == RoleAssistant && len(msg.ToolCalls) > 0 {
			group := []Message{msg}
			for index+1 < len(messages) && messages[index+1].Role == RoleTool {
				index++
				group = append(group, messages[index])
			}
			groups = append(groups, group)
			continue
		}
		groups = append(groups, []Message{msg})
	}
	return groups
}
