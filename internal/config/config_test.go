package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	if cfg.Server.Listen != "" {
		t.Fatalf("expected empty default server.listen, got %q", cfg.Server.Listen)
	}
}

func TestLoadServerListenMustBeLoopback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	base := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	write := func(listen string) {
		t.Helper()
		body := base + "server:\n  listen: \"" + listen + "\"\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("127.0.0.1:7788")
	cfg, err := Load(path)
	if err != nil || cfg.Server.Listen != "127.0.0.1:7788" {
		t.Fatalf("expected loopback listen to load, got %+v, err=%v", cfg.Server, err)
	}

	for _, bad := range []string{"0.0.0.0:7788", ":7788", "192.168.1.5:7788", "not-an-addr"} {
		write(bad)
		if _, err := Load(path); err == nil {
			t.Fatalf("expected server.listen %q to be rejected", bad)
		}
	}
}

func TestLoadRejectsBudgetsAboveCeiling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	base := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	write := func(field string, value uint32) {
		t.Helper()
		body := base + fmt.Sprintf("%s: %d\n", field, value)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A budget above the ceiling is rejected outright rather than clamped: the
	// context limit is meant to be visible, so silently running lower than the
	// config says would hide exactly the overrun it exists to surface.
	write("context_tokens_max", context_tokens_max+1)
	if _, err := Load(path); err == nil ||
		!strings.Contains(err.Error(), "context_tokens_max exceeds") {
		t.Fatalf("expected context_tokens_max above ceiling rejected, got err=%v", err)
	}
	write("tool_rounds_max", tool_rounds_max+1)
	if _, err := Load(path); err == nil ||
		!strings.Contains(err.Error(), "tool_rounds_max exceeds") {
		t.Fatalf("expected tool_rounds_max above ceiling rejected, got err=%v", err)
	}

	// The ceiling itself is accepted, so the boundary is exact and not off by one.
	write("context_tokens_max", context_tokens_max)
	cfg, err := Load(path)
	if err != nil || cfg.ContextTokensMax != context_tokens_max {
		t.Fatalf("expected ceiling %d to load, got %d, err=%v",
			context_tokens_max, cfg.ContextTokensMax, err)
	}
	write("tool_rounds_max", tool_rounds_max)
	cfg, err = Load(path)
	if err != nil || cfg.ToolRoundsMax != tool_rounds_max {
		t.Fatalf("expected ceiling %d to load, got %d, err=%v",
			tool_rounds_max, cfg.ToolRoundsMax, err)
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

// A config that lists a built-in provider to say where it lives must keep the
// built-in api_key_env and protocol. Dropping them sent every request out with
// no bearer at all, which the provider reports as 401 missing authorization
// (Hyper) or 404 (Google's OpenAI-compat endpoint, which answers an
// unauthenticated /models with NOT_FOUND).
func TestLoadKeepsBuiltinProviderDefaults(t *testing.T) {
	yaml_text := `
models:
  - hyper/prism
providers:
  hyper:
    base_url: https://hyper.charm.land/v1
  openai:
    base_url: https://api.openai.com/v1
  google:
    base_url: https://generativelanguage.googleapis.com/v1beta/openai
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	for name, want := range map[string]string{
		"hyper":  "HYPER_API_KEY",
		"openai": "OPENAI_API_KEY",
		"google": "GEMINI_API_KEY",
	} {
		if got := cfg.Providers[name].APIKeyEnv; got != want {
			t.Fatalf("provider %q api_key_env = %q, want %q", name, got, want)
		}
	}
	if got := cfg.Providers["openai"].Protocol; got != "openai-responses" {
		t.Fatalf("openai protocol = %q, want openai-responses", got)
	}

	// An explicit choice still wins over the built-in.
	explicit_path := filepath.Join(t.TempDir(), "config.yaml")
	explicit := `
models:
  - openai/sol
providers:
  openai:
    base_url: https://api.openai.com/v1
    api_key_env: WORK_OPENAI_KEY
    protocol: openai-compat
`
	if err := os.WriteFile(explicit_path, []byte(explicit), 0o600); err != nil {
		t.Fatal(err)
	}
	explicit_cfg, err := Load(explicit_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got := explicit_cfg.Providers["openai"].APIKeyEnv; got != "WORK_OPENAI_KEY" {
		t.Fatalf("explicit api_key_env = %q, want WORK_OPENAI_KEY", got)
	}
	if got := explicit_cfg.Providers["openai"].Protocol; got != "openai-compat" {
		t.Fatalf("explicit protocol = %q, want openai-compat", got)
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

func TestProfilesRestrictProvidersModelsAndRoles(t *testing.T) {
	yaml_text := `
default_profile: personal
profiles:
  personal:
    providers: [hyper, openai, google]
    orchestrator: hyper/claude-sonnet-4
    subagent: openai/luna
  work:
    providers: [google, openai]
    models: [google/gemini-neon, openai/sol, openai/luna]
    orchestrator: google/gemini-neon
    subagent: openai/luna
providers:
  hyper:
    base_url: https://hyper.charm.land/v1
    allowed_hosts: [mikepjb-laptop]
  openai:
    base_url: https://api.openai.com/v1
    protocol: openai-responses
  google:
    base_url: https://generativelanguage.googleapis.com/v1beta/openai
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	work, err := cfg.ResolveProfile("work", "work-mac")
	if err != nil {
		t.Fatalf("ResolveProfile work failed: %v", err)
	}
	if work.Orchestrator.Model != "gemini-neon" || work.Subagent.Model != "luna" {
		t.Fatalf("unexpected work profile models: %+v", work)
	}
	// Switching to openai/sol is allowed in work profile, hyper is rejected.
	sol := ModelChoice{Provider: "openai", Model: "sol"}
	if err := work.AllowChoice(sol, cfg, "work-mac"); err != nil {
		t.Fatalf("expected openai/sol allowed: %v", err)
	}
	hyper := ModelChoice{Provider: "hyper", Model: "claude-sonnet-4"}
	if err := work.AllowChoice(hyper, cfg, "mikepjb-laptop"); err == nil {
		t.Fatal("expected hyper rejected in work profile")
	}
	// Personal profile using hyper is rejected on a disallowed host.
	if _, err := cfg.ResolveProfile("", "work-mac"); err == nil {
		t.Fatal("expected personal profile rejected on work-mac due to hyper allowed_hosts")
	}
}

func TestWithProfileModelsSaveAndCatalog(t *testing.T) {
	yaml_text := `
default_profile: personal
profiles:
  personal:
    providers: [hyper, openai, google]
    orchestrator: hyper/claude-sonnet-4
    subagent: openai/luna
  work:
    providers: [google, openai]
    models: [google/gemini-neon, openai/sol, openai/luna]
    orchestrator: google/gemini-neon
    subagent: openai/luna
providers:
  hyper:
    base_url: https://hyper.charm.land/v1
    allowed_hosts: [mikepjb-laptop]
  openai:
    base_url: https://api.openai.com/v1
    protocol: openai-responses
  google:
    base_url: https://generativelanguage.googleapis.com/v1beta/openai
`
	cfg_path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	sol := ModelChoice{Provider: "openai", Model: "sol"}
	luna := ModelChoice{Provider: "openai", Model: "luna"}
	updated, err := cfg.WithProfileModels("work", sol, luna)
	if err != nil {
		t.Fatalf("WithProfileModels failed: %v", err)
	}
	if cfg.Profiles["work"].Orchestrator.Model != "gemini-neon" {
		t.Fatalf("expected original config untouched, got %+v", cfg.Profiles["work"])
	}
	if updated.Profiles["work"].Orchestrator != sol || updated.Profiles["work"].Subagent != luna {
		t.Fatalf("unexpected updated work profile: %+v", updated.Profiles["work"])
	}
	if err := Save(cfg_path, updated); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	reloaded, err := Load(cfg_path)
	if err != nil {
		t.Fatalf("reload saved config failed: %v", err)
	}
	if reloaded.Profiles["work"].Orchestrator != sol {
		t.Fatalf("saved orchestrator mismatch: %+v", reloaded.Profiles["work"])
	}

	hyper := ModelChoice{Provider: "hyper", Model: "claude-sonnet-4"}
	if _, err := cfg.WithProfileModels("work", hyper, luna); err == nil {
		t.Fatal("expected hyper rejected in work profile")
	}
	not_allowed := ModelChoice{Provider: "openai", Model: "not-in-list"}
	if _, err := cfg.WithProfileModels("work", not_allowed, luna); err == nil {
		t.Fatal("expected model outside profile.models rejected")
	}

	catalog := cfg.Catalog("work-mac")
	var work_summary, personal_summary *ProfileSummary
	for idx := range catalog {
		switch catalog[idx].Name {
		case "work":
			work_summary = &catalog[idx]
		case "personal":
			personal_summary = &catalog[idx]
		}
	}
	if work_summary == nil || personal_summary == nil {
		t.Fatalf("expected work and personal catalog entries, got %+v", catalog)
	}
	gemini := ModelChoice{Provider: "google", Model: "gemini-neon"}
	if !slices.Contains(work_summary.Models, sol) ||
		!slices.Contains(work_summary.Models, luna) ||
		!slices.Contains(work_summary.Models, gemini) {
		t.Fatalf("expected allowed work models in catalog, got %+v", work_summary.Models)
	}
	if slices.Contains(work_summary.Models, hyper) {
		t.Fatalf("hyper should not appear in work profile catalog: %+v", work_summary.Models)
	}
	if slices.Contains(personal_summary.Models, hyper) {
		t.Fatalf("hyper should be filtered on work-mac host: %+v", personal_summary.Models)
	}
}

// A dotfiles-managed config is a symlink; Save must write through the link
// rather than rename over it, which would leave a stale regular file behind.
func TestSavePreservesSymlinkedConfig(t *testing.T) {
	dir := t.TempDir()
	dotfiles_dir := filepath.Join(dir, "dotfiles")
	if err := os.MkdirAll(dotfiles_dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dotfiles_path := filepath.Join(dotfiles_dir, "hex.yaml")
	yaml_text := "default_profile: personal\n" +
		"profiles:\n" +
		"  personal:\n" +
		"    orchestrator: llamacpp/local\n" +
		"    subagent: llamacpp/local\n" +
		"providers:\n" +
		"  llamacpp:\n" +
		"    base_url: http://127.0.0.1:7777/v1\n"
	if err := os.WriteFile(dotfiles_path, []byte(yaml_text), 0o600); err != nil {
		t.Fatal(err)
	}
	link_path := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(dotfiles_path, link_path); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(link_path)
	if err != nil {
		t.Fatalf("Load symlinked config failed: %v", err)
	}
	choice := ModelChoice{Provider: "llamacpp", Model: "local"}
	updated, err := cfg.WithProfileModels("personal", choice, choice)
	if err != nil {
		t.Fatalf("WithProfileModels failed: %v", err)
	}
	if err := Save(link_path, updated); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	info, err := os.Lstat(link_path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("Save replaced the symlink with a regular file")
	}
	reloaded, err := Load(dotfiles_path)
	if err != nil {
		t.Fatalf("reload dotfiles config failed: %v", err)
	}
	if reloaded.Profiles["personal"].Orchestrator != choice {
		t.Fatalf("expected write through link, got %+v", reloaded.Profiles["personal"])
	}
}

func TestSaveFollowsRelativeAndDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	dotfiles_dir := filepath.Join(dir, "dotfiles")
	if err := os.MkdirAll(dotfiles_dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dotfiles_path := filepath.Join(dotfiles_dir, "hex.yaml")
	link_path := filepath.Join(dir, "config.yaml")
	if err := os.Symlink(filepath.Join("dotfiles", "hex.yaml"), link_path); err != nil {
		t.Fatal(err)
	}
	// Follow a relative, dangling link without creating it at the link's own path.
	if got := resolveSaveTarget(link_path); got != dotfiles_path {
		t.Fatalf("expected dangling link resolved to %q, got %q", dotfiles_path, got)
	}
	if err := Save(link_path, Defaults()); err != nil {
		t.Fatalf("Save through dangling link failed: %v", err)
	}
	info, err := os.Lstat(link_path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("Save replaced the dangling symlink with a regular file")
	}
	if _, err := os.Stat(dotfiles_path); err != nil {
		t.Fatalf("expected link target to be created: %v", err)
	}

	// A plain path with no symlink stays untouched.
	plain_path := filepath.Join(dir, "plain.yaml")
	if got := resolveSaveTarget(plain_path); got != plain_path {
		t.Fatalf("expected plain path unchanged, got %q", got)
	}
}

func TestLoadReasoningEffortPerModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `models:
  - provider: tuned
    model: claude-sonnet-4
    reasoning_effort: HIGH
  - provider: llamacpp
    model: local
    reasoning_effort: none
providers:
  tuned:
    base_url: http://127.0.0.1:7777/v1
  llamacpp:
    base_url: http://127.0.0.1:7777/v1
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Models[0].ReasoningEffort; got != "HIGH" {
		t.Fatalf("unexpected effort: %+v", cfg.Models[0])
	}
	if got := cfg.Models[1].ReasoningEffort; got != ReasoningEffortOff {
		t.Fatalf("opt-out model: %+v", cfg.Models[1])
	}

	normalized, ok := NormalizeReasoningEffort(" HIGH ")
	if !ok || normalized != ReasoningEffortHigh {
		t.Fatalf("normalize = %q (%v)", normalized, ok)
	}
	if _, ok := NormalizeReasoningEffort("turbo"); ok {
		t.Fatal("unknown effort accepted")
	}
	if value, ok := NormalizeReasoningEffort("  "); !ok || value != "" {
		t.Fatalf("blank effort = %q (%v); want unset", value, ok)
	}
}

// A value no provider understands would fail every request, so it is rejected
// when the config loads rather than on the first turn.
func TestLoadRejectsUnknownReasoningEffort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `models:
  - provider: tuned
    model: claude-sonnet-4
    reasoning_effort: turbo
providers:
  tuned:
    base_url: http://127.0.0.1:7777/v1
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected unknown reasoning_effort to be rejected")
	}
}

// Precedence runs narrow-to-wide: the profile's choice for that role, then its
// models list, then the top-level lists. A role never borrows the other role's
// effort, so one model can reason differently as orchestrator and as subagent.
func TestReasoningEffortForByRole(t *testing.T) {
	cfg := Config{
		Profiles: map[string]Profile{
			"work": {
				Models: []ModelChoice{
					{Provider: "openai", Model: "luna", ReasoningEffort: "minimal"},
				},
				Orchestrator: ModelChoice{
					Provider: "openai", Model: "luna", ReasoningEffort: "high",
				},
				Subagent: ModelChoice{
					Provider: "openai", Model: "luna", ReasoningEffort: "low",
				},
			},
		},
		Models: []ModelChoice{{Provider: "openai", Model: "luna", ReasoningEffort: "medium"}},
	}
	for _, tc := range []struct{ role, want string }{
		{RoleOrchestrator, "high"},
		{RoleSubagent, "low"},
	} {
		got := cfg.ReasoningEffortFor("work", tc.role, "openai", "luna")
		if got != tc.want {
			t.Errorf("%s effort = %q; want %q", tc.role, got, tc.want)
		}
	}
	// A model the profile names for neither role falls back to the top-level list.
	if got := cfg.ReasoningEffortFor("work", RoleSubagent, "openai", "other"); got != "" {
		t.Errorf("unconfigured model effort = %q; want empty", got)
	}
	// Another profile reads the global list, not "work"'s role choices.
	got := cfg.ReasoningEffortFor("personal", RoleOrchestrator, "openai", "luna")
	if got != "medium" {
		t.Errorf("other profile effort = %q; want medium", got)
	}
}

// A profile with no subagent of its own runs its orchestrator model, so it
// inherits that role's declaration rather than falling through to the globals.
func TestReasoningEffortForInheritedSubagent(t *testing.T) {
	cfg := Config{
		Profiles: map[string]Profile{
			"personal": {Orchestrator: ModelChoice{
				Provider: "hyper", Model: "prism-flash", ReasoningEffort: "high",
			}},
		},
	}
	got := cfg.ReasoningEffortFor("personal", RoleSubagent, "hyper", "prism-flash")
	if got != "high" {
		t.Fatalf("inherited subagent effort = %q; want high", got)
	}
}

// The wizard only picks models, so an edit must carry the model's existing
// effort forward instead of silently dropping it.
func TestWithProfileModelsPreservesReasoningEffort(t *testing.T) {
	cfg := Config{
		DefaultProfile: "personal",
		Profiles: map[string]Profile{
			"personal": {Orchestrator: ModelChoice{
				Provider: "hyper", Model: "claude-sonnet-4", ReasoningEffort: "low",
			}},
		},
		Providers: map[string]Provider{
			"hyper":  {BaseURL: "http://127.0.0.1:7777/v1"},
			"openai": {BaseURL: "http://127.0.0.1:7777/v1"},
		},
	}
	orch := ModelChoice{Provider: "hyper", Model: "claude-sonnet-4"}
	sub := ModelChoice{Provider: "openai", Model: "luna"}
	updated, err := cfg.WithProfileModels("personal", orch, sub)
	if err != nil {
		t.Fatal(err)
	}
	if got := updated.Profiles["personal"].Orchestrator.ReasoningEffort; got != "low" {
		t.Fatalf("orchestrator effort = %q; want low", got)
	}
	if got := updated.Profiles["personal"].Subagent.ReasoningEffort; got != "" {
		t.Fatalf("unrelated model gained effort %q", got)
	}
}

func TestLoadPromptCacheKeyOptIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `providers:
  llamacpp:
    base_url: http://127.0.0.1:7777/v1
    protocol: openai-responses
    prompt_cache_key: true
  unspecified:
    base_url: http://127.0.0.1:7777/v1
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Providers["llamacpp"].PromptCacheKey || cfg.Providers["unspecified"].PromptCacheKey {
		t.Fatalf("unexpected provider opt-ins: %+v", cfg.Providers)
	}
	for name, provider := range Defaults().Providers {
		if provider.PromptCacheKey {
			t.Errorf("default provider %q opted in", name)
		}
	}
}

// A project pins its verification surface in hex.yaml: which built-in checks
// run, and which language servers are started (or added).
func TestLoadVerifyAndLSPConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `
providers:
  llamacpp:
    base_url: http://127.0.0.1:7777/v1
verify:
  adapters:
    biome: false
    go vet: true
lsp:
  typescript-language-server:
    args: ["--stdio", "--log-level", "4"]
  jdtls:
    disabled: true
  pyright:
    command: pyright-langserver
    args: ["--stdio"]
    extensions: [".py"]
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	if switch_on, ok := cfg.Verify.Adapters["biome"]; !ok || switch_on {
		t.Fatalf("expected biome switched off, got %v", cfg.Verify.Adapters)
	}
	if !cfg.Verify.Adapters["go vet"] {
		t.Fatalf("expected go vet switched on, got %v", cfg.Verify.Adapters)
	}
	if got := cfg.LSP["typescript-language-server"].Args; len(got) != 3 {
		t.Fatalf("expected the server's args, got %v", got)
	}
	if !cfg.LSP["jdtls"].Disabled {
		t.Fatalf("expected jdtls disabled, got %+v", cfg.LSP["jdtls"])
	}
	pyright := cfg.LSP["pyright"]
	if pyright.Command != "pyright-langserver" || len(pyright.Extensions) != 1 ||
		pyright.Extensions[0] != ".py" {
		t.Fatalf("expected the added server, got %+v", pyright)
	}
}

