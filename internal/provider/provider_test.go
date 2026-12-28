package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"hex/internal/config"
)

func TestOpenAICompatStreamThinkingTextToolsUsageAndRetry(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer sk-test-secret" {
			t.Errorf("missing expected auth header")
		}
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var body compatRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request failed: %v", err)
		}
		if body.StreamOptions == nil || !body.StreamOptions.IncludeUsage {
			t.Errorf("expected stream_options.include_usage=true")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, strings.Join([]string{
			`data: {"choices":[{"delta":{"reasoning_content":"plan "}}]}`,
			"",
			`data: {"choices":[{"delta":{"content":"hello "}}]}`,
			"",
			`data: {"choices":[{"delta":{"content":"world"}}]}`,
			"",
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1",` +
				`"function":{"name":"read","arguments":"{\"path\":"}}]}}]}`,
			"",
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,` +
				`"function":{"arguments":"\"a.go\"}"}}]}}]}`,
			"",
			`data: {"choices":[],"usage":{"prompt_tokens":1000,` +
				`"completion_tokens":500,"total_tokens":1500}}`,
			"",
			`data: [DONE]`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	client, err := NewOpenAICompatClient(server.URL+"/v1", "sk-test-secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.policy = retryPolicy{attempts: 2, delay_ms: 1, delay_ms_max: 5}

	var events []Event
	result, err := client.Stream(context.Background(), Request{
		Model:        "claude-sonnet-4",
		SystemPrompt: "be concise",
		Messages:     []Message{{Role: RoleUser, Content: "hi"}},
	}, func(ev Event) { events = append(events, ev) })
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	if result.Thinking != "plan " || result.Content != "hello world" {
		t.Fatalf("unexpected text/thinking: %+v", result)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "c1" ||
		result.ToolCalls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("unexpected tool calls: %+v", result.ToolCalls)
	}
	if result.Usage.TotalTokens != 1500 || result.Usage.CostUSD <= 0 ||
		len(events) == 0 || events[len(events)-1].Kind != EventDone {
		t.Fatalf("unexpected usage=%+v events=%+v", result.Usage, events)
	}
}

func TestOpenAIResponsesStreamAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, strings.Join([]string{
			`data: {"type":"response.reasoning_summary_text.delta","delta":"thinking..."}`,
			"",
			`data: {"type":"response.output_text.delta","delta":"done!"}`,
			"",
			`data: {"type":"response.output_item.added","output_index":0,` +
				`"item":{"id":"it1","type":"function_call","call_id":"call_9","name":"bash"}}`,
			"",
			`data: {"type":"response.function_call_arguments.delta",` +
				`"item_id":"it1","delta":"{\"cmd\":\"ls\"}"}`,
			"",
			`data: {"type":"response.completed","response":{"output":[],` +
				`"usage":{"input_tokens":2000,"output_tokens":400,"total_tokens":2400}}}`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	client, err := NewClient(config.Provider{
		BaseURL:  server.URL + "/v1",
		Protocol: "openai-responses",
	}, "sk-openai-secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}

	result, err := client.Stream(context.Background(), Request{
		Model:    "luna",
		Messages: []Message{{Role: RoleUser, Content: "run ls"}},
	}, nil)
	if err != nil {
		t.Fatalf("Responses Stream failed: %v", err)
	}
	if result.Thinking != "thinking..." || result.Content != "done!" {
		t.Fatalf("unexpected responses output: %+v", result)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "call_9" ||
		result.ToolCalls[0].Arguments != `{"cmd":"ls"}` {
		t.Fatalf("unexpected responses tool calls: %+v", result.ToolCalls)
	}
	if result.Usage.InputTokens != 2000 || result.Usage.OutputTokens != 400 ||
		result.Usage.CostUSD <= 0 {
		t.Fatalf("unexpected responses usage: %+v", result.Usage)
	}
}

func TestListModelsAndNoSecretLeakInError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = fmt.Fprint(w, `{"data":[{"id":"gemini-2.5-pro"},{"id":"luna"}]}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	secret := "sk-super-secret-value-999"
	client, err := NewOpenAICompatClient(server.URL+"/v1", secret, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.policy = retryPolicy{attempts: 1, delay_ms: 1, delay_ms_max: 1}

	models, err := client.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels failed: %v", err)
	}
	if len(models) != 2 || models[0] != "gemini-2.5-pro" {
		t.Fatalf("unexpected models: %v", models)
	}

	_, err = client.Stream(context.Background(), Request{
		Model:    "luna",
		Messages: []Message{{Role: RoleUser, Content: "hello"}},
	}, nil)
	if err == nil {
		t.Fatal("expected HTTP 401 error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("secret leaked in error message: %v", err)
	}
}

