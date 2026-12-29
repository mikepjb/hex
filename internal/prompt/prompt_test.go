package prompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildPromptsLoadAndDedupeAgentsMD(t *testing.T) {
	config_dir := t.TempDir()
	work_dir := t.TempDir()

	if err := os.WriteFile(
		filepath.Join(config_dir, "AGENTS.md"),
		[]byte("user rule: be concise"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(work_dir, "AGENTS.md"),
		[]byte("project rule: run go test"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	orch := BuildOrchestratorPrompt(Options{
		ConfigDir:    config_dir,
		WorkDir:      work_dir,
		CustomPrompt: "custom directive",
	})
	if !strings.Contains(orch, "delegate_subagent") ||
		!strings.Contains(orch, "user rule: be concise") ||
		!strings.Contains(orch, "project rule: run go test") ||
		!strings.Contains(orch, "custom directive") {
		t.Fatalf("orchestrator prompt missing expected sections:\n%s", orch)
	}

	sub := BuildSubagentPrompt(Options{ConfigDir: config_dir, WorkDir: work_dir})
	if !strings.Contains(sub, "report tool") || strings.Contains(sub, "delegate_subagent") {
		t.Fatalf("unexpected subagent prompt:\n%s", sub)
	}

	// Same path for config_dir and work_dir must only inject AGENTS.md once.
	deduped := BuildOrchestratorPrompt(Options{ConfigDir: config_dir, WorkDir: config_dir})
	if strings.Count(deduped, "user rule: be concise") != 1 {
		t.Fatalf("expected deduplicated AGENTS.md, got:\n%s", deduped)
	}
}

func TestOrchestratorPromptTeachesPlanningAndDelegation(t *testing.T) {
	orch := BuildOrchestratorPrompt(Options{})
	for _, want := range []string{
		"## Reviewable change blocks",
		"## Planning with the todo tool",
		"## Delegating with delegate_subagent",
		"exactly one step in_progress",
		"numbered next steps",
		"Never cram",
		"folded into the turn while the block is over budget",
		"A handoff is a reply, not a file",
		"never create or update a notes document",
	} {
		if !strings.Contains(orch, want) {
			t.Fatalf("orchestrator prompt missing %q", want)
		}
	}
	sub := BuildSubagentPrompt(Options{})
	if strings.Contains(sub, "delegate_subagent") || strings.Contains(sub, "todo tool") {
		t.Fatalf("subagent prompt should stay delegation-free:\n%s", sub)
	}
	if !strings.Contains(sub, "300-line budget is measured on the tree") {
		t.Fatalf("subagent prompt missing shared block budget:\n%s", sub)
	}
}

// writeAgentsFile writes one AGENTS.md and returns its directory.
func writeAgentsFile(t *testing.T, dir string, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestAgentsLoadingIsConfigurable: the two default instruction files can each
// be switched off, the whole load can be switched off, and an extra file can be
// added. The zero policy must behave exactly as it did before the switch
// existed, so a config that says nothing loads both files.
func TestAgentsLoadingIsConfigurable(t *testing.T) {
	config_dir := t.TempDir()
	work_dir := t.TempDir()
	writeAgentsFile(t, config_dir, "user rule: be concise")
	writeAgentsFile(t, work_dir, "project rule: run go test")

	base := Options{ConfigDir: config_dir, WorkDir: work_dir}
	if prompt := BuildOrchestratorPrompt(base); !strings.Contains(prompt, "user rule") ||
		!strings.Contains(prompt, "project rule") {
		t.Fatalf("the zero policy must load both files:\n%s", prompt)
	}

	skip_user := base
	skip_user.Agents = AgentsPolicy{SkipConfigDir: true}
	prompt := BuildOrchestratorPrompt(skip_user)
	if strings.Contains(prompt, "user rule") || !strings.Contains(prompt, "project rule") {
		t.Fatalf("skip_config_dir must drop only the user file:\n%s", prompt)
	}

	skip_project := base
	skip_project.Agents = AgentsPolicy{SkipWorkDir: true}
	prompt = BuildOrchestratorPrompt(skip_project)
	if !strings.Contains(prompt, "user rule") || strings.Contains(prompt, "project rule") {
		t.Fatalf("skip_work_dir must drop only the project file:\n%s", prompt)
	}

	disabled := base
	disabled.Agents = AgentsPolicy{Disabled: true}
	prompt = BuildOrchestratorPrompt(disabled)
	if strings.Contains(prompt, "user rule") || strings.Contains(prompt, "project rule") {
		t.Fatalf("disabled must load nothing:\n%s", prompt)
	}
}

// TestAgentsExtraFilesLoadAndResolveRelative: an extra file is loaded after the
// defaults, a relative path is taken against the working directory, and a
// duplicate of a default is not injected twice.
func TestAgentsExtraFilesLoadAndResolveRelative(t *testing.T) {
	config_dir := t.TempDir()
	work_dir := t.TempDir()
	writeAgentsFile(t, work_dir, "project rule: run go test")
	extra_dir := filepath.Join(work_dir, "docs")
	if err := os.MkdirAll(extra_dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(extra_dir, "REVIEW.md"),
		[]byte("extra rule: two reviewers"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	prompt := BuildOrchestratorPrompt(Options{
		ConfigDir: config_dir,
		WorkDir:   work_dir,
		Agents: AgentsPolicy{
			Files: []string{"docs/REVIEW.md", filepath.Join(work_dir, "AGENTS.md")},
		},
	})
	if !strings.Contains(prompt, "extra rule: two reviewers") {
		t.Fatalf("expected the extra file to load:\n%s", prompt)
	}
	if got := strings.Count(prompt, "project rule: run go test"); got != 1 {
		t.Fatalf("a listed default must not be injected twice, got %d copies", got)
	}
	if !strings.Contains(prompt, "docs/REVIEW.md") {
		t.Fatalf("expected the resolved extra path in the section tag:\n%s", prompt)
	}
}