// An empty verify: block changes nothing: every default stays as it was.
func TestLoadVerifyBlockIsOptional(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	if len(cfg.Verify.Adapters) != 0 || len(cfg.LSP) != 0 {
		t.Fatalf("expected no verification settings, got %+v %+v",
			cfg.Verify, cfg.LSP)
	}
}

func TestLoadRejectsBadLSPEntries(t *testing.T) {
	base := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	cases := map[string]string{
		"extension with no dot": "lsp:\n  pyright:\n    extensions: [py]\n",
		"empty server name":     "lsp:\n  \"\":\n    command: pyright-langserver\n",
		"empty extension":       "lsp:\n  pyright:\n    extensions: [\".\"]\n",
	}
	for name, lsp := range cases {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(base+lsp), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatalf("expected %q to be rejected", name)
		}
	}
}

// An entry may be as thin as disabled: true. The built-in table supplies the
// command, so turning a server off must not mean restating how to start it.
func TestLoadAcceptsADisabledServerWithNoCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n" +
		"lsp:\n  jdtls:\n    disabled: true\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("a disabled entry must load: %v", err)
	}
	if !cfg.LSP["jdtls"].Disabled {
		t.Fatalf("expected jdtls disabled, got %+v", cfg.LSP)
	}
}

// The lsp: block carries a server's documented settings: where its workspace
// root is, what environment it needs, what initialize gets, and how long it may
// take to publish.
func TestLoadLSPServerSettingsFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `
providers:
  llamacpp:
    base_url: http://127.0.0.1:7777/v1
lsp:
  typescript-language-server:
    root_markers: [tsconfig.json]
    env:
      NODE_OPTIONS: --max-old-space-size=4096
    init_options:
      typescript:
        tsserver:
          maxTsServerMemory: 4096
    timeout_ms: 30000
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	server := cfg.LSP["typescript-language-server"]
	if len(server.RootMarkers) != 1 || server.RootMarkers[0] != "tsconfig.json" {
		t.Fatalf("expected the root marker, got %v", server.RootMarkers)
	}
	if server.Env["NODE_OPTIONS"] != "--max-old-space-size=4096" {
		t.Fatalf("expected the env, got %v", server.Env)
	}
	if server.TimeoutMs != 30_000 {
		t.Fatalf("expected the timeout, got %d", server.TimeoutMs)
	}
	typescript, ok := server.InitOptions["typescript"].(map[string]any)
	if !ok || typescript["tsserver"] == nil {
		t.Fatalf("expected nested init_options, got %v", server.InitOptions)
	}
}

// A timeout past the ceiling is rejected rather than clamped: the wait sits in
// the turn's path, so a server that needs minutes is one to disable instead.
func TestLoadRejectsAnLSPServerTimeoutAboveCeiling(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	base := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	body := base + fmt.Sprintf(
		"lsp:\n  jdtls:\n    timeout_ms: %d\n", lsp_timeout_ms_max+1)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil ||
		!strings.Contains(err.Error(), "timeout_ms exceeds") {
		t.Fatalf("expected a timeout above the ceiling rejected, got err=%v", err)
	}
	body = base + fmt.Sprintf("lsp:\n  jdtls:\n    timeout_ms: %d\n", lsp_timeout_ms_max)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("the ceiling itself must load: %v", err)
	}
}

// verify.rules switches a heuristic rule off by name. A rule is a regex over
// lines, so a project whose language or style it reads badly can turn it off.
func TestLoadVerifyRulesConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := `
providers:
  llamacpp:
    base_url: http://127.0.0.1:7777/v1
