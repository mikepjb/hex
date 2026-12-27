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
