package provider

import (
	"fmt"
	"net/http"

	"hex/internal/config"
)

func NewClient(cfg config.Provider, api_key string, http_client *http.Client) (Client, error) {
	return NewClientWithCredential(cfg, StaticCredential(api_key), http_client)
}

// NewClientWithCredential builds a client that reads its bearer from creds on
// every request, so a refreshed OAuth token reaches the wire without rebuilding
// the client (and the engine that holds it) for each round.
func NewClientWithCredential(
	cfg config.Provider,
	creds CredentialSource,
	http_client *http.Client,
) (Client, error) {
	return NewClientWithEffort(cfg, "", creds, http_client)
}

// NewClientWithEffort builds a client whose requests carry the reasoning
// effort configured for one model. effort "" defers to the model default.
func NewClientWithEffort(
	cfg config.Provider,
	effort string,
	creds CredentialSource,
	http_client *http.Client,
) (Client, error) {
	if creds == nil {
		creds = StaticCredential("")
	}
	switch cfg.Protocol {
	case "", "openai-compat":
		client, err := NewOpenAICompatClient(cfg.BaseURL, "", http_client)
		if err != nil {
			return nil, err
		}
		client.creds = creds
		client.promptCacheKey = cfg.PromptCacheKey
		client.reasoningEffort = effort
		return client, nil
	case "openai-responses":
		client, err := NewOpenAIResponsesClient(cfg.BaseURL, "", http_client)
		if err != nil {
			return nil, err
		}
		client.creds = creds
		client.promptCacheKey = cfg.PromptCacheKey
		client.reasoningEffort = effort
		return client, nil
	default:
		return nil, fmt.Errorf("unsupported provider protocol %q", cfg.Protocol)
	}
}
