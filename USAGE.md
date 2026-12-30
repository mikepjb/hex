# Using Hex

Hex is a minimal Go agent harness with YAML profiles, OAuth/API-key auth
storage, OS-level tool sandboxing (Linux Landlock / macOS Seatbelt), automatic
post-turn verification, and a background daemon/scheduler.

## 1. Build & Run

```sh
make install          # installs hex to ~/.local/bin/hex
hex                   # launch TUI with default profile
hex --profile work
```

Environment overrides: `HEX_CONFIG` (config file path), `HEX_DATA_DIR`
(sessions/schedules/daemon socket), `HEX_AUTH_PATH` (encrypted vault path).
The config directory is `$XDG_CONFIG_HOME/hex`, or `~/.config/hex` when
`XDG_CONFIG_HOME` is unset — every platform, macOS included.

## 2. Configure Profiles (`~/.config/hex/config.yaml`)

Each profile restricts available `providers` (and optional `models`) and sets
one `orchestrator` model plus one `subagent` model:

```yaml
default_profile: personal
accent_color: "#78a9ff"
tool_rounds_max: 128
context_tokens_max: 256000

profiles:
  personal:
    providers: [hyper, openai, google, llamacpp]
    orchestrator: hyper/claude-sonnet-4
    subagent: openai/luna
  work:
    providers: [google, openai]
    models: [google/gemini-neon, openai/sol, openai/luna]
    orchestrator: google/gemini-neon
    subagent: openai/luna

providers:
  llamacpp:
    base_url: http://127.0.0.1:7777/v1
  openai:
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
    protocol: openai-responses
  hyper:
    base_url: https://hyper.charm.land/v1
    api_key_env: HYPER_API_KEY
    allowed_hosts: [mikepjb-laptop]
  google:
    base_url: https://generativelanguage.googleapis.com/v1beta/openai
    api_key_env: GEMINI_API_KEY
  vertex:
    base_url: https://us-central1-aiplatform.googleapis.com/v1/projects/${VERTEX_PROJECT}/locations/us-central1/endpoints/openapi
    credential_command: [gcloud, auth, print-access-token]
```

`base_url` may reference `${VAR}` from the environment, resolved when the
config loads and never written back on save. A cloud endpoint carries the
project in its path, so this keeps the id out of `config.yaml`; an unset
variable fails the load rather than expanding to an empty string. `hex auth
status` and the settings modal mask everything after the API version, so the
project id is not printed either. `credential_command` is the bearer for a
provider that has no API key: the command's stdout is the token, cached for
five minutes and re-fetched on a 401. `gcloud auth print-access-token` is the
Vertex case — it reads the machine's own Google credential, so no key is stored
in Hex. A provider may have `api_key_env` or `credential_command`, never both.

Switching models inside a chat session changes **only that session** and never
mutates `config.yaml` or profile defaults.

### Reasoning effort

Hex sends a reasoning effort when the model has a known default, so a
reasoning-capable model is not run at whatever the provider defaults to. The
default is per model (Claude `high`; Gemini, DeepSeek and the GPT-5/o-series
`medium`) and models Hex does not recognise — local `llama.cpp` builds, gateway
aliases — get **no** `reasoning_effort` field at all, so an endpoint that would
reject the field keeps working.

Override it per model **and role** with `reasoning_effort` (`minimal`, `low`,
`medium`, `high`, or `none` to send no field at all). It goes on any place that
names a model — a profile's `orchestrator` or `subagent`, a profile's `models`
list, or the top-level `models`:

```yaml
profiles:
  work:
    models:
      - provider: openai
        model: luna
        reasoning_effort: minimal  # luna elsewhere in this profile
    orchestrator:
      provider: openai
      model: luna
      reasoning_effort: high       # luna as orchestrator reasons hardest
    subagent:
      provider: openai
      model: luna
      reasoning_effort: low        # the same model, delegating, reasons less

models:
  - provider: llamacpp
    model: local
    reasoning_effort: none         # never send the field for this model
```

Scope runs narrowest to widest: the model the profile names **for that role**,
then the profile's `models` list, then the top-level lists. A role never borrows
the other role's effort, so the same model can run `high` as orchestrator and
`low` as subagent. A profile that names no `subagent` runs its orchestrator's
model and inherits that declaration. Switching models inside a session keeps the
orchestrator role. A model with no `reasoning_effort` anywhere keeps its built-in
default.

A value Hex does not recognise (`turbo`) is rejected at config load rather than
on the first turn. On `openai-responses` the value is sent as
`reasoning.effort`, on `openai-compat` as a flat `reasoning_effort`.

