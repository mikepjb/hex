# Hex Tasks

Undone work, live-testing feedback, and future features.

## 1. Immediate UX & TUI Feedback

- [ ] **Multiline composer input (`Ctrl+J` + growing input box)**
  - `Ctrl+J` (and `Alt+Enter`) should insert a newline in the composer.
  - Composer area should expand vertically (up to a bounded max height) and
    render wrapped/multiline text instead of truncating to a single line.
- [ ] **Visible cursor when window is focused**
  - Position and show the terminal cursor at the active composer column/row
    when focused; use terminal focus events (`\x1b[?1004h`, focus-in/out) so
    the cursor hides when the window loses focus.
- [ ] **Re-evaluate removing the sidebar (`Ctrl+O`)**
  - Likely drop the sidebar to keep the TUI minimal; surface active tasks and
    session switching via lightweight overlays/slash commands instead.
- [ ] **Provider OAuth / device login & settings/model switcher modals**
  - Port OAuth / device-code login flows from `~/src/go-hex` (Hyper device
    auth + OpenAI/ChatGPT OAuth PKCE with token refresh) stored inside the
    encrypted `auth.enc` vault (`hex auth login|set|status|unlock`).
  - Add interactive modal(s) (`Ctrl+M` model switcher, `Ctrl+;` providers &
    settings status) filtered to the active profile.
- [ ] **Usage & setup documentation**
  - Concise guide covering `config.yaml` profiles, connecting each provider
    (`llamacpp`, `openai`, `hyper`, `google`), unlocking `auth.enc`, keybindings,
    slash commands, `hex serve`, and `hex schedule`.

## 2. Self-Verification & LLM Debugging (`PLAN.md` Step 11)

- [ ] **TUI <-> server bridge:** expose a control socket from `hex` (or attach
  TUI to `hex serve`) so an LLM can inspect live TUI frames.
- [ ] **Rolling frame history (`GET /frames`):** return the last N frames with
  structured rects, plain-text lines, and per-row visible widths to catch UI
  jank without vision.
- [ ] **TUI input & resize commands:** `send_key`, `type_text`, and `resize`
  over `/command` to reproduce rendering bugs deterministically.
- [ ] **Verification & event ring buffer:** expose latest `verify.Report` and
  recent engine/provider/tool events on `/state` or `GET /events`.

## 3. Verification Adapters & Extensibility (`PLAN.md` Steps 10 & 12)

- [ ] **Tier 1/2 language verification adapters:** Go (`gofmt`, `go vet`,
  `golangci-lint --new-from-rev=HEAD`, optional `go/analysis`), TS/JS
  (`prettier`, `tsc`, `eslint`), Java (`google-java-format`, Checkstyle/Error
  Prone), Zig (`zig fmt`, `zig build test`, optional `std.zig.Ast`).
- [ ] **Optional persistent LSP sessions:** `gopls`, `tsserver`, `jdtls`, `zls`
  with one-shot fallback.
- [ ] **Extensible project-specific verification harness:** allow individual
  repos (e.g. a release-invariant-heavy service) to plug domain-specific release/invariant
  checks into Hex's verification loop.

## 4. Future Sandbox & Ruleset Features

- [ ] **Configurable `bash` outbound network allowlist** (domain/host allowlist
  enforced inside the sandbox).
- [ ] **Configurable rulesets / modes** (e.g. toggling bounded 300-line
  enforcement vs. unrestricted mode).
