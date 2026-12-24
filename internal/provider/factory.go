package provider

import (
	"fmt"
	"net/http"

	"hex/internal/config"
)

func NewClient(cfg config.Provider, api_key string, http_client *http.Client) (Client, error) {
	switch cfg.Protocol {
	case "", "openai-compat":
		return NewOpenAICompatClient(cfg.BaseURL, api_key, http_client)
	case "openai-responses":
		return NewOpenAIResponsesClient(cfg.BaseURL, api_key, http_client)
	default:
		return nil, fmt.Errorf("unsupported provider protocol %q", cfg.Protocol)
	}
}