`tool_rounds_max` and `context_tokens_max` are the budgets **every** agent runs
under: the orchestrator and each delegated subagent inherit the same values, so
a subagent is never cut off at a smaller allowance than the turn that spawned
it. They are global — top-level config keys, not per-profile or per-model — so
one pair of values bounds every agent whatever model it is running. Both default
to 128 rounds and 256000 context tokens. The round budget caps at 256 and the
context limit at 256000, so the ceiling stays a real limit: blowing it stops the
turn loudly instead of being quietly compacted away. Context usage above 128000
tokens is flagged in yellow — in the status-bar readout and on each subagent
block's title — so a session nearing the ceiling is visible before anything is
compacted. A config that asks for more than the ceiling is rejected at load
rather than clamped, so Hex never runs at a smaller budget than the file states.

## 3. Connect Providers (`hex auth`)

Hex lists each provider's models in the background at startup and caches them in
`~/.config/hex/models.yaml`, so the picker offers everything a provider reports
rather than only the models the config names. A refresh that fails leaves the
cached list in place and puts a line on screen — except for a provider whose
`base_url` is loopback (`llamacpp` on `127.0.0.1`): a local server is not always
running, so a refused connection there is an expected state and stays quiet.

Credentials are stored in `~/.config/hex/auth.json` (`0600` permissions,
blocked from agent reads by Hex's sandbox). Env vars (`OPENAI_API_KEY`,
`HYPER_API_KEY`, `GEMINI_API_KEY`) also work as fallback; local `llama.cpp`
needs no auth.

```sh
hex auth login hyper     # Hyper browser device-code login (auto-refreshes)
hex auth login openai    # OpenAI/ChatGPT OAuth PKCE browser login (auto-refreshes)
hex auth set google      # store an API key in auth.json
hex auth status          # show provider auth & endpoint status
```

`hex usage` prints how much is left on each provider that publishes an
allowance: Hyper's credit balance is built in, and any other provider is read
through its `usage:` block in config (see the configuration notes). A provider
with no allowance is left out; one whose endpoint fails or whose credential is
missing gets a single line saying so, so the other providers still print.

## 4. TUI Controls & Slash Commands

| Key | Action |
| --- | --- |
| `Enter` | Send prompt / run slash command |
| `Ctrl+J` or `Alt+Enter` | Insert newline (composer grows up to 6 rows) |
| `Alt+M` | Open session model switcher modal (type to fuzzy-filter models) |
| `Alt+C` | Edit a profile's orchestrator and subagent models (saved to config) |
| `Alt+S` | Open settings & provider auth status modal |
| `Ctrl+T` or click the `N/M todos` indicator | Show/hide session tasks modal |
| `Ctrl+O` | Cycle the session to the next configured profile |
| `Ctrl+X` or left-click | Expand/collapse subagent child details, diffs & tool output |
| `Ctrl+/` or `Alt+H` | Open keybindings & slash commands help modal |
| `Tab` / `Up` / `Down` | Navigate & autocomplete `/` commands or `@file` mentions |
| `Up` / `Down`, `Ctrl+P` / `Ctrl+N` | Cycle prompt history or move between input rows |
| `Ctrl+A` / `Ctrl+E` | Line start / line end |
| `Ctrl+U` / `Ctrl+K` | Kill to line start / kill to line end |
| `Ctrl+W` / `Alt+Backspace` | Kill previous word (whitespace / readline word boundary) |
| `Alt+B` / `Alt+F` | Move back / forward one word |
| `Alt+D` | Kill word forward |
| `Ctrl+Y` | Yank (paste) the last killed text |
| `Ctrl+L` / `Ctrl+D` | Redraw screen / delete char (quits when input is empty) |
| `PgUp` / `PgDn` / Mouse wheel | Scroll transcript |
| Mouse drag + release | Highlight & copy plain text to clipboard |
| `Esc` | Cancel active turn / close modal |
| `Ctrl+Z` | Suspend to shell (`fg` to return) |
| `Ctrl+C` | Clear input / dismiss suggestions / close modal / cancel active turn |
| `Ctrl+Q` | Quit (Ctrl+C with nothing to clear shows a hint) |