func TestStreamPaymentRequired(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
	}{
		{"message", `{"error":{"message":"Add credits to continue"}}`, "provider API returned HTTP 402: Add credits to continue"},
		{"credential", `{"error":{"message":"Add credits\nfor test-credential-value\u001b"}}`, "provider API returned HTTP 402: Add credits for [REDACTED]"},
		{"invalid", `<html>Payment required</html>`, "provider API returned HTTP 402"},
		{"oversized", `{"error":{"message":"` + strings.Repeat("x", 16<<10) + `"}}`, "provider API returned HTTP 402"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			client, err := NewOpenAICompatClient(server.URL, "test-credential-value", server.Client())
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Stream(context.Background(), Request{Model: "luna"}, nil)
			if err == nil || err.Error() != test.want {
				t.Fatalf("got %v; want %q", err, test.want)
			}
		})
	}
}

func TestTrimMessagesPreservesSystemAndToolGroups(t *testing.T) {
	long_text := strings.Repeat("word ", 80) // ~100 tokens
	messages := []Message{
		{Role: RoleSystem, Content: "sys"},
		{Role: RoleUser, Content: long_text},
		{
			Role:      RoleAssistant,
			ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: "{}"}},
		},
		{Role: RoleTool, ToolCallID: "c1", Content: long_text},
		{Role: RoleUser, Content: "latest question"},
	}

	// Budget large enough for system + latest user only -> drops tool pair atomically.
	trimmed := TrimMessages(messages, 30)
	if len(trimmed) != 2 || trimmed[0].Role != RoleSystem ||
		trimmed[1].Content != "latest question" {
		t.Fatalf("unexpected trimmed messages: %+v", trimmed)
	}
}

func TestFakeClient(t *testing.T) {
	usage := &Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}
	fake := &FakeClient{
		Models: []string{"fake-1"},
		Turns: []FakeTurn{{
			Events: []Event{
				{Kind: EventTextDelta, Text: "ok"},
				{Kind: EventUsage, Usage: usage},
			},
		}},
	}
	res, err := fake.Stream(context.Background(), Request{Model: "fake-1"}, nil)
	if err != nil || res.Content != "ok" || res.Usage.TotalTokens != 15 {
		t.Fatalf("unexpected fake result: %+v, err=%v", res, err)
	}
}

// Neither encoder replays reasoning text, so the token estimate must not
// charge for it either — that discrepancy made the engine guard trip while the
// status bar showed a much lower number.
func TestEncodersOmitThinkingAndEstimateMatchesWire(t *testing.T) {
	req := Request{
		Model:        "luna",
		SystemPrompt: "be brief",
		Messages: []Message{{
			Role:     RoleAssistant,
			Content:  "answer",
			Thinking: strings.Repeat("reasoning ", 20_000),
		}},
		Tools: []ToolSpec{{Name: "read", Description: "read a file"}},
	}
	for _, tc := range []struct {
		name   string
		encode func(Request, string) ([]byte, error)
	}{
		{"compat", encodeCompatRequest},
		{"responses", encodeResponsesRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := tc.encode(req, "")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), "reasoning") {
				t.Fatalf("%s encoder replayed thinking text: %s", tc.name, body)
			}
		})
	}
	estimate := EstimateRequestTokens(req)
	if estimate > 1_000 {
		t.Fatalf("estimate %d charged for unreplayed thinking", estimate)
	}
	if estimate < 20 {
		t.Fatalf("estimate %d ignored system prompt, message and tool spec", estimate)
	}
}

