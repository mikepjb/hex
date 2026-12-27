package provider

import (
	"strings"

	"hex/internal/config"
)

// DefaultReasoningEffort is the effort Hex sends for a model when none is
// configured for it. Models Hex does not recognise (a local llama.cpp build, a
// gateway alias) get "", so no reasoning_effort reaches a server that would
// reject an unknown field.
func DefaultReasoningEffort(model string) string {
	lower := strings.ToLower(strings.TrimSpace(model))
	switch {
	case lower == "":
		return ""
	case strings.Contains(lower, "claude"):
		return config.ReasoningEffortHigh
	case strings.Contains(lower, "gemini"):
		return config.ReasoningEffortMedium
	case strings.Contains(lower, "deepseek"), strings.Contains(lower, "gpt-5"),
		strings.Contains(lower, "o1"), strings.Contains(lower, "o3"),
		strings.Contains(lower, "o4"):
		return config.ReasoningEffortMedium
	default:
		return ""
	}
}

// ResolveReasoningEffort picks the effort one request puts on the wire, in
// precedence order: the per-request override, the effort configured for that
// model, then the model's built-in default. "" means omit the field entirely,
// which is how an unsupported provider keeps working. An explicit "none"
// disables effort for that model.
func ResolveReasoningEffort(configured string, override string, model string) string {
	if value, ok := config.NormalizeReasoningEffort(override); ok && value != "" {
		if value == config.ReasoningEffortOff {
			return ""
		}
		return value
	}
	value, ok := config.NormalizeReasoningEffort(configured)
	if !ok || value == "" {
		return DefaultReasoningEffort(model)
	}
	if value == config.ReasoningEffortOff {
		return ""
	}
	return value
}
