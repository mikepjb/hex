# Hex Implementation Plan

## Language & Principles: Go

Hex is implemented in Go (`module hex`, Go 1.27+) with a minimal, sharp
architecture:

- **Stdlib-first:** `net/http`, `encoding/json`, `context`, `os/exec`, and
  goroutines cover streaming providers, subprocess timeouts, daemon/server I/O,
  and concurrency without heavy frameworks or LLM SDKs.
- **Configuration in YAML:** `~/.config/hex/config.yaml` for human-readable
  configuration; encrypted JSON store for auth credentials unlocked on boot and
  held in memory by the server.
- **TigerStyle discipline:** strict `golangci-lint`, bounded buffers/timeouts,
  explicit error handling, <=70-line functions, <=100-column lines, big-endian
  naming (`timeout_ms_max`, `line_count_max`), and "explain why" comments.
- **Cross-platform:** full support for both **macOS** and **Linux**, including
  background daemon management and OS-level tool sandboxing.
- **Reference implementation:** `~/src/go-hex` is available as a reference
  (especially the hex crystal loading animation in `internal/tui/anim.go`,
  provider wire formats, and lessons captured in `~/src/go-hex/TASKS.md`).

## CLI & Runtime Shape

- `hex` (no arguments): opens the TUI directly for an interactive chat session.
  Verification runs automatically inside the chat loop whenever edits happen.
- `hex serve [--foreground]`: runs the Hex server as a background daemon on
  macOS and Linux (or in the foreground with `--foreground` for debugging).
  Provides:
  - JSON state inspection + command control API (so an LLM or external harness
    can drive Hex and inspect structured layout/state without a terminal).
  - In-memory unlocked credentials after passphrase unlock.
  - Background/scheduled session execution.
- `hex schedule <list|add|remove|run>`: CLI management for scheduled tasks
  (also exposed as chat tools).
- Modes / configurable rulesets (e.g. toggling bounded vs. unbounded rules) are
  explicitly **deferred** as a future feature.

## Package Layout

```
cmd/hex/                 entrypoint, CLI dispatch, daemon lifecycle, __sandbox helper
internal/verify/         diff-scoped rule engine, descriptive rules, git diff parser
internal/config/         YAML config, host provider allowlists, model precedence, cache
internal/auth/           encrypted credential store (passphrase unlock, in-memory cache)
internal/provider/       normalized streaming interface + bounded HTTP/SSE client
internal/provider/...    fake, openai-compat (llama.cpp/hyper/gemini), openai-responses
internal/engine/         headless chat loop, token accounting, sessions, post-turn verify
internal/server/         JSON state/control server, daemon socket/HTTP API, scheduler
internal/tui/            structured layout renderer, input handling, crystal animation
internal/tools/          read, write, edit, glob, grep, bash, todo, subagent, schedule
internal/sandbox/        cross-platform OS sandbox (Linux Landlock, macOS sandbox-exec)
internal/prompt/         AGENTS.md loading, orchestrator & subagent system prompts
```

## Implementation Steps

### Step 1 — Repo Foundation, Quality Gate & Verification Engine Core
- Initialize Go module (`module hex`), `Makefile`, and strict `.golangci.yml`
  (v2) enforcing formatting, error checks, and TigerStyle discipline.
- Implement `internal/verify` with descriptive rule names from `RULES.md`:
  - `git diff -U0` scoping so checks apply only to added lines by default (with
    full-file scan option).
  - `diff-additions-max` (<=300 added non-blank lines across changed files,
    excluding vendored/license files; deletions unbounded).
  - General line/indent/regex rules (`line-length-max`, `function-length-max`,
    `hoist-loop-invariant-if`, `no-scalar-loop-wrapper`,
    `no-internal-param-guard`, `equal-length-paired-names`,
    `blank-line-hygiene`).
- Dogfood `internal/verify` and `golangci-lint` via `make check` from Step 1.

### Step 2 — YAML Config, Model Precedence & Encrypted Auth
- Load `~/.config/hex/config.yaml`:
  - Per-host provider restrictions (e.g. Hyper allowed only on `mikepjb-laptop`).
  - Ordered model fallback arrays (CSS-font-stack precedence).
  - Background-refreshed model list cache (`models.yaml`).
- Implement encrypted auth store (`~/.config/hex/auth.enc` / JSON payload
  encrypted with Argon2id + AEAD):
  - Passphrase prompt on unlock; unlocked credentials held in server memory
    (with env-var override option for local dev/CI).

### Step 3 — Provider Layer & Token Accounting
- Single normalized streaming contract (`text`, `thinking`, `tool_call`,
  `usage`, `done`, `error`) with bounded HTTP/SSE reads, timeouts, context
  cancellation, and zero secret logging.
