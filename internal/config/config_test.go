package config

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLoadMissingReturnsDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil {
		t.Fatalf("Load missing file failed: %v", err)
	}
	if len(cfg.Providers) < 4 {
		t.Fatalf("expected default providers, got %d", len(cfg.Providers))
	}
	if cfg.ToolRoundsMax != tool_rounds_default {
		t.Fatalf("unexpected tool_rounds_max: %d", cfg.ToolRoundsMax)
	}
}

func TestLoadHostAllowlistAndModelPrecedence(t *testing.T) {
	yaml_text := `
models:
  - hyper/claude-sonnet-4
  - provider: openai
    model: luna
  - llamacpp/local
small_models:
  - llamacpp/qwen-small
providers:
  hyper:
    base_url: https://hyper.charm.land/v1
    api_key_env: HYPER_API_KEY
    allowed_hosts:
      - mikepjb-laptop
  openai:
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
    protocol: openai-responses
  llamacpp:
    base_url: http://127.0.0.1:7777/v1
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	// On mikepjb-laptop, hyper is first in precedence and allowed.
	laptop_choice, err := cfg.ResolveModel("mikepjb-laptop", func(string) bool { return true })
	if err != nil {
		t.Fatalf("ResolveModel laptop failed: %v", err)
	}
	if laptop_choice.Provider != "hyper" || laptop_choice.Model != "claude-sonnet-4" {
		t.Fatalf("unexpected laptop choice: %+v", laptop_choice)
	}

	// On another host, hyper is disallowed so precedence falls back to openai/luna.
	work_choice, err := cfg.ResolveModel("work-mac", func(string) bool { return true })
	if err != nil {
		t.Fatalf("ResolveModel work-mac failed: %v", err)
	}
	if work_choice.Provider != "openai" || work_choice.Model != "luna" {
		t.Fatalf("unexpected work-mac choice: %+v", work_choice)
	}

	// When openai has no credentials available, falls back to llamacpp/local.
	local_choice, err := cfg.ResolveModel("work-mac", func(provider string) bool {
		return provider == "llamacpp"
	})
	if err != nil {
		t.Fatalf("ResolveModel fallback failed: %v", err)
	}
	if local_choice.Provider != "llamacpp" || local_choice.Model != "local" {
		t.Fatalf("unexpected local fallback choice: %+v", local_choice)
	}

	small, err := cfg.ResolveSmallModel("work-mac", func(string) bool { return true })
	if err != nil || small.Model != "qwen-small" {
		t.Fatalf("unexpected small model choice: %+v, err=%v", small, err)
	}
}

func TestLoadRejectsUnknownFieldsAndBadProviders(t *testing.T) {
	bad_path := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad_path, []byte("unknown_key: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad_path); err == nil {
		t.Fatal("expected error for unknown YAML field")
	}

	unknown_provider := "models:\n  - ghost/model\nproviders:\n" +
		"  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	if err := os.WriteFile(bad_path, []byte(unknown_provider), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad_path); err == nil {
		t.Fatal("expected error when model references unknown provider")
	}
}

func TestModelCachePersistAndRefreshAsync(t *testing.T) {
	cache_path := CachePath(filepath.Join(t.TempDir(), "config.yaml"))
	cache, err := LoadModelCache(cache_path)
	if err != nil {
		t.Fatalf("LoadModelCache failed: %v", err)
	}

	fetch := func(context.Context) ([]string, error) {
		return []string{"luna", "sol"}, nil
	}
	done := cache.RefreshAsync(context.Background(), "openai", fetch)
	if err := <-done; err != nil {
		t.Fatalf("RefreshAsync failed: %v", err)
	}

	reloaded, err := LoadModelCache(cache_path)
	if err != nil {
		t.Fatalf("reload ModelCache failed: %v", err)
	}
	got := reloaded.Models("openai")
	if !slices.Equal(got, []string{"luna", "sol"}) {
		t.Fatalf("expected [luna sol], got %v", got)
	}
}
