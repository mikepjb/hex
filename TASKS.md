# Hex Tasks

Undone work, live-testing feedback, and future features. Completed items land
as `[x]` in the commit that finishes them and are dropped from this list.

## 1. Self-Verification & LLM Debugging

- [x] **TUI <-> server bridge:** expose a control socket from `hex` (or attach
  TUI to `hex serve`) so an LLM can inspect live TUI frames.
- [x] **Rolling frame history (`GET /frames`):** return the last N frames with
  structured rects, plain-text lines, and per-row visible widths to catch UI
  jank without vision.
- [ ] **TUI input & resize commands:** `send_key`, `type_text`, and `resize`
  over `/command` to reproduce rendering bugs deterministically.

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

## 4. Misc/Extras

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

- Diff/code display could be improved, no syntax highlighting at the moment and
  the background green/reds aren't the best colors (red actually looks
  reddy/blue/brown kinda thing. We DO have syntax highlighting if the LLM
  responds with a code block though so I can see the chroma dep we have is at
  least being used somewhere.
- Would also be nice to be able to click to show/hide outputs from other
  commands like bash so I can investigate the results if they fail etc
- Consider making `AGENTS.md` loading configurable. Hex already loads it from
  the configuration and working directories.
- Recheck in a real terminal that the seam above the animation row has no stale
  background colors after the terminal column-width fix.
- really long sessions lag when scrolling.
- generally (and the first part of this todo is to work with the user) I want to
  make the UI much better to use really improve the UX when using hex, some use
  cases come to mind:
  - switching between providers when we run out of credits (and tracking credit
    usage across providers I am auth'd with)
  - moving between sessions
  - generally opening a modal and being able to change "stuff" (I don't feel
    like I can yet do much in hex besides the core workflow)
- Evaluate whether a 100k configured context limit is enough in practice now
  that Hex compacts older turns into a checkpoint.
- todos should be on the right hand side, also generally we have too much in the
  status bar now so need to re-think it's presentation (cost and cache hit/miss
  are gone as of dfbbd36, needs another pass)
- Occassionally getting 401 invalid token: token has invalid claims: token is
  expired.
- suspect our verification step or something is eating a ton of context, have a
  look at previous sessions to figure out what is and address it.
- also general review of the last few sessions and see what LLMs get confused on
  in this harness.
- consider adding some kind of worktree setup so you can run multiple sessions
  on the same project without them intefering with each other.
- add a tool call or /skill to raise a draft PR with specific requirements about
  what is said/raised
- need to be able to recover from those ocassional 401 token.. something errors