// An OAuth bearer that expires mid-session used to fail every later round with
// "401 invalid token: token is expired": the client kept the token it was
// built with. The first 401 now forces a refresh and replays the request once.
func TestStreamRefreshesCredentialOn401(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		seen = append(seen, header)
		if header != "Bearer fresh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":{"message":"invalid token: token is expired"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, strings.Join([]string{
			`data: {"choices":[{"delta":{"content":"ok"}}]}`,
			"",
			`data: [DONE]`,
			"",
		}, "\n"))
	}))
	defer server.Close()

	creds := &refreshingCredential{token: "stale-token", refreshed: "fresh-token"}
	client, err := NewClientWithCredential(
		config.Provider{BaseURL: server.URL}, creds, server.Client(),
	)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Stream(context.Background(), Request{Model: "luna"}, nil)
	if err != nil {
		t.Fatalf("Stream after refresh failed: %v", err)
	}
	if result.Content != "ok" {
		t.Fatalf("unexpected content %q", result.Content)
	}
	if creds.forces != 1 {
		t.Fatalf("expected exactly one forced refresh, got %d", creds.forces)
	}
	// The source must be told the bare bearer that was refused, not the whole
	// authorization header: it compares that against the token it holds to
	// tell a stale bearer from one another request already refreshed.
	if creds.refused != "stale-token" {
		t.Fatalf("credential source was told %q was refused, want stale-token",
			creds.refused)
	}
	if len(seen) != 2 || seen[0] != "Bearer stale-token" || seen[1] != "Bearer fresh-token" {
		t.Fatalf("unexpected authorization headers: %v", seen)
	}
}

// A token that is rejected even after a refresh is a real error, not something
// to loop on: one refresh, one replay, then the provider error surfaces.
func TestStreamGivesUpAfterOneRefresh(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":{"message":"invalid token"}}`)
	}))
	defer server.Close()

	creds := &refreshingCredential{token: "stale-token", refreshed: "still-bad"}
	client, err := NewClientWithCredential(
		config.Provider{BaseURL: server.URL}, creds, server.Client(),
	)
	if err != nil {
		t.Fatal(err)
	}
	client.(*OpenAICompatClient).policy = retryPolicy{attempts: 1, delay_ms: 1, delay_ms_max: 1}
	_, err = client.Stream(context.Background(), Request{Model: "luna"}, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401: invalid token") {
		t.Fatalf("expected the provider 401 to surface, got %v", err)
	}
	if creds.forces != 1 {
		t.Fatalf("expected one forced refresh, got %d", creds.forces)
	}
	var http_err *HTTPError
	if !errors.As(err, &http_err) || http_err.Status != http.StatusUnauthorized {
		t.Fatalf("expected an HTTPError with status 401, got %v", err)
	}
}

type refreshingCredential struct {
	token     string
	refreshed string
	forces    int
	// refused records the last bearer the caller named as rejected, so a test
	// can check the credential source is told which token failed.
	refused string
}

func (cred *refreshingCredential) Token(_ context.Context, rejected string) string {
	if rejected == "" {
		return cred.token
	}
	cred.forces++
	cred.refused = rejected
	cred.token = cred.refreshed
	return cred.refreshed
}