- Implement adapters:
  1. Fake/fixture provider for deterministic tests.
  2. Local `llama.cpp` (`/v1` OpenAI-compatible).
  3. OpenAI Responses API (`luna`/`sol`).
  4. Hyper.
  5. Google Gemini (OpenAI-compatible endpoint).
- Real token usage tracking (`context_tokens`, `context_window`, `cost_usd`)
  and token-based context trimming.

### Step 4 — Headless Engine, Session Persistence & Daemon Server
- Build `internal/engine` completely decoupled from the TUI: conversation loop,
  streaming events, full session persistence (including tool calls and diffs).
- Build `hex serve` daemon (macOS + Linux background daemon + `--foreground`):
  - JSON state snapshot API (flags, modals, conversation, token usage, and
    frame-by-frame TUI layout geometry once wired).
  - Command control API (`send_prompt`, `close_modal`, etc.) for agent-driven
    self-verification.

### Step 5 — TUI & Chat View (incorporating `~/src/go-hex/TASKS.md`)
- Default `hex` opens the TUI backed by `internal/engine` with a structured
  layout model exposed to the JSON server for layout/jank inspection.
- Port and smooth the hex crystal loading animation from
  `~/src/go-hex/internal/tui/anim.go`.
- Build in the `TASKS.md` improvements from day one:
  - Incremental streaming markdown rendering and responsive scrolling.
  - Thinking boxes: 1-col horizontal margin, taller (+3-4 rows), 1-row gap
    above animation, retained in history to prevent layout jump.
  - Tool calls: truncated single-line descriptions, pulsing blue circle while
    running / green tick / red fail; live preview box (syntax-highlighted
    green/red-bg diffs, read/grep output) collapsing cleanly on completion.
  - Sidebar (`Ctrl+O`) with 1-col left padding; `Ctrl+E` end-of-line; `Ctrl+Z`
    suspend to terminal.
  - Status bar with real token usage, context window, cost, and git branch.

### Step 6 — Core Tools, Cross-Platform Sandboxing & Post-Turn Verification
- Implement core tools: `read`, `write`, `edit` (with structured diffs), `glob`,
  `grep`, `bash`, `todo`.
- Allow read-only inspection outside the workspace while confining writes and
  `bash` subprocesses via two built-in layers (no interactive approval prompts):
  1. In-process policy: automatic refusal for destructive command patterns and
     protection of sensitive paths (`~/.ssh`, `~/.config/hex`, etc.).
  2. OS-level subprocess sandbox (macOS + Linux): Linux Landlock LSM via a
     self-re-exec helper (`hex __sandbox`) and macOS Seatbelt (`sandbox-exec`
     generated profile), restricting writes to workspace + `/tmp` and denying
     secret paths.
- Wire `internal/verify` into the post-turn chat loop: whenever edits occurred,
  run diff-scoped checks (including `diff-additions-max`) and inject feedback
  directly into the next turn before returning to the user.

### Step 7 — Profiles, Orchestration, Subagents & Prompting
- Add named profiles (`default_profile`, `profiles.<name>` with `providers`,
  optional `models`, single `orchestrator`, and single `subagent`) selectable
  via `hex --profile <name>` and `hex serve --profile <name>`. Session model
  switches remain session-local and never mutate config/profile defaults.
- Load `~/.config/hex/AGENTS.md` and project `AGENTS.md` (deduplicated) along
  with lean orchestrator and subagent system prompts.
