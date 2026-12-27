package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"hex/internal/config"
)

// A model Hex doesn't know gets no reasoning_effort at all, so a local
// llama.cpp build or a gateway alias never sees a field it would reject.
func TestDefaultReasoningEffortPerModel(t *testing.T) {
	for _, tc := range []struct{ model, want string }{
		{"claude-sonnet-4", config.ReasoningEffortHigh},
		{"gemini-neon", config.ReasoningEffortMedium},
		{"deepseek-v4.1-flash", config.ReasoningEffortMedium},
		{"gpt-5", config.ReasoningEffortMedium},
		{"local", ""},
		{"prism-flash", ""},
		{"", ""},
	} {
		if got := DefaultReasoningEffort(tc.model); got != tc.want {
			t.Errorf("DefaultReasoningEffort(%q) = %q; want %q", tc.model, got, tc.want)
		}
	}
}

// Precedence: request override, then provider config, then the model default.
// "none" is the kill switch and must never reach the wire.
func TestResolveReasoningEffortPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured string
		override   string
		model      string
		want       string
	}{
		{"model default", "", "", "claude-sonnet-4", "high"},
		{"unknown model", "", "", "local", ""},
		{"config wins over default", "low", "", "claude-sonnet-4", "low"},
		{"override wins over config", "low", "high", "claude-sonnet-4", "high"},
		{"config opts out", "none", "", "claude-sonnet-4", ""},
		{"override opts out", "high", "none", "claude-sonnet-4", ""},
		{"garbage override ignored", "low", "turbo", "claude-sonnet-4", "low"},
		{"garbage config falls back", "turbo", "", "gemini-neon", "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveReasoningEffort(tc.configured, tc.override, tc.model)
			if got != tc.want {
				t.Fatalf("got %q; want %q", got, tc.want)
			}
		})
	}
}

// Both wire formats must carry the effort, and neither may carry it when the
// model is unsupported — that is what keeps unknown endpoints working.
func TestEncodersEmitReasoningEffortOnlyWhenSet(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		path  []string
	}{
		{"compat", "reasoning_effort", []string{"reasoning_effort"}},
		{"responses", "reasoning", []string{"reasoning", "effort"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encode := encodeCompatRequest
			if tc.name == "responses" {
				encode = encodeResponsesRequest
			}
			body, err := encode(Request{Model: "claude-sonnet-4", ReasoningEffort: "high"}, "")
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatal(err)
			}
			value := any(decoded)
			for _, key := range tc.path {
				object, ok := value.(map[string]any)
				if !ok {
					t.Fatalf("%s: no %s in %s", tc.name, key, body)
				}
				value = object[key]
			}
			if value != "high" {
				t.Fatalf("%s: effort = %v; want high (body %s)", tc.name, value, body)
			}

			omitted, err := encode(Request{Model: "local"}, "")
			if err != nil {
				t.Fatal(err)
			}
			var plain map[string]any
			if err := json.Unmarshal(omitted, &plain); err != nil {
				t.Fatal(err)
			}
			if _, present := plain[tc.field]; present {
				t.Fatalf("%s: unsupported model still sent %s: %s", tc.name, tc.field, omitted)
			}
		})
	}
}

// The model-level config value is what makes the knob per-model: a client
// built for a model choice applies that model's effort to every request.
func TestClientAppliesConfiguredReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		effort   string
		model    string
		want     string
	}{
		{"openai-compat", "low", "claude-sonnet-4", "low"},
		{"openai-compat", "", "claude-sonnet-4", "high"},
		{"openai-compat", "none", "claude-sonnet-4", ""},
		{"openai-compat", "", "local", ""},
		{"openai-responses", "minimal", "local", "minimal"},
		{"openai-responses", "", "local", ""},
	} {
		name := fmt.Sprintf("%s/%s/%s", tc.protocol, tc.effort, tc.model)
		t.Run(name, func(t *testing.T) {
			body := reasoningWireBody(t, tc.protocol, tc.effort, tc.model)
			wire, present := body["reasoning_effort"]
			if tc.protocol == "openai-responses" {
				wire, present = body["reasoning"]
			}
			if tc.want == "" {
				if present {
					t.Fatalf("expected field omitted, got %s", wire)
				}
				return
			}
			if !present {
				t.Fatalf("expected effort %q on the wire, got none", tc.want)
			}
			if got := reasoningWireValue(t, tc.protocol, wire); got != tc.want {
				t.Fatalf("effort on the wire = %q; want %q", got, tc.want)
			}
		})
	}
}

// Two models on the same provider must be able to reason at different efforts,
// which is the whole point of the knob being per-model rather than per-provider.
func TestEffortIsPerModelNotPerProvider(t *testing.T) {
	for model, want := range map[string]string{"claude-sonnet-4": "low", "luna": "high"} {
		body := reasoningWireBody(t, "openai-compat", want, model)
		raw, present := body["reasoning_effort"]
		if !present {
			t.Fatalf("%s: expected effort %q on the wire, got none", model, want)
		}
		if got := reasoningWireValue(t, "openai-compat", raw); got != want {
			t.Fatalf("%s reasoned at %q; want %q", model, got, want)
		}
	}
}

// reasoningWireBody runs one streamed request through a client built from the
// given provider config and returns the decoded JSON payload it sent.
func reasoningWireBody(t *testing.T, protocol, effort, model string) map[string]json.RawMessage {
	t.Helper()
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

	client, err := NewClientWithEffort(config.Provider{
		BaseURL:  server.URL,
		Protocol: protocol,
	}, effort, StaticCredential(""), server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stream(context.Background(), Request{Model: model}, nil); err != nil {
		t.Fatal(err)
	}
	return <-bodies
}

// reasoningWireValue pulls the effort string out of either wire shape: the flat
// reasoning_effort field, or the nested reasoning.effort object.
func reasoningWireValue(t *testing.T, protocol string, raw json.RawMessage) string {
	t.Helper()
	if protocol == "openai-responses" {
		var nested struct {
			Effort string `json:"effort"`
		}
		if err := json.Unmarshal(raw, &nested); err != nil {
			t.Fatalf("reasoning = %s (%v)", raw, err)
		}
		return nested.Effort
	}
	var flat string
	if err := json.Unmarshal(raw, &flat); err != nil {
		t.Fatalf("reasoning_effort = %s (%v)", raw, err)
	}
	return flat
}