// A ChatGPT OAuth sign-in answers /v1/models with the account catalog:
// {models: [{slug, visibility}]}, with no "data" key. Reading that as
// OpenAI's own shape is what "invalid models catalog JSON" reported.
func TestListModelsAccountCatalogShape(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, `{"models":[
			{"slug":"gpt-5.6-sol","visibility":"list","supported_in_api":true},
			{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true},
			{"slug":"gpt-5.6-shadow","visibility":"hidden","supported_in_api":true},
			{"slug":"","visibility":"list"}
		]}`)
	}))
	defer server.Close()

	client, err := NewOpenAIResponsesClient(server.URL+"/v1", "oauth-token", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.policy = retryPolicy{attempts: 1, delay_ms: 1, delay_ms_max: 1}

	models, err := client.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels failed: %v", err)
	}
	if len(models) != 2 || models[0] != "gpt-5.6-sol" || models[1] != "gpt-5.6-luna" {
		t.Fatalf("unexpected models: %v", models)
	}
}

// The catalog refresh goes through the same credential source as the stream,
// so a bearer rejected with 401 on /models is refreshed and replayed rather
// than failing the whole listing.
func TestListModelsRefreshesCredentialOn401(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		seen = append(seen, header)
		if header != "Bearer fresh-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":{"message":"invalid token: token is expired"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"data":[{"id":"gemini-2.5-pro"}]}`)
	}))
	defer server.Close()

	creds := &refreshingCredential{token: "stale-token", refreshed: "fresh-token"}
	client, err := NewClientWithCredential(
		config.Provider{BaseURL: server.URL + "/v1"}, creds, server.Client(),
	)
	if err != nil {
		t.Fatal(err)
	}

	models, err := client.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels after refresh failed: %v", err)
	}
	if len(models) != 1 || models[0] != "gemini-2.5-pro" {
		t.Fatalf("unexpected models: %v", models)
	}
	if creds.forces != 1 {
		t.Fatalf("expected exactly one forced refresh, got %d", creds.forces)
	}
	if len(seen) != 2 || seen[0] != "Bearer stale-token" || seen[1] != "Bearer fresh-token" {
		t.Fatalf("unexpected authorization headers: %v", seen)
	}
}

// A document in neither known shape is still an error, so a wrong endpoint
// does not read as a provider with no models.
func TestListModelsRejectsUnknownCatalogShape(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"object":"list"}`)
	}))
	defer server.Close()

	client, err := NewOpenAIResponsesClient(server.URL+"/v1", "oauth-token", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.policy = retryPolicy{attempts: 1, delay_ms: 1, delay_ms_max: 1}

	if _, err := client.ListModels(context.Background()); err == nil {
		t.Fatal("expected an error for an unrecognized catalog shape")
	}
}

// A local llama.cpp server that is not running refuses the connection. That is
// an absent endpoint, not a provider that answered badly, and the caller needs
// to tell the two apart to stay quiet about the expected one.
func TestListModelsRefusedConnectionIsUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	base_url := server.URL + "/v1"
	server.Close()

	client, err := NewOpenAICompatClient(base_url, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	client.policy = retryPolicy{attempts: 1, delay_ms: 1, delay_ms_max: 1}

	_, err = client.ListModels(context.Background())
	if err == nil {
		t.Fatal("expected an error for a refused connection")
	}
	if !errors.Is(err, ErrEndpointUnreachable) {
		t.Fatalf("expected ErrEndpointUnreachable, got %v", err)
	}
	if strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("endpoint leaked in error message: %v", err)
	}
}

// A provider that answers with an HTTP error did answer: that stays a catalog
// failure rather than an unreachable endpoint.
func TestListModelsHTTPErrorIsNotUnreachable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client, err := NewOpenAICompatClient(server.URL+"/v1", "", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.policy = retryPolicy{attempts: 1, delay_ms: 1, delay_ms_max: 1}

	_, err = client.ListModels(context.Background())
	if err == nil {
		t.Fatal("expected an error for HTTP 404")
	}
	if errors.Is(err, ErrEndpointUnreachable) {
		t.Fatalf("HTTP 404 is an answer, not an unreachable endpoint: %v", err)
	}
}
