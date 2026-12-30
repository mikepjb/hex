package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hex/internal/config"
	"hex/internal/provider"
	"hex/internal/tui"
)

func TestProfileOptionsLockedMergesCachedModels(t *testing.T) {
	cfg := config.Config{
		DefaultProfile: "personal",
		Profiles: map[string]config.Profile{
			"personal": {
				Providers:    []string{"hyper", "llamacpp"},
				Orchestrator: config.ModelChoice{Provider: "llamacpp", Model: "local"},
				Subagent:     config.ModelChoice{Provider: "llamacpp", Model: "local"},
			},
			"work": {
				Providers:    []string{"hyper", "openai"},
				Models:       []config.ModelChoice{{Provider: "openai", Model: "luna"}},
				Orchestrator: config.ModelChoice{Provider: "openai", Model: "luna"},
				Subagent:     config.ModelChoice{Provider: "openai", Model: "luna"},
			},
		},
		Providers: map[string]config.Provider{
			"hyper": {
				BaseURL:      "https://hyper.charm.land/v1",
				AllowedHosts: []string{"laptop"},
			},
			"llamacpp": {BaseURL: "http://127.0.0.1:7777/v1"},
			"openai":   {BaseURL: "https://api.openai.com/v1"},
		},
	}
	cache, err := config.LoadModelCache(filepath.Join(t.TempDir(), "models.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cache.Set("hyper", []string{"m1", "m2"})
	cache.Set("llamacpp", []string{"qwen"})
	cache.Set("openai", []string{"luna", "sol"})

	rt := &runtimeBundle{cfg: cfg, cache: cache, hostname: "laptop"}
	options := rt.profileOptionsLocked()
	by_name := map[string]tui.ProfileOption{}
	for _, option := range options {
		by_name[option.Name] = option
	}

	personal := by_name["personal"]
	personal_specs := make([]string, 0, len(personal.Models))
	for _, model := range personal.Models {
		personal_specs = append(personal_specs, model.Provider+"/"+model.Model)
	}
	for _, want := range []string{"llamacpp/local", "llamacpp/qwen", "hyper/m1", "hyper/m2"} {
		if !slices.Contains(personal_specs, want) {
			t.Fatalf("personal profile missing %q: %v", want, personal_specs)
		}
	}
	if slices.Contains(personal_specs, "openai/luna") {
		t.Fatalf("personal profile should exclude disallowed openai: %v", personal_specs)
	}

	work := by_name["work"]
	if len(work.Models) != 1 || work.Models[0].Provider != "openai" ||
		work.Models[0].Model != "luna" {
		t.Fatalf("work profile should keep explicit model allowlist, got %+v", work.Models)
	}
}

// A profile edit from the TUI names only provider and model, so the live
// profile must keep each role's configured effort rather than resetting it.
func TestSaveProfileModelsKeepsRoleEffort(t *testing.T) {
	dir := t.TempDir()
	cfg_path := filepath.Join(dir, "config.yaml")
	body := `default_profile: personal
profiles:
  personal:
    orchestrator:
      provider: openai
      model: luna
      reasoning_effort: high
    subagent:
      provider: openai
      model: luna
      reasoning_effort: low
providers:
  openai:
    base_url: http://127.0.0.1:7777/v1
`
	if err := os.WriteFile(cfg_path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := cfg.ResolveProfile("personal", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	rt := &runtimeBundle{
		cfg_path: cfg_path, cfg: cfg, profile: profile, hostname: "laptop",
		subagent: &subagentModel{choice: profile.Subagent},
	}
	pick := tui.ModelOption{Provider: "openai", Model: "luna"}
	if err := rt.saveProfileModels("personal", pick, pick); err != nil {
		t.Fatal(err)
	}

	if got := rt.profile.Orchestrator.ReasoningEffort; got != "high" {
		t.Fatalf("live orchestrator effort = %q; want high", got)
	}
	if got := rt.profile.Subagent.ReasoningEffort; got != "low" {
		t.Fatalf("live subagent effort = %q; want low", got)
	}
	if got := rt.subagent.get().ReasoningEffort; got != "low" {
		t.Fatalf("delegation effort = %q; want low", got)
	}
	reloaded, err := config.Load(cfg_path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Profiles["personal"].Orchestrator.ReasoningEffort != "high" ||
		reloaded.Profiles["personal"].Subagent.ReasoningEffort != "low" {
		t.Fatalf("saved config lost effort: %+v", reloaded.Profiles["personal"])
	}
}

// The headline case: one model named by both roles, each with its own effort,
// must put different values on the wire.
func TestClientBuilderAppliesRoleEffort(t *testing.T) {
	for role, want := range map[string]string{
		config.RoleOrchestrator: "high",
		config.RoleSubagent:     "low",
	} {
		t.Run(role, func(t *testing.T) {
			bodies := make(chan map[string]json.RawMessage, 1)
			server := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					var body map[string]json.RawMessage
					_ = json.NewDecoder(r.Body).Decode(&body)
					bodies <- body
					_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":")
					_, _ = fmt.Fprint(w, "{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
				}))
			defer server.Close()

			cfg := config.Config{
				DefaultProfile: "personal",
				Profiles: map[string]config.Profile{
					"personal": {
						Orchestrator: config.ModelChoice{
							Provider: "openai", Model: "luna", ReasoningEffort: "high",
						},
						Subagent: config.ModelChoice{
							Provider: "openai", Model: "luna", ReasoningEffort: "low",
						},
					},
				},
				Providers: map[string]config.Provider{"openai": {BaseURL: server.URL}},
			}
			profile, err := cfg.ResolveProfile("personal", "laptop")
			if err != nil {
				t.Fatal(err)
			}
			build := makeClientBuilder(cfg, nil, profile, "laptop")

			choice := config.ModelChoice{Provider: "openai", Model: "luna"}
			client, err := build(role, choice)
			if err != nil {
				t.Fatal(err)
			}
			req := provider.Request{Model: "luna"}
			if _, err := client.Stream(t.Context(), req, nil); err != nil {
				t.Fatal(err)
			}
			raw, sent := (<-bodies)["reasoning_effort"]
			if !sent {
				t.Fatalf("expected effort %q on the wire, got none", want)
			}
			var effort string
			if err := json.Unmarshal(raw, &effort); err != nil {
				t.Fatalf("reasoning_effort = %s (%v)", raw, err)
			}
			if effort != want {
				t.Fatalf("%s reasoned at %q; want %q", role, effort, want)
			}
		})
	}
}

func TestResolveListenAddrPrefersFlagAndRejectsNonLoopback(t *testing.T) {
	cases := []struct {
		flag_listen string
		cfg_listen  string
		want        string
	}{
		{flag_listen: "", cfg_listen: "", want: ""},
		{flag_listen: "", cfg_listen: "127.0.0.1:7788", want: "127.0.0.1:7788"},
		{flag_listen: "localhost:9000", cfg_listen: "127.0.0.1:7788", want: "localhost:9000"},
		{flag_listen: "127.0.0.1:1", cfg_listen: "", want: "127.0.0.1:1"},
	}
	for _, tc := range cases {
		got, err := resolveListenAddr(tc.flag_listen, tc.cfg_listen)
		if err != nil || got != tc.want {
			t.Fatalf("resolveListenAddr(%q, %q) = %q, %v; want %q",
				tc.flag_listen, tc.cfg_listen, got, err, tc.want)
		}
	}

	for _, bad := range []string{"0.0.0.0:7788", ":7788", "[::]:7788", "192.168.1.5:7788"} {
		if _, err := resolveListenAddr(bad, ""); err == nil {
			t.Fatalf("expected flag %q to be rejected", bad)
		}
		if _, err := resolveListenAddr("", bad); err == nil {
			t.Fatalf("expected config listen %q to be rejected", bad)
		}
	}
}

// llama.cpp is not always running, so a loopback endpoint that will not
// connect must not put an error line on screen on every start. Every other
// catalog failure still has to say what went wrong: a signed-in provider with
// no models and no message is the failure that notice exists for.
func TestCatalogFailureNoticeStaysQuietForADownLocalEndpoint(t *testing.T) {
	local := config.Provider{BaseURL: "http://127.0.0.1:7777/v1"}
	remote := config.Provider{BaseURL: "https://api.openai.com/v1"}
	unreachable := fmt.Errorf("list models: %w", provider.ErrEndpointUnreachable)
	answered := errors.New("invalid models catalog JSON")
	not_found := &provider.HTTPError{Status: http.StatusNotFound, Message: "not found"}
	vertex_provider := config.Provider{
		BaseURL:           "https://us-central1-aiplatform.googleapis.com/v1/x",
		CredentialCommand: []string{"gcloud", "auth", "print-access-token"},
	}

	for _, tc := range []struct {
		name      string
		prov_name string
		prov_cfg  config.Provider
		err       error
		want      bool
	}{
		{"local endpoint down", "llamacpp", local, unreachable, false},
		{"local endpoint answers badly", "llamacpp", local, answered, true},
		{"remote endpoint unreachable", "openai", remote, unreachable, true},
		{"remote endpoint answers badly", "openai", remote, answered, true},
		// Vertex AI's OpenAI-compatible endpoint publishes no /models
		// catalog; its model ids come from the config. A 404 there is a fact
		// about the endpoint, not a provider that failed to list.
		{"endpoint publishes no catalog", "vertex", vertex_provider, not_found, false},
	} {
		notice := catalogFailureNotice(tc.prov_name, tc.prov_cfg, tc.err)
		if (notice != "") != tc.want {
			t.Fatalf("%s: notice = %q; want a notice: %v", tc.name, notice, tc.want)
		}
		if tc.want && !strings.Contains(notice, tc.prov_name) {
			t.Fatalf("%s: notice %q does not name the provider", tc.name, notice)
		}
	}
}
