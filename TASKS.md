# Hex Tasks

Undone work, live-testing feedback, and future features. Completed items land
as `[x]` in the commit that finishes them and are dropped from this list.

## 1. Self-Verification & LLM Debugging (`PLAN.md` Step 11)

- [ ] **TUI <-> server bridge:** expose a control socket from `hex` (or attach
  TUI to `hex serve`) so an LLM can inspect live TUI frames.
- [ ] **Rolling frame history (`GET /frames`):** return the last N frames with
  structured rects, plain-text lines, and per-row visible widths to catch UI
  jank without vision.
- [ ] **TUI input & resize commands:** `send_key`, `type_text`, and `resize`
  over `/command` to reproduce rendering bugs deterministically.

## 2. Verification Adapters & Extensibility (`PLAN.md` Steps 10 & 12)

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
- newlines from user messages aren't printed in conversation history