| Slash Command | Effect |
| --- | --- |
| `/models` or `/model <p/m>` | Open model modal or switch active session model |
| `/profiles` | Edit a profile's orchestrator/subagent models (`Alt+C`) |
| `/settings` | Open profile & provider auth status modal |
| `/tasks` | Open session todo list modal (`Enter`/`Space` toggles status) |
| `/verify` | Run diff-scoped verification checks now and show diagnostics |
| `/skill <name>` | Load `.hex/skills/<name>.md` or `~/.config/hex/skills/<name>.md` |
| `/copy` / `/copy code` | Copy last assistant reply or last fenced code block |
| `/new` or `/clear` | Start a new session |
| `/sessions` / `/load <id>` | List or resume saved sessions (preserves tool calls & diffs) |
| `/help` | Show quick command/key summary |

## 5. Prompts, Tools, Subagents & Verification

- **Instructions:** Hex automatically loads `~/.config/hex/AGENTS.md` and
  `<work_dir>/AGENTS.md` (deduplicated). Which files load is configurable in
  the `agents:` block — `disabled` loads none of them, `skip_config_dir` and
  `skip_work_dir` drop one of the two defaults, and `files` adds extra
  instruction files in order (a relative path resolves against the working
  directory):

  ```yaml
  agents:
    skip_config_dir: true          # ignore ~/.config/hex/AGENTS.md
    files: ["docs/AGENTS.md"]      # extra instruction files, loaded last
  ```