- Implement `delegate_subagent` and `report` tools (no recursion; subagent
  uses profile's `subagent` model and rolls usage into the parent session).
- Sync `todo` items directly on `Session` and render them in the `Ctrl+O`
  sidebar with manual status toggling.

### Step 8 — TUI Usability Polish
- Clipboard copy for messages/code blocks and drag-to-highlight selection.
- `/` slash commands (model switching, skills/prompt templates).
- `@` file mention autocomplete in the composer.

### Step 9 — Background Scheduler (Daemon + CLI + Chat Tools)
- Add directory-scoped scheduled sessions to `hex serve` (using in-memory
  unlocked credentials); each job defaults to the server's active profile
  unless overridden on the job definition itself.
- Expose both CLI (`hex schedule list|add|remove|run`) and chat tools
  (`schedule_create`, `schedule_list`, `schedule_delete`).

### Step 10 — Language-Specific Verification Adapters & LSP (Deferred)
- Keep verification strictly tiered by latency so interactive turns stay fast:
  - **Tier 0 (<50ms, in-process):** diff-scoped lexical/heuristic rules +
    `diff-additions-max` (already implemented in `internal/verify`).
  - **Tier 1 (<1-2s, changed files/packages only):** formatter + static
    analysis/typecheck filtered to added lines and parsed into
    `verify.Diagnostic` via a shared `Adapter` interface:
    1. **Go:** `gofmt -l`, `go vet ./<changed_pkgs>`,
       `golangci-lint run --new-from-rev=HEAD --output.json.path=stdout`, plus
       optional `go/analysis` passes (`no-recursion`, `explicit-integer-width`).
    2. **TypeScript/JavaScript:** `prettier --check`, `tsc --noEmit`,
       `eslint --format json`.
    3. **Java:** `google-java-format --dry-run`, targeted Maven/Gradle compile,
       Checkstyle/Error Prone structured output.
    4. **Zig:** `zig fmt --check`, `zig build test`, optional `std.zig.Ast`.
  - **Tier 2 (targeted tests):** run affected package/module tests only with
    strict timeout and output caps.
- Project-config-first, Hex-defaults-fallback: respect existing repo linter
  configs when present, fall back to Hex defaults otherwise, and skip
  gracefully with a clear notice when a tool is not installed.
- Optional persistent LSP sessions (`gopls`, `tsserver`, `jdtls`, `zls`) with
  one-shot fallback.

### Step 11 — Self-Verification Server Upgrades (Future)
- **TUI <-> Server bridge:** allow `hex` TUI to expose a control socket (or
  attach directly to `hex serve`) so an LLM can inspect live TUI frames.
- **Rolling frame history (`GET /frames`):** capture the last N frames with
  structured rects, plain-text lines, and per-row visible widths to detect
  layout jitter/overflow across frames without vision.
- **TUI input/resize commands:** add `send_key`, `type_text`, and `resize`
  commands to reproduce TUI rendering bugs directly over JSON.
- **Verification & event ring buffer:** include the latest `verify.Report` and
  recent engine/provider/tool events in `/state` (or `GET /events`).

### Step 12 — Extensible Project-Specific Verification Harness & Sandbox Allowlists (Future)
- Support per-project verification extensions so domain-critical repos (e.g. a
  release-invariant-heavy service) can define custom release/invariant checks (domain tests,
  contract checks, differential/property checks) that plug directly into Hex's
  verification loop and report normalized diagnostics.
- Configurable outbound network allowlist for sandboxed `bash` tool calls
  (domain/host allowlist enforced by the sandbox/proxy layer).

### Step 13 — Terminal Column-Width Service (Completed)

Goal: make every row Hex emits exactly the column count it claims, so wide
glyphs (`💎`, `⏳`, `✅`, `｜`, CJK) can never push a row past the terminal
width and leave stray background cells.

**Root cause.** `visibleWidth` (was `internal/tui/theme.go:142`) counted runes,
not terminal columns, and every padding site did `budget - len([]rune(text))`.
A 2-column glyph made the pad one column too wide, the row autowrapped, and the
one-row-per-cursor-move assumption behind `screenDiffer.BuildPatch` broke,
leaving stale background cells on the previous row.

**Outcome.** One width service in `internal/tui/width.go` (plus
`width_table.go`), no new dependency — the wide/zero-column tables are generated
from Unicode data and verified against Python `unicodedata`, so
`minimal-dependencies` holds and `go.mod` is untouched.

- `visibleWidth` keeps its name but measures terminal columns: SGR escapes
  skipped, East-Asian Wide/Fullwidth and emoji blocks as 2, combining marks and
  format characters (`Mn`/`Me`/`Cf`, plus the soft hyphen) as 0, tabs to the
  4-column tab stop.
- `padColumns(text, cols)` is the only padding helper: it appends spaces so the
  result is exactly `cols` columns and clamps underflow at zero, so no call site
  can compute a negative pad or overshoot with a wide glyph.
- `truncatePlain` clips by columns and drops a straddling wide glyph whole;
  `fitVisible` always returns exactly the requested width; `wrapPlain` and
  `hardWrapWord` wrap by columns.
- Converted sites: `theme.go` measurement, `markdown.go` code fence and wrap,
  `diff.go` diff row pad, `app.go` picker row / `renderSurfaceBox` thinking box /
  ctrl-c warning bar, `modal.go` modal box rows, `composer.go`
  `splitChunkRows`+`VisualCursor`+vertical movement, and `clipboard.go`
  `ExtractSelection` (mouse columns are terminal columns, so a drag no longer
  splits a wide glyph). No `len([]rune(...))` remains in a width computation.
- Tests: `width_test.go` (measurement, padding, clipping, exact-width fitting),
  `frame_width_test.go` (row overflow and background-fill exactness at widths
  40/61/80/97), `composer_width_test.go` (caret column and wrap with wide
  glyphs), `clipboard_width_test.go` (drag selection over wide glyphs). The
  frame and composer tests were confirmed to fail on the pre-fix tree and pass
  after.
- Also fixed en route: `app.go:1372` line length and the pre-existing
  `modalContent` `funlen` (split into `modelModalContent` / `taskModalContent`),
  so `golangci-lint` is clean for `internal/tui`.

**Follow-up worth noting.** The 300-added-line gate stays a per-block rule; this
step spanned ~800 added lines because blocks A–D were developed without
intermediate commits. Committing between blocks would have kept each diff
reviewable.
