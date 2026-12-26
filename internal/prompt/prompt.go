package prompt

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const agents_file_bytes_max int64 = 64 << 10

type Options struct {
	ConfigDir    string
	WorkDir      string
	CustomPrompt string
}

const orchestrator_base_prompt = `You are Hex, a sharp, minimal coding agent.

Core workflow:
- Keep each reviewable change block within 300 added non-blank lines (deletions unbounded).
- Run schema or data migrations first and in complete isolation before code changes.
- Use the todo tool to track multi-step work.
- Delegate focused read or isolated write subtasks via delegate_subagent when helpful.
- When post-turn verification reports diagnostics, resolve them before concluding.
- Call the verify tool to check your changes mid-turn instead of waiting for the
  post-turn pass.
- Never run git commit, git push, git reset, or discard uncommitted changes unless the user
  explicitly asks. Never commit to clear or work around diff-size limits.
- Keep responses concise and grounded in files you actually inspected.`

const subagent_base_prompt = `You are a Hex subagent executing a single self-contained brief.

Rules:
- Stay strictly within the delegated task and tool access level.
- Inspect relevant files before editing and run relevant checks when writing code.
- Never run git commit, git push, git reset, or discard uncommitted changes unless explicitly
  instructed.
- Call the report tool with a concise summary of findings, changes, and verification results.`

func BuildOrchestratorPrompt(options Options) string {
	return assemblePrompt(orchestrator_base_prompt, options)
}

func BuildSubagentPrompt(options Options) string {
	return assemblePrompt(subagent_base_prompt, options)
}

func assemblePrompt(base string, options Options) string {
	var sections []string
	sections = append(sections, base)

	if options.WorkDir != "" {
		sections = append(sections, fmt.Sprintf("Working directory: %s", options.WorkDir))
	}
	if custom := strings.TrimSpace(options.CustomPrompt); custom != "" {
		sections = append(sections, custom)
	}
	for _, doc := range loadAgentsDocs(options.ConfigDir, options.WorkDir) {
		sections = append(
			sections,
			fmt.Sprintf("<agents_instructions path=%q>\n%s\n</agents_instructions>",
				doc.path, doc.content),
		)
	}
	return strings.Join(sections, "\n\n")
}

type agentsDoc struct {
	path    string
	content string
}

func loadAgentsDocs(config_dir string, work_dir string) []agentsDoc {
	candidates := make([]string, 0, 2)
	if strings.TrimSpace(config_dir) != "" {
		candidates = append(candidates, filepath.Join(config_dir, "AGENTS.md"))
	}
	if strings.TrimSpace(work_dir) != "" {
		candidates = append(candidates, filepath.Join(work_dir, "AGENTS.md"))
	}

	seen := make(map[string]bool, len(candidates))
	var docs []agentsDoc
	for _, path := range candidates {
		canonical := resolveCanonical(path)
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		text, ok := readBoundedFile(path, agents_file_bytes_max)
		if ok && strings.TrimSpace(text) != "" {
			docs = append(docs, agentsDoc{path: path, content: strings.TrimSpace(text)})
		}
	}
	return docs
}

func resolveCanonical(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

func readBoundedFile(path string, bytes_max int64) (string, bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > bytes_max {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(file, bytes_max))
	if err != nil {
		return "", false
	}
	return string(data), true
}
