# Hex Tasks

Undone work, live-testing feedback, and future features. Completed items land
as `[x]` in the commit that finishes them and are dropped from this list.

## 1. Self-Verification & LLM Debugging

- [ ] **TUI <-> server bridge:** expose a control socket from `hex` (or attach
  TUI to `hex serve`) so an LLM can inspect live TUI frames.
- [ ] **Rolling frame history (`GET /frames`):** return the last N frames with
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

- [ ] **The "queued - will fold into the running turn" notice never clears.**
  `submitComposer` (internal/tui/app.go:498) sets it when `QueuePrompt` accepts a
  prompt, but `app.notice` is only cleared on the next non-queued submit,
  `esc`, `ctrl+c`, `ctrl+l`, or a slash command — never when the queue actually
  drains. The message lingers after the prompt has been folded into the turn and
  after the turn has ended, so it reads as if the message was ignored even
  though it was received (the folded prompt already renders inline as `↳ queued`,
  internal/tui/app.go:915, which makes the sticky notice pure noise). Fix:
  retire the notice when `Snapshot().QueuedPrompts` becomes empty, i.e. record
  that the current notice is the queue notice and clear it in `RenderRows`
  (or derive the row from state instead of storing it).

- [ ] **Explicit prompt cache markers:** verify Hyper support and measure cache
  hits with the existing session cache key. For providers that support explicit
  markers, mark the system prompt, tool definitions, and recent message
  boundaries; leave other providers unchanged.

- Diff/code display could be improved, no syntax highlighting at the moment and
  the background green/reds aren't the best colors (red actually looks
  reddy/blue/brown kinda thing. We DO have syntax highlighting if the LLM
  responds with a code block though so I can see the chroma dep we have is at
  least being used somewhere.
- Would also be nice to be able to click to show/hide outputs from other
  commands like bash so I can investigate the results if they fail etc
- Are we even reading AGENTS.md? I almost don't want to but should probably at
  least be configurable (following pyramid)
- also we get some weird bg colouring on the line between the thinking/animation
  line and the conversation output.. seems to be 2 chunks of bg color blocks
  that changes (although I don't know why there are 2 non-bg blocks in the line
  or what decides which position they end up in)
  - **fixed** by the terminal column-width service (`internal/tui/width.go`).
    Root cause:
    `visibleWidth` and every pad site counted **runes, not terminal columns**,
    so one 2-column glyph (`💎`, `｜`, `⏳`, `✅`, CJK) made a surface-box row one
    column too wide, the terminal autowrapped, and
    `screenDiffer.BuildPatch`'s one-row-per-cursor-move assumption broke —
    leaving stale background cells on the row above. The same rune counting hit
    the thinking box, code-fence pad, diff row pad, picker row, ctrl-c bar,
    modal rows, composer wrap and mouse-drag selection.
  - Needs a live re-check in a real terminal to confirm the seam row is clean;
    the Go-level frame invariants (`frame_width_test.go`) now assert every
    background-painted row is exactly the terminal width and every row at most.
- really long sessions lag when scrolling.
- generally (and the first part of this todo is to work with the user) I want to
  make the UI much better to use really improve the UX when using hex, some use
  cases come to mind:
  - switching between providers when we run out of credits (and tracking credit
    usage across providers I am auth'd with)
  - moving between sessions
  - generally opening a modal and being able to change "stuff" (I don't feel
    like I can yet do much in hex besides the core workflow)
- newlines from user messages aren't printed in conversation history
- **context-token accounting is wrong: the guard and the status bar disagree.**
  Session `dceb456f7ce9dcd7` died with `session context limit reached (128586
  estimated tokens; limit 128000)` while the status bar showed only `83.5k`.
  - **fixed** — both causes were real and are addressed:
    1. `EstimateMessageTokens` charged `len(msg.Thinking)`, but neither encoder
       replays reasoning text, so the guard billed ~63k tokens for content that
       is never transmitted. Thinking is no longer counted, and
       `provider.EstimateRequestTokens` now measures a whole request the way the
       encoders emit it (system prompt + transcript + tool specs).
    2. The status bar read `total_tokens` (`prompt + completion`) while the guard
       counted prompt bytes, so the two numbers could never agree. Both now use
       one definition — the prompt-side count — via `provider.PromptTokens`.
    `SessionUsage` also gained `AnchorTokens`/`AnchorEntries`: the readout is the
    provider's count for the last request plus a local estimate of entries
    appended since, kept as a high-water mark, so it can no longer fall
    mid-session (a provider that omits reasoning tokens, or the partial usage
    delta applied before the assistant entry existed, used to pull it down).
  - Still open: `boundToolOutput` truncates tool output to 16 KiB before it is
    stored (and therefore before it is ever replayed), so long tool output is
    silently dropped from the model's view — worth revisiting when reconciling
    what the model actually saw against the transcript.
- Look at compaction and also my context limit, to me 100k is more than enough
  but sometimes I do go over and I want to do some research in this area
- todos should be on the right hand side, also generally we have too much in the
  status bar now so need to re-think it's presentation (i.e cache hits etc)
- Occassionally getting 401 invalid token: token has invalid claims: token is
  expired.
- suspect our verification step or something is eating a ton of context, have a
  look at previous sessions to figure out what is and address it.
- also general review of the last few sessions and see what LLMs get confused on
  in this harness.
