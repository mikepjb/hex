# Hex Tasks

Undone work, live-testing feedback, and future features. Completed items land
as `[x]` in the commit that finishes them and are dropped from this list.

## 1. Self-Verification & LLM Debugging

Nothing open: the control socket, `GET /frames`, and `send_key` / `type_text` /
`resize` over `/command` have all landed.

## 2. Verification Adapters & Extensibility

- [ ] **Tier 1/2 language verification adapters:** Go (`gofmt`, `go vet`,
  `golangci-lint --new-from-rev=HEAD`, optional `go/analysis`), TS/JS
  (`prettier`, `tsc`, `eslint`), Java (`google-java-format`, Checkstyle/Error
  Prone), Zig (`zig fmt`, `zig build test`, optional `std.zig.Ast`).
- [ ] **Optional persistent LSP sessions:** `gopls`, `tsserver`, `jdtls`, `zls`
  with one-shot fallback. (we have a jdtlsw wrapper in ~/src/shell that does a
  better job and loads lombok which is pretty much a given in all projects I've
  worked on so extra investigation to see what we can do here)
- [ ] **Extensible project-specific verification harness:** allow individual
  repos (e.g. a release-invariant-heavy service) to plug domain-specific release/invariant
  checks into Hex's verification loop.

## 3. Future Sandbox & Ruleset Features

- [ ] **Configurable `bash` outbound network allowlist** (domain/host allowlist
  enforced inside the sandbox).
- [ ] **Configurable rulesets / modes** (e.g. toggling bounded 300-line
  enforcement vs. unrestricted mode).

## 4. Limits & Budgets

- [ ] **Raise the tool-round and context ceilings, possibly to 256k:** both are
  currently hard-capped in two places — `internal/config/config.go`
  (`tool_rounds_max = 256`, `context_tokens_default = context_tokens_max =
  128_000`) and `internal/engine/types.go` (`context_tokens_max = 128_000`,
  `tool_rounds_default = 128`) — so the config ceiling and the engine guard have
  to move together. Investigate what the real ceilings should be for the models
  in use (a 256k context window, and whether `tool_rounds_max` should exceed
  256 rounds), how many rounds and tokens a long turn actually needs when
  subagents share the same `Limits`, and what the rest of the stack does once
  the ceiling is higher: compaction fires at `context_max` with the checkpoint
  itself capped at `context_max/8` (max 1024 tokens), and the status bar and
  session `ContextWindow` both report `context_max`. Decide whether these stay
  hard ceilings or become per-profile / per-model values.

## 5. Misc/Extras

- [ ] **Set reasoning effort explicitly:** choose a default per supported model,
  allow overrides, and send the selected effort in provider requests. Verify
  that unsupported models still work.
- [ ] **Benchmark Hex against Crush and Codex:** run the same repeatable task
  that requires tool calls, matching the model, endpoint, and reasoning effort
  where possible. Compare cold and warm cache reads and hit rates, input and
  output tokens, reasoning tokens where reported, model rounds, tool calls,
  wall-clock time, and task success. Record configuration differences.
- [ ] **Explicit prompt cache markers:** confirm Hyper support before considering
  markers. The existing setup reported a 97.38% prompt-token hit rate in sessions
  that reported cache metrics.
- [ ] **Diff/code display could be improved:** no syntax highlighting at the
  moment and the background green/reds aren't the best colors (red actually
  looks reddy/blue/brown kinda thing). Syntax highlighting does exist when the
  LLM responds with a code block, so the chroma dep is being used somewhere.
- [ ] **Consider making `AGENTS.md` loading configurable.** Hex already loads it
  from the configuration and working directories.
- [ ] **Recheck the animation-row seam in a real terminal:** confirm it has no
  stale background colors after the terminal column-width fix.
- [ ] **Really long sessions lag when scrolling.**
- [ ] **Improve the UX generally** (and the first part of this is to work with
  the user):
  - switching between providers when we run out of credits, and tracking credit
    usage across the providers I'm auth'd with
  - moving between sessions
  - opening a modal and being able to change "stuff" (I don't feel like I can
    yet do much in hex besides the core workflow)
- [ ] **Evaluate whether a 100k configured context limit is enough in practice**
  now that Hex compacts older turns into a checkpoint.
- [ ] **Rethink the status bar:** todos should be on the right-hand side, and
  there's too much in the status bar now (needs another pass).
- [ ] **Find what is eating context:** suspect the verification step or something
  nearby; look at previous sessions to figure out what and address it.
- [ ] **Review the last few sessions** and see what LLMs get confused on in this
  harness.
- [ ] **Consider a worktree setup** so multiple sessions can run on the same
  project without interfering with each other.
  - should also have a worktree alias in my ~/.bashrc so I can at least view
    current worktrees so they are more accessible incase I want to have a look.
  - upon completing the work/session closes the worktree gets moved back into
    the branch it branched from? that would be epic/very good.
- [ ] **Add a tool call or `/skill` to raise a draft PR** with specific
  requirements about what is said/raised.
- [ ] **401 handling still open after 8826155:** refresh-and-replay now covers a
  401 on the request, but a 401 on a streaming response body is not handled, and
  a failed refresh should surface a distinct "refresh failed, sign in again"
  message.
