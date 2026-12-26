package provider

import (
	"fmt"
	"net/http"

	"hex/internal/config"
)

func NewClient(cfg config.Provider, api_key string, http_client *http.Client) (Client, error) {
	switch cfg.Protocol {
	case "", "openai-compat":
		client, err := NewOpenAICompatClient(cfg.BaseURL, api_key, http_client)
		if err != nil {
			return nil, err
		}
		client.promptCacheKey = cfg.PromptCacheKey
		return client, nil
	case "openai-responses":
		client, err := NewOpenAIResponsesClient(cfg.BaseURL, api_key, http_client)
		if err != nil {
			return nil, err
		}
		client.promptCacheKey = cfg.PromptCacheKey
		return client, nil
	default:
		return nil, fmt.Errorf("unsupported provider protocol %q", cfg.Protocol)
	}
}
