package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"hex/internal/config"
)

func TestPromptCacheKeyOptIn(t *testing.T) {
	for _, protocol := range []string{"", "openai-compat", "openai-responses"} {
		t.Run(protocol, func(t *testing.T) {
			bodies := make(chan map[string]json.RawMessage, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				bodies <- body
				_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", cacheTestTextEvent(protocol))
			}))
			defer server.Close()

			key := func(enabled bool, session, prompt string) string {
				t.Helper()
				client, err := NewClient(config.Provider{BaseURL: server.URL, Protocol: protocol, PromptCacheKey: enabled}, "", server.Client())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := client.Stream(context.Background(), Request{Model: "test", SessionID: session, SystemPrompt: prompt}, nil); err != nil {
					t.Fatal(err)
				}
				body := <-bodies
				raw, present := body["prompt_cache_key"]
				if !enabled || session == "" {
					if present {
						t.Fatalf("expected field omitted, got %s", raw)
					}
					return ""
				}
				var value string
				if err := json.Unmarshal(raw, &value); err != nil || value == session || len(value) != 64 {
					t.Fatalf("expected bounded opaque cache key, got %s (%v)", raw, err)
				}
				return value
			}

			key(false, "session-a", "first")
			key(true, "", "first")
			first := key(true, "session-a", "first")
			if got := key(true, "session-a", "changed"); got != first {
				t.Fatalf("key changed within session: %q != %q", got, first)
			}
			if got := key(true, "session-b", "first"); got == first {
				t.Fatal("different sessions shared a key")
			}
		})
	}
}

func TestStreamCacheUsage(t *testing.T) {
	ptr := func(value uint64) *uint64 { return &value }
	for _, tc := range []struct {
		name, protocol, usage string
		read, miss            *uint64
	}{
		{"compat standard", "openai-compat", `"prompt_tokens":10,"prompt_tokens_details":{"cached_tokens":6}`, ptr(6), ptr(4)},
		{"compat explicit", "openai-compat", `"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":10`, ptr(0), ptr(10)},
		{"compat partial", "openai-compat", `"prompt_tokens":10,"prompt_cache_miss_tokens":0`, nil, ptr(0)},
		{"compat unknown", "openai-compat", `"prompt_tokens":10,"prompt_tokens_details":null`, nil, nil},
		{"responses standard", "openai-responses", `"input_tokens":10,"input_tokens_details":{"cached_tokens":0}`, ptr(0), ptr(10)},
		{"responses all cached", "openai-responses", `"input_tokens":10,"input_tokens_details":{"cached_tokens":10}`, ptr(10), ptr(0)},
		{"responses unknown", "openai-responses", `"input_tokens":10,"input_tokens_details":{}`, nil, nil},
		{"responses missing input", "openai-responses", `"input_tokens_details":{"cached_tokens":0}`, ptr(0), nil},
		{"responses inconsistent", "openai-responses", `"input_tokens":4,"input_tokens_details":{"cached_tokens":5}`, ptr(5), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				event := `{"usage":{` + tc.usage + `}}`
				if tc.protocol == "openai-responses" {
					event = `{"type":"response.completed","response":` + event + `}`
				}
				_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", cacheTestTextEvent(tc.protocol), event)
			}))
			defer server.Close()
			client, err := NewClient(config.Provider{BaseURL: server.URL, Protocol: tc.protocol}, "", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			var eventUsage *Usage
			result, err := client.Stream(context.Background(), Request{Model: "test"}, func(ev Event) {
				if ev.Kind == EventUsage {
					eventUsage = ev.Usage
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, usage := range []*Usage{&result.Usage, eventUsage} {
				if usage == nil || !reflect.DeepEqual(usage.CacheReadTokens, tc.read) || !reflect.DeepEqual(usage.CacheMissTokens, tc.miss) {
					t.Fatalf("unexpected cache usage: %+v", usage)
				}
			}
		})
	}
}

func cacheTestTextEvent(protocol string) string {
	if protocol == "openai-responses" {
		return `{"type":"response.output_text.delta","delta":"hello"}`
	}
	return `{"choices":[{"delta":{"content":"hello"}}]}`
}
