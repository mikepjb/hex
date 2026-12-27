package config

import (
	"fmt"
	"slices"
	"strings"
)

// Reasoning effort values, matching the vocabulary OpenAI-compatible providers
// accept for `reasoning_effort`. ReasoningEffortOff is a Hex-only sentinel: it
// never reaches the wire, it just suppresses the field for every model on a
// provider (useful for a gateway that rejects unknown fields).
const (
	ReasoningEffortOff     = "none"
	ReasoningEffortMinimal = "minimal"
	ReasoningEffortLow     = "low"
	ReasoningEffortMedium  = "medium"
	ReasoningEffortHigh    = "high"
)

var reasoning_efforts = []string{
	ReasoningEffortOff,
	ReasoningEffortMinimal,
	ReasoningEffortLow,
	ReasoningEffortMedium,
	ReasoningEffortHigh,
}

// NormalizeReasoningEffort canonicalises a configured or requested effort.
// An empty value returns ("", true) meaning "not set". Anything outside the
// known vocabulary returns ("", false) so callers can reject it instead of
// putting a value on the wire that a provider will refuse.
func NormalizeReasoningEffort(value string) (string, bool) {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	if trimmed == "" {
		return "", true
	}
	if !slices.Contains(reasoning_efforts, trimmed) {
		return "", false
	}
	return trimmed, true
}

// validateReasoningEffort checks the provider's configured effort at load time.
// Loosely typed configs are the common case here, but a value no provider
// understands would fail every request, so it is caught before the first turn.
func validateReasoningEffort(provider_name string, value string) error {
	if _, ok := NormalizeReasoningEffort(value); !ok {
		return fmt.Errorf(
			"config: provider %q has unknown reasoning_effort %q (want one of %s)",
			provider_name,
			value,
			strings.Join(reasoning_efforts, ", "),
		)
	}
	return nil
}