- **Tools:** `read`, `write`, `edit` (with syntax-highlighted diffs), `glob`,
  `grep`, `bash`, `todo`, `verify`, `delegate_subagent` (isolated non-recursive
  subagent running on the profile's `subagent` model), and `schedule_*`.
- **Planning:** the `todo` tool drives a UI-only task list (never rendered in
  the conversation) with `pending` / `in_progress` / `completed` / `cancelled`
  states. The status bar shows `N/M todos` while a list exists, and clicking
  that indicator (or `/tasks`) opens the tasks modal.
- **Sandboxing:** `read` works outside the workspace except secret paths
  (`~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.config/hex`, `~/.netrc`); `write`/`edit`
  are restricted to the workspace; `bash` runs inside Linux Landlock LSM or
  macOS Seatbelt (`sandbox-exec`) with secrets scrubbed from env.
- **Verification:** whenever tools edit files, Hex automatically runs
  diff-scoped checks (`diff-additions-max` <=300 non-blank lines,
  `line-length-max` <=100 cols on code files,
  `function-length-max` <=70 lines,
  `blank-line-hygiene`, `hoist-loop-invariant-if`) and feeds errors back before
  returning to you. The 300 is a reviewable block, not a ceiling to work around:
  work that needs more is split into sequential blocks, each handed back in the
  reply with its `verify` count and numbered next steps (never as a notes file). At 240 of 300 `verify` adds an
  advisory nudge to hand off, so the agent can stop before the hard limit; the
  advisory is guidance only and never fails a call. If the budget is the only
  diagnostic left, the post-turn loop stops retrying and ends the turn with the
  handoff recorded, since a retry cannot clear it. `write` and `edit` also
  check the file they just mutated and append any rule violations to their own
  output, so mistakes surface on the edit that caused them. Every rule is a hard
  rule: any diagnostic fails the tool call and must be fixed. The same verifier
  is callable on demand: the `verify` chat tool mid-turn (write subagents have it
  too), `/verify` in the TUI, `hex verify` from the shell, or
  `POST /command {"action":"verify"}` on the daemon API. Concurrent runs are
  serialised so two subagents cannot verify one working tree at once.
- **Missing tools (`hex doctor`):** a check whose binary is not installed fails
  open — it becomes a `Skipped` note, never a diagnostic, because a false
  diagnostic would make the model edit working code. The environment question
  is the user's, so it has its own verb: `hex doctor` probes every check Hex
  would run in the current directory (or `-C <dir>`), lists what is missing
  with an install hint, and exits non-zero; `--json` prints the same probe for
  a script. `hex verify` also exits **2** when `Skipped` is non-empty, so a
  script can tell "findings" (1) from "incomplete" (0 = every applicable check
  ran and found nothing).
- **Transcript rendering:** replies are drawn as markdown — headings, bullet
  lists, inline `code`/`**bold**`, fenced code blocks highlighted in the
  Carbonfox colours the rest of the TUI uses (comment grey, purple keyword, blue
  function, cyan variable, green string, teal number, teal type) on the surface
  colour, and pipe tables. A GitHub-style pipe table (a header
  row plus a `|---|:--:|` delimiter row) is laid out as a grid: columns are
  sized to their widest cell, `:--`/`--:`/`:--:` set left/centre/right
  alignment, and the widest column gives way a glyph at a time until the row
  fits the chat width, cropping a long cell with an ellipsis. Prose containing
  a `|` is not a table, and a table inside a fenced block stays code.

## 6. Background Daemon & Scheduled Jobs

```sh
hex serve [--profile work]           # start background daemon (macOS & Linux)
hex serve --foreground               # run in foreground for debugging
hex serve --listen 127.0.0.1:7788    # optional loopback HTTP API (or server.listen)
hex serve --status / --stop          # check or stop daemon

hex schedule add --name notes --dir ~/notes --every 30m --prompt "scan issues"
hex schedule list
hex schedule run <job_id>
hex schedule remove <job_id>
```

Scheduled jobs default to the server's active profile unless `--profile` is set
on the job. You can also ask Hex directly inside chat to create, list, or
delete scheduled jobs.

Daemon JSON API (Unix socket `<data_dir>/hex.sock` or `--listen` loopback):
`GET /health`, `GET /state`, `GET /events`, `GET /frames`, `POST /command`,
`GET/POST /schedules`, `DELETE /schedules/{id}`, `POST /schedules/{id}/run`.

`GET /state` includes the latest `verify.Report` as `last_verify`. `GET /events`
returns the newest engine events (tool, verify, turn, model, error) oldest-first
as `{sequence, time, kind, detail}` alongside `last_verify`; the window holds
the last 256 non-streaming events.

`GET /frames` returns the TUI's retained rendered frames oldest-first, as
`{sequence, time, width, height, rects, rows, row_visible_widths, cursor_row,
cursor_col, cursor_visible, streaming, active_modal}`. `rows` is plain text with
ANSI stripped and `row_visible_widths` is the terminal columns each row actually
occupies, so width jank, clipped rows, and unstable rects are visible as numbers
instead of pixels. The window holds the last 24 frames. Frames are only retained
when a TUI runs with the control socket enabled, so a headless daemon answers
with an empty list.

### TUI control socket

The interactive TUI can publish the same JSON API, including `GET /frames`, so
another harness (or hex itself) can inspect a live session without a terminal:

```sh
hex --control-socket            # serves <data_dir>/hex-tui.sock (0600)
```

It is off by default: nothing is bound, and no frames are retained, unless the
flag is passed. The control socket lives at `<data_dir>/hex-tui.sock` rather
than the daemon's `hex.sock`, so a running daemon and a running TUI can both be
inspected at once, and the socket is removed when the TUI exits.

The same socket accepts synthetic TUI input, so a rendering bug can be
reproduced deterministically and then read back from `GET /frames`:

```sh
# POST /command on <data_dir>/hex-tui.sock
{"action":"type_text","text":"/tasks"}
{"action":"send_key","key":"enter"}
{"action":"resize","width":120,"height":40}
```

`type_text` types a literal string into the composer, one key event per
printable character (newline becomes `ctrl+j`, tab becomes `tab`, control bytes
are dropped), and never runs the slash command it spells out — submit it with a
separate `send_key` of `enter`. `send_key` replays exactly one key through the
same handler a real keystroke uses; `key` is either a name from the
`engine.NamedInputKeys` vocabulary (`enter`, `esc`, `tab`, `backspace`,
`delete`, `up`, `down`, `left`, `right`, `pgup`, `pgdown`, the `ctrl+a`..`ctrl+z`
and `ctrl+/` chords, `alt+enter`, `alt+backspace`, `alt+b`, `alt+c`, `alt+d`,
`alt+f`, `alt+h`, `alt+m`, `alt+s`, and `focus_in`/`focus_out`) or a single
printable character. `resize` changes the geometry the next frame is laid out
for and forces a full repaint, because the row count can stay identical while
the layout changed.

Input is queued, not applied inline: the engine caps the queue at 256 pending
events and rejects a flooding caller, and the TUI render loop drains it at least
every 50 ms (with its normal tick), so `send_key` returns before the frame it
triggers exists. Read `GET /frames` after the next tick to see the result. A
synthetic `ctrl+q` quits, exactly like the real key.

The HTTP listener is opt-in: by default the daemon serves only the Unix socket
(`0600`, inside a `0700` data dir). To expose the JSON API over TCP, set a
loopback address either in config or per invocation:

```yaml
server:
  listen: 127.0.0.1:7788
```

```sh
hex serve --listen 127.0.0.1:7788   # overrides server.listen
hex serve --status                  # reports the bound listen address
```

`--listen` takes precedence over `server.listen`. Both are validated: a
wildcard or non-loopback address (`0.0.0.0`, `:7788`, `[::]`, a LAN IP) is
rejected at config load / daemon start rather than silently binding.
