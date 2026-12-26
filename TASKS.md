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
- hex sometimes gets confused about the 300 insertions limit and tries to cram
  stuff in there whereas the behaviour I want is to instead breakdown the
  current work into <300 insertions chunks. The primary reason for this is
  reducing how much there is to review at one time. We shouldn't be trying to
  cram stuff.
  - **the gate is unbeatable mid-task, surfaced by the terminal column-width
    step.** That step was planned as four blocks (A–D) and shipped ~900 added
    lines; the gate then reported
    `diff-additions-max: added 902 non-blank lines (max 300)` on every
    verification pass for three consecutive sessions. The work was finished and
    correct throughout — the diagnostic was simply not satisfiable without
    committing or reverting.
  - root cause: the gate counts added non-blank lines across the **whole working
    tree** (`verify.CollectDiff`), while the rule is written **per block** ("a
    reviewable change block has at most 300 added non-blank lines"). Those only
    agree when there is exactly one uncommitted block on top of HEAD. Work that
    spans several blocks accumulates and the only exits are commit or revert.
    `AdditionsMax` is hard-wired in `verify.DefaultOptions`
    (internal/verify/types.go:56) with no config override, so `hex verify` and
    `make check` fail for the entire multi-block task however well the work is
    partitioned. The rule's own rationale is about review size — the user
    shouldn't have to review more than 300 lines at once — which is a property
    of the commit/PR boundary, not of the working tree.
  - second, quieter failure mode: the blocks were planned up front but
    implemented all at once and verified only at the end, so the gate gave no
    signal until the situation was unfixable. Nothing in the loop forces the
    one-block-at-a-time discipline the rule describes, and a hard gate that
    can't be satisfied mid-task trains the agent to ignore it, poisoning the
    rule for the cases where it does matter.
  - options: (1) scope the diff to since the last commit rather than since HEAD
    — simple, but silently passes a 900-line single commit; (2) **preferred** —
    keep the count but treat a commit as the block boundary, i.e. implement one
    block, verify, commit, then ask before starting the next, so verify only
    ever measures the residual; (3) keep 300 as a warning and make a much higher
    ceiling (e.g. 900) the hard failure; (4) make `AdditionsMax` configurable
    (see section 3) so a repo can opt into 300 while long tasks raise it
    deliberately.
  - the last step was resolved by hand: the work was committed as seven
    per-block commits, each ≤251 added lines and each building and passing
    tests in isolation, after which `hex verify` reported clean.
- newlines from user messages aren't printed in conversation history
- **context-token accounting is wrong: the guard and the status bar disagree.**
  Session `dceb456f7ce9dcd7` died with `session context limit reached (128586
  estimated tokens; limit 128000)` while the status bar showed only `83.5k`.
  Two separate causes, both real:
  1. `streamOneRound` (internal/engine/engine.go:635) estimates the next request
     with `provider.EstimateTotalTokens(buildProviderMessages(...))`, which
     **includes `Entry.Thinking`** (`EstimateMessageTokens` counts
     `len(msg.Thinking)`). Neither `encodeCompatRequest` nor
     `encodeResponsesRequest` sends thinking back to the provider — there is no
     `reasoning_content` field on `compatMessage`, and the responses encoder
     drops `msg.Thinking` entirely. Replaying that session: the guard estimate
     is ~123.9k *with* thinking vs ~61.2k *without*, i.e. the guard charges
     ~63k tokens for content that is never transmitted, and trips the limit
     early. Fix: estimate from what the encoder actually emits (or add an
     encoder-side token estimate) rather than from `Entry` structs.
  2. `Usage.ContextTokens` (the status bar readout) comes straight from the
     provider's `total_tokens` (`recordUsageLocked`,
     internal/engine/engine.go:832) — which for openai-compat is
     `prompt_tokens + completion_tokens`, and for some providers excludes
     reasoning tokens. So the two numbers measure different things and can
     never be compared directly. Decide on one definition of "context used"
     (recommended: the provider's prompt-side count of the last request, since
     that is what the window actually charges) and use it for both the guard
     and the status bar; only fall back to a local estimate when the provider
     reports nothing.
  - Related: `boundToolOutput` truncates tool output to 16 KiB before it is
    stored, so the session file understates what the model saw — worth keeping
    in mind when reconciling counts.
- Look at compaction and also my context limit, to me 100k is more than enough
  but sometimes I do go over and I want to do some research in this area
- todos should be on the right hand side, also generally we have too much in the
  status bar now so need to re-think it's presentation (i.e cache hits etc)
- Seems hex still poses issues for LLMs understanding the 300 reviewable block
  where it generates in excess of that i.e 800 lines and is also told not to
  commit. We need a solution for this. Do we say that committing in those chunks
  is fine and then do 1 PR per commit (human action) or instead get the LLM to
  propose a 300 insertions sized step toward achieving the goal, leaving behind
  next steps? I think probably the latter is better.
  - folded into the fuller entry on the 300-insertion limit above; the
    "propose a 300-line step, leave next steps behind" instinct there matches
    option (2), implementing and committing one block at a time.
