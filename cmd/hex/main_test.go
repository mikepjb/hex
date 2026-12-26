package main

import (
	"path/filepath"
	"slices"
	"testing"

	"hex/internal/config"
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
