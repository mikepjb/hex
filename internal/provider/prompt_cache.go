package provider

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

func sessionPromptCacheKey(enabled bool, sessionID string) string {
	if !enabled || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(sum[:])
}

type cachedTokenDetails struct {
	CachedTokens *uint64 `json:"cached_tokens"`
}

func tokenCount(value *uint64) uint64 {
	if value == nil {
		return 0
	}
	return *value
}

func cacheMissTokens(input, read, explicit *uint64) *uint64 {
	if explicit != nil {
		return explicit
	}
	if input == nil || read == nil || *read > *input {
		return nil
	}
	miss := *input - *read
	return &miss
}
