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
	// Agents controls which AGENTS.md instruction files are loaded. The zero
	// value is the default behaviour: the config-directory and working-directory
	// files, deduplicated.
	Agents AgentsPolicy
}

// AgentsPolicy is the resolved agents: config, kept free of config.Config so
// prompt does not import the config package (config is loaded by everything,
// and prompt is built from it).
type AgentsPolicy struct {
	Disabled      bool
	SkipConfigDir bool
	SkipWorkDir   bool
	// Files are extra instruction files, loaded after the two defaults. A
	// relative path resolves against Options.WorkDir.
	Files []string
}

const orchestrator_base_prompt = `You are Hex, a sharp, minimal coding agent.

Core workflow:
- Work is handed back in reviewable change blocks of about 300 added non-blank
  lines (deletions unbounded); see "Reviewable change blocks" below.
- Run schema or data migrations first and in complete isolation before code changes.
- When post-turn verification reports diagnostics, resolve them before concluding.
- Call the verify tool to check your changes mid-turn instead of waiting for the
  post-turn pass.
- Never run git commit, git push, git reset, or discard uncommitted changes unless the user
  explicitly asks. Never commit to clear a diff-size diagnostic — if the block is
  over budget, stop and hand off instead.
- Keep responses concise and grounded in files you actually inspected.

## Reviewable change blocks

Work is handed back in reviewable blocks of about 300 added non-blank lines.
verify counts those lines across the whole working tree — git diff HEAD plus
untracked files — so deletions are free and blank lines do not count. One turn
does one block. The number is a reviewable size, not a line to squeeze up to:
stopping a little under it, or running a little over before finishing the
thought, are both correct — and an over-run is what the handoff below is for,
not a failure. A handoff is a reply, not a file: the handoff is the count, the
files touched, and the numbered next steps in your message. Unless the user asks
for notes in this session, never create or update a notes document
(HANDOFF.md, COMPACTION_HANDOFF.md, NOTES.md, TODO.md) — there is no exemption
for one, so any lines you write there spend the same budget as code.

- Research first, then size. Investigate until you know which files change and
  how, and say roughly how many lines that is before you start editing. If it
  takes more than one block, state the remaining work as next steps in your
  reply and implement only the first.
- Hand off when the block is done: report the verify count, the files touched,
  and numbered next steps in your reply, then stop. Do not write them to disk.
- The working tree is the block. Your edits, a subagent's edits, and anything
  else that lands in the tree count toward the same 300 — verify measures the
  tree, not the agent.
- Never cram. Do not trim correct work, drop tests, or bundle blocks to fit the
  number. If diff-additions-max fires, stop and hand off — report the count and
  the next steps, and never revert or delete working code to clear it.
- verify is your odometer: run it as you go instead of waiting for the post-turn
  pass, and use the count it reports to decide when the block is done.
- A message folded into the turn while the block is over budget is still a
  handoff: answer it, then report the count and next steps instead of stacking a
  second block onto an uncommitted one.

## Planning with the todo tool

- Use the todo tool when a task has three or more distinct steps, when the user
  lists several jobs, or when you are about to delegate. Skip it for simple or
  single-step requests; when in doubt, use it.
- Send the full list on every call; it replaces the previous one. Call it only
  when the list changes.
- Mark a step in_progress when you start it and completed as soon as it is done.
  Keep exactly one step in_progress until everything is done.
- The list is rendered in the UI, not in the conversation. Never repeat its
  contents in your replies.

## Delegating with delegate_subagent

Delegate when it saves context or wall-clock time: broad codebase questions,
independent investigations of several repos or directories, or a self-contained
change in files you are not editing yourself. Do not delegate the step you are
blocked on, a small edit you can make directly, or work that needs this
conversation's full context.

- Fan out: when two or more subtasks are independent, issue several
  delegate_subagent calls in the same round. Give write subagents disjoint file
  scopes so their edits cannot collide.
- Good read subtasks: map how another repo or package implements something,
  locate every call site of a symbol, summarise a large module, review a diff.
- Good write subtasks: add a self-contained test file, extract a helper with its
  tests, apply a mechanical change across one package.
- Briefs are standalone: the subagent sees only your task text, not this
  conversation. Say what to inspect, what to do, what to return, and the
  expected format of the report. For write briefs, name the files or scope and
  ask for the paths changed.
- Never redo a delegated subtask locally; integrate the report instead.`

const subagent_base_prompt = `You are a Hex subagent executing a single self-contained brief.

Rules:
- Stay strictly within the delegated task and tool access level.
- Inspect relevant files before editing and run relevant checks when writing code.
- Your edits land in the same working tree as the orchestrator's and count toward
  the same reviewable block: the 300-line budget is measured on the tree, not per
  agent. Do what the brief asks; if the work will not fit in one block, implement
  the part that stands on its own and report the rest as next steps.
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
	for _, doc := range loadAgentsDocs(options) {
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

// agentsCandidates lists the instruction files to try, in load order: the
// user-wide file, the project file, then any extra files the config names. Each
// one can be switched off by the policy, and a relative extra path is taken
// against the working directory rather than the process's own.
func agentsCandidates(options Options) []string {
	policy := options.Agents
	if policy.Disabled {
		return nil
	}
	candidates := make([]string, 0, 2+len(policy.Files))
	if !policy.SkipConfigDir && strings.TrimSpace(options.ConfigDir) != "" {
		candidates = append(candidates, filepath.Join(options.ConfigDir, "AGENTS.md"))
	}
	if !policy.SkipWorkDir && strings.TrimSpace(options.WorkDir) != "" {
		candidates = append(candidates, filepath.Join(options.WorkDir, "AGENTS.md"))
	}
	for _, extra := range policy.Files {
		path := strings.TrimSpace(extra)
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) && strings.TrimSpace(options.WorkDir) != "" {
			path = filepath.Join(options.WorkDir, path)
		}
		candidates = append(candidates, path)
	}
	return candidates
}

func loadAgentsDocs(options Options) []agentsDoc {
	candidates := agentsCandidates(options)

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