verify:
  rules:
    function-length-max: false
    hoist-loop-invariant-if: false
    line-length-max: true
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	if cfg.Verify.Rules["function-length-max"] {
		t.Fatalf("expected function-length-max switched off, got %v", cfg.Verify.Rules)
	}
	if !cfg.Verify.Rules["line-length-max"] {
		t.Fatalf("expected line-length-max left on, got %v", cfg.Verify.Rules)
	}
}

// The budget rule is the workflow boundary. A project that cannot fit its
// blocks in a reviewable size cannot switch off the rule that says so.
func TestLoadRejectsSwitchingOffTheBudgetRule(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n" +
		"verify:\n  rules:\n    " + rule_diff_additions_max + ": false\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil ||
		!strings.Contains(err.Error(), rule_diff_additions_max) {
		t.Fatalf("expected the budget rule refused, got err=%v", err)
	}
}

// A provider endpoint on this machine is the one kind that is legitimately
// absent, so the catalog refresh has to be able to tell loopback from remote.
func TestProviderHasLoopbackEndpoint(t *testing.T) {
	for _, tc := range []struct {
		base_url string
		want     bool
	}{
		{"http://127.0.0.1:7777/v1", true},
		{"http://localhost:8080/v1", true},
		{"http://[::1]:7777/v1", true},
		{"https://api.openai.com/v1", false},
		{"https://hyper.charm.land/v1", false},
		{"http://192.168.1.5:7777/v1", false},
		{"", false},
		{"not a URL", false},
	} {
		provider := Provider{BaseURL: tc.base_url}
		if got := provider.HasLoopbackEndpoint(); got != tc.want {
			t.Fatalf("HasLoopbackEndpoint(%q) = %v; want %v", tc.base_url, got, tc.want)
		}
	}
}

