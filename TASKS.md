# Hex Tasks

Undone work, live-testing feedback, and future features.

## 1. Immediate UX & TUI Feedback

- [x] **Multiline composer input (`Ctrl+J` + growing input box)**
  - `Ctrl+J` (and `Alt+Enter`) inserts a newline; composer expands up to 6 rows.
- [x] **Visible cursor when window is focused**
  - Positions terminal cursor in composer when focused and hides on focus-out
    via DEC focus reporting (`\x1b[?1004h`).
- [x] **Re-evaluate removing the sidebar (`Ctrl+O`)**
  - Removed the sidebar; tasks and settings moved to clean modals (`/tasks`,
    `Alt+M`, `Alt+S`).
- [x] **Provider OAuth / device login & settings/model switcher modals**
  - Implemented Hyper device auth + OpenAI OAuth PKCE with token refresh in
    `internal/auth` (`hex auth login|set|status` backed by `0600` `auth.json`),
    plus `Alt+M` model switcher and `Alt+S` settings/provider status modals.
- [x] **Usage & setup documentation**
  - Added single-page `USAGE.md` covering all Hex features.
- [x] **Input history, soft-wrapping composer, and readline keybindings**
  - `Up`/`Down` and `Ctrl+P`/`Ctrl+N` cycle persisted prompt history
    (`<data_dir>/history.txt`) with draft preservation; the composer wraps by
    terminal width instead of truncating, and bash/readline kills (`Ctrl+W`,
    `Ctrl+U`, `Ctrl+K`, `Alt+D`, `Ctrl+Y`, `Alt+B`/`Alt+F`) work.

## 2. Self-Verification & LLM Debugging (`PLAN.md` Step 11)

- [ ] **TUI <-> server bridge:** expose a control socket from `hex` (or attach
  TUI to `hex serve`) so an LLM can inspect live TUI frames.
- [ ] **Rolling frame history (`GET /frames`):** return the last N frames with
  structured rects, plain-text lines, and per-row visible widths to catch UI
  jank without vision.
- [ ] **TUI input & resize commands:** `send_key`, `type_text`, and `resize`
  over `/command` to reproduce rendering bugs deterministically.
- [x] **Verification & event ring buffer:** expose latest `verify.Report` and
  recent engine/provider/tool events on `/state` or `GET /events`.
  - `StateSnapshot.last_verify` plus `GET /events` returning the last 256
    non-streaming events (`sequence`, `time`, `kind`, `detail`).
- [ ] **LLM-triggered verification:** the model can't verify on demand mid-turn
  (it asked if `hex verify` exists). Expose the verifier as a chat tool, or add
  a `hex verify` CLI/slash command over the same verifier.

## 3. Verification Adapters & Extensibility (`PLAN.md` Steps 10 & 12)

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

## 4. Future Sandbox & Ruleset Features

- [ ] **Configurable `bash` outbound network allowlist** (domain/host allowlist
  enforced inside the sandbox).
- [ ] **Configurable rulesets / modes** (e.g. toggling bounded 300-line
  enforcement vs. unrestricted mode).

## 5. Misc/Extras

- Diff/code display could be improved, no syntax highlighting at the moment and
  the background green/reds aren't the best colors (red actually looks
  reddy/blue/brown kinda thing. We DO have syntax highlighting if the LLM
  responds with a code block though so I can see the chroma dep we have is at
  least being used somewhere.
- Would also be nice to be able to click to show/hide outputs from other
  commands like bash so I can investigate the results if they fail etc
- Are we even reading AGENTS.md? I almost don't want to but should probably at
  least be configurable (following pyramid)
- [x] submit messages while the LLM is working (queued prompts fold into the
  running turn at the next tool round boundary, or start a fresh turn once it
  finishes; Ctrl+C / Cancel clears the queue along with the turn)
- also we get some weird bg colouring on the line between the thinking/animation
  line and the conversation output.. seems to be 2 chunks of bg color blocks
  that changes (although I don't know why there are 2 non-bg blocks in the line
  or what decides which position they end up in)
- really long sessions lag when scrolling.