// TestLoadAgentsConfig: the agents: block is opt-out plus additions, and an
// absent block leaves every default in place (load both files).
func TestLoadAgentsConfig(t *testing.T) {
	base := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(base), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	if cfg.Agents.Disabled || cfg.Agents.SkipConfigDir || cfg.Agents.SkipWorkDir ||
		len(cfg.Agents.Files) != 0 {
		t.Fatalf("expected no agents policy by default, got %+v", cfg.Agents)
	}

	body := base + `agents:
  skip_config_dir: true
  files: ["docs/AGENTS.md"]
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	if !cfg.Agents.SkipConfigDir || cfg.Agents.SkipWorkDir || cfg.Agents.Disabled {
		t.Fatalf("expected only the config-dir file switched off, got %+v", cfg.Agents)
	}
	if got := cfg.Agents.Files; len(got) != 1 || got[0] != "docs/AGENTS.md" {
		t.Fatalf("expected the extra instruction file, got %v", got)
	}

	body = base + "agents:\n  disabled: true\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	if !cfg.Agents.Disabled {
		t.Fatalf("expected agents disabled, got %+v", cfg.Agents)
	}
}

// TestLoadRejectsEmptyAgentsFileEntry: an empty path would resolve to the
// directory itself and be skipped silently, so it is refused instead.
func TestLoadRejectsEmptyAgentsFileEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n" +
		"agents:\n  files: [\"\"]\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("expected an empty agents.files entry to be rejected")
	}
}

func TestPathResolutionOrder(t *testing.T) {
	env := func(pairs map[string]string) func(string) string {
		return func(key string) string { return pairs[key] }
	}

	// HEX_CONFIG is the top override.
	got, err := Path(env(map[string]string{
		"HEX_CONFIG":      "/vault/hex.yaml",
		"XDG_CONFIG_HOME": "/xdg",
		"HOME":            "/home/mike",
	}))
	if err != nil || got != "/vault/hex.yaml" {
		t.Fatalf("HEX_CONFIG override: got %q, err=%v", got, err)
	}

	// XDG_CONFIG_HOME beats the home fallback, on every OS.
	got, err = Path(env(map[string]string{
		"XDG_CONFIG_HOME": "/xdg",
		"HOME":            "/home/mike",
	}))
	if err != nil || got != filepath.Join("/xdg", "hex", "config.yaml") {
		t.Fatalf("XDG_CONFIG_HOME: got %q, err=%v", got, err)
	}

	// Otherwise ~/.config/hex — on macOS too, not ~/Library/Application
	// Support. The config dir must not depend on the platform.
	got, err = Path(env(map[string]string{"HOME": "/Users/mike"}))
	if err != nil || got != filepath.Join("/Users/mike", ".config", "hex", "config.yaml") {
		t.Fatalf("~/.config fallback: got %q, err=%v", got, err)
	}
}

// An mcp entry is a URL and, at most, an allowlist. A server on an internal
// network needs no credential at all, and a typo in the url or an empty tool
// name fails at load rather than as a tool that silently never appears.
func TestLoadMCPEntries(t *testing.T) {
	base := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := base + "mcp:\n  grafana:\n    url: https://grafana-mcp.internal/mcp\n" +
		"    enabled_tools: [query_datasource, list_datasources]\n" +
		"    timeout_ms: 30000\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("valid mcp entry rejected: %v", err)
	}
	server, ok := cfg.MCP["grafana"]
	if !ok || server.URL != "https://grafana-mcp.internal/mcp" {
		t.Fatalf("unexpected server %+v", cfg.MCP)
	}
	if len(server.EnabledTools) != 2 || server.TimeoutMs != 30_000 {
		t.Fatalf("unexpected allowlist or timeout: %+v", server)
	}
}

func TestLoadRejectsBadMCPEntries(t *testing.T) {
	base := "providers:\n  llamacpp:\n    base_url: http://127.0.0.1:7777/v1\n"
	cases := map[string]string{
		"empty server name": "mcp:\n  \"\":\n    url: https://mcp.internal/mcp\n",
		"missing url":       "mcp:\n  grafana:\n    timeout_ms: 10\n",
		"empty tool name": "mcp:\n  grafana:\n    url: https://mcp.internal/mcp\n" +
			"    enabled_tools: [\"\"]\n",
		"header without env": "mcp:\n  grafana:\n    url: https://mcp.internal/mcp\n" +
			"    header_name: X-WEBAUTH-USER\n",
		"token and oauth": "mcp:\n  grafana:\n    url: https://mcp.internal/mcp\n" +
			"    token_env: TOKEN\n    oauth:\n      issuer: https://grafana.internal\n" +
			"      client_id_env: CLIENT_ID\n",
		"oauth with no endpoints": "mcp:\n  grafana:\n    url: https://mcp.internal/mcp\n" +
			"    oauth:\n      client_id_env: CLIENT_ID\n",
		"oauth with no client id": "mcp:\n  grafana:\n    url: https://mcp.internal/mcp\n" +
			"    oauth:\n      issuer: https://grafana.internal\n",
		"oauth public redirect": "mcp:\n  grafana:\n    url: https://mcp.internal/mcp\n" +
			"    oauth:\n      issuer: https://grafana.internal\n" +
			"      client_id_env: CLIENT_ID\n" +
			"      redirect_uri: https://grafana.internal/callback\n",
		"oauth scope with a space": "mcp:\n  grafana:\n    url: https://mcp.internal/mcp\n" +
			"    oauth:\n      issuer: https://grafana.internal\n      client_id_env: CLIENT_ID\n" +
			"      scopes: [\"a b\"]\n",
	}
	for name, mcp := range cases {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(base+mcp), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatalf("expected %q to be rejected", name)
		}
	}
}

// The oauth spec is built in one place, so the sign-in verb and the runtime
// resolve the same env vars and the same token cache.
func TestMCPOAuthSpecResolvesEnvAndCachePath(t *testing.T) {
	server := MCPServer{
		URL: "https://mcp.internal/mcp",
		OAuth: &MCPOAuth{
			Issuer:          "https://grafana.internal",
			ClientIDEnv:     "GRAFANA_MCP_CLIENT_ID",
			ClientSecretEnv: "GRAFANA_MCP_CLIENT_SECRET",
			Scopes:          []string{"openid", "mcp:read"},
		},
	}
	env := func(name string) string {
		return map[string]string{
			"GRAFANA_MCP_CLIENT_ID":     "hex-cli",
			"GRAFANA_MCP_CLIENT_SECRET": "shh",
		}[name]
	}
	spec, err := MCPOAuthSpec("grafana", server, "/var/lib/hex", env)
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	if spec.ClientID != "hex-cli" || spec.ClientSecret != "shh" {
		t.Fatalf("unexpected client %+v", spec)
	}
	if spec.TokenCachePath != "/var/lib/hex/mcp/grafana.json" {
		t.Fatalf("unexpected cache path %q", spec.TokenCachePath)
	}
	if spec.Issuer != "https://grafana.internal" || len(spec.Scopes) != 2 {
		t.Fatalf("unexpected issuer or scopes %+v", spec)
	}

	missing, err := MCPOAuthSpec(
		"grafana", server, "/var/lib/hex", func(string) string { return "" })
	if err == nil {
		t.Fatalf("expected a missing-env error, got spec %+v", missing)
	}
	var missing_env *MissingEnvError
	if !errors.As(err, &missing_env) || missing_env.Env != "GRAFANA_MCP_CLIENT_ID" {
		t.Fatalf("expected a MissingEnvError naming the variable, got %v", err)
	}

	spec, err = MCPOAuthSpec("grafana", MCPServer{URL: "x"}, "", env)
	if err != nil || spec != nil {
		t.Fatalf("a server with no oauth block must build no spec, got %+v %v", spec, err)
	}
}
