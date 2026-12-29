# Hex Tasks

Undone work, live-testing feedback, and future features. Completed items land
as `[x]` in the commit that finishes them and are dropped from this list.

## 1. Verification Adapters & Extensibility

_See VERIFICATION_PLAN.md in notes repo (ask user how to find it)_

**Where to start in a new session:** the verification work landed in thirteen
blocks, ending at `verify: Python adapters for ruff and py_compile`. The config
surface is in: `verify.adapters` and `verify.rules` toggle a check or a heuristic
rule by name, `lsp:` overrides or adds a language server (`command`, `args`,
`home`, `extensions`, `root_markers`, `env`, `init_options`, `timeout_ms`,
`disabled`), and `verify.java_format_jar` replaces the jar env var. Everything
is committed; the tree is clean.

The natural next block is the missing-tool story below: verification currently
fails open, so a repo missing a linter gets a quiet `Skipped` note and exit 0.
A preflight (`hex doctor`-style) that lists what is missing and exits non-zero
is the "fail fast so I can correct" surface, and it is the one gap in the
adapter story.

Landed: the `Adapter` contract and registry, `Gate` on `Diagnostic`
(`lint`/`diff-gate`/`project`), the fail-open probe (`node_modules/.bin` →
PATH), the biome baseline check with an embedded rule set, the Go adapters
(`gofmt`, `go vet`), the Zig adapters (`zig fmt --check`, `zig ast-check`), the
Java adapter (`google-java-format`, diff-scoped through `--lines`), the Python
adapters (`ruff` with `--isolated --select=E,F,I`, and an in-process
`py_compile` tier that writes no `__pycache__`), the jdtls launcher
(`java_lsp.go`), and our own LSP connection (`lsp_connection.go`, replacing
powernap's client) with the session machinery: mark→notify→wait→settle,
cold/warm grace, backoff, importer scan for cross-file breakage, idle eviction,
`BindLSP` lifecycle. The server is spawned in its own process group so a kill
reaches the children a JVM or a wrapper forks. Adapters run in `Verify` only —
post-turn and the `verify` tool — not on the per-edit inline path, which is
heuristics only.

Adapters registered in `defaultAdapters()`: biome, gofmt, go vet, zig fmt,
zig ast-check, google-java-format, ruff, py_compile, typescript-language-server,
jdtls. A check whose tool is missing is a `Skipped` note, never a diagnostic.

Measured numbers to design against (on `~/src/js-evergreen`, 188 source
files): tsserver cold start ~6s, warm re-check ~350ms, importer scan 20ms,
biome 44–160ms, `tsc --noEmit` 5s (slow tier only), full-workspace `didOpen`
~12s and 81 pre-existing findings (rejected). Go: `go vet` cold ~4.5s for one
small package, warm 70ms (hence the 30s `slowAdapter` tier); `gofmt` ~40ms.
Zig: `zig fmt --check` and `zig ast-check` ~40ms. Java:
`google-java-format` ~0.7s JVM start per call (slow tier), jdtls ~4s
end-to-end to a published diagnostic on a one-file project. Python: `ruff check
--isolated --select=E,F,I` and the `compile()` tier are both ~20ms on one file;
neither was measured on a real repo.

Sandbox notes: Go builds need `export GOMODCACHE=/tmp/gomodcache-hex
GOCACHE=/tmp/gocache-hex GOSUMDB=off GOPRIVATE='*'` — the default module cache
is root-owned. `~/.local/share/hex` happens to be **not writable in the
sandbox**, which is a sandbox limitation and not a design constraint: writing
jdtls workspaces under `config.DataDir` is right, and on a real machine that
directory is writable. `HEX_DATA_DIR` is the general data-dir override (it also
moves sessions, the model cache and the daemon socket), so a sandbox run points
it at a temp dir. `HEX_JDTLS_HOME` and `JAVA_FMT_JAR` are gone — both are
config now (`lsp.jdtls.home`, `verify.java_format_jar`). Tool probes that could
not be installed in the repo: `google-java-format-1.28.0-all-deps.jar` can be
fetched to a temp path, and jdtls unpacked from
`download.eclipse.org/jdtls/snapshots/jdt-language-server-latest.tar.gz`; neither
is in the repo and `/tmp` does not survive a reboot (the tests skip when the
tool is absent).

- [ ] **End-of-pass test-suite tier:** run the project's own `test` script once
  per reviewable block (not per turn), advisory gate so a failing suite cannot
  trap the model in a retry loop. Everything current is per-turn.
- [ ] **Missing tools fail open, and that is too quiet:** a check whose binary is
  missing becomes a `Skipped` note and `HasDiagnostics()` ignores it, so
  `hex verify` exits **0** on a repo with no linters installed. Fail-open is
  right for the *model* (a false diagnostic makes it edit working code), but an
  environment fact is the user's to fix. Wanted: a `hex doctor`-style preflight
  that probes every adapter and language server for a directory, prints what is
  missing and how to install it, and exits non-zero; and `hex verify` exiting a
  distinct code (2) when `Skipped` is non-empty so a script can tell "findings"
  from "incomplete". Neither may become a diagnostic — the model still must not
  be asked to fix a missing linter.
- [ ] **Remaining language adapters:** Zig's opt-in `zig build test`, Go's
  opt-in `golangci-lint --new-from-rev=HEAD`, `gopls`/`zls`/`pyright` in the
  `lspServer` table (each needs a `Launch` func only if it needs more than a
  binary + fixed args — `pyright` is already reachable as a config entry).
- [ ] **jdtls start-path details worth revisiting:** jdtls reports `The declared
  package "demo" does not match the expected package ""` when a file's directory
  does not match its package declaration; that is real but noisy on
  non-maven/gradle layouts. (The `-Dlog.protocol`/`-Dlog.level` flags are gone —
  they wrote to a stderr this client discards.) The lombok jar is still found
  only at `<data_dir>/jdtls/lombok.jar`; it wants a config key the way the
  google-java-format jar now has one.
- [ ] **Rule set growth from Tiger Style and the NASA Power of Ten:** the
  heuristics stay (no adapter replaces them — biome's baseline has no
  function-length or loop-invariant rule) and each is switchable through
  `verify.rules`. Both documents were read and triaged; what came out of it is
  that **almost nothing in them survives as a regex under a hard-rule policy**,
  and the triage is the useful part:

  - Rejected as already covered: line length (Tiger's 100 columns),
    function length (Tiger's 70 lines), paired/equal-length names (`source`/
    `target`), no "goto fail" braceless ifs, `assert` density, magic numbers.
  - Rejected as needing a parser: no recursion, bounded loops, nesting depth,
    function-argument count, `else if` chains → nested trees, declaration at
    smallest scope. Every one of these needs real structure, not a line scan.
  - Rejected as the model's existing behaviour: every error handled, comments
    that say why, descriptive commit messages, "no memory allocated after
    startup", zero dependencies.
  - Tried and dropped for false positives (both directions): `braceless-if`
    cannot see that Go's `if` has no parens; `->`/`=>` on one line cannot tell
    a signature from a closure nested in a body.

  So the remaining candidates are ones that need either a parser or a
  project-scale check (imports/dependencies, build-time assertions). A
  tree-sitter-backed rule pass, or a rule API that can take an advisory
  finding, is the prerequisite — this is not a line-scan job.
- [ ] **Extensible project-specific verification harness:** allow individual
  repos (e.g. one with release invariants) to plug domain-specific
  checks into Hex's verification loop. A project check is an `Adapter` with
  `Gate() == project`, opt-in by definition, with a `parse: json` escape
  hatch (`[{path,line,col,rule,message}]`).
- [ ] **Baseline rule-set growth:** the shipped `baseline.biome.json` is ~10
  hand-picked rules. On `~/src/js-evergreen` the full `--only=react` domain is
  966 findings (459 `noJsxPropsBind`, 231 `noLeakedRender`) — add rules only
  when they earn their place.
- [ ] **Cross-file diagnostics are one hop:** `importersOf` opens direct
  importers of the changed module stems. Transitive breakage, and importers
  that resolve through a barrel/`index` file or an alias (`@/…`), are missed.
  Fall back to changed-files-only if this proves noisy.

## 2. Future Sandbox & Ruleset Features

- [ ] **Configurable `bash` outbound network allowlist** (domain/host allowlist
  enforced inside the sandbox).
- [ ] **Configurable rulesets / modes** (e.g. toggling bounded 300-line
  enforcement vs. unrestricted mode).

## 3. Read-Only Integrations

**Where to start in a new session:** MCP is built and wired end to end —
`internal/mcp` (client + oauth), `internal/tools/mcp_tools.go`,
`config.MCP*`, `cmd/hex/mcp.go` (runtime) and `cmd/hex/mcp_cli.go`
(`hex mcp <verb>`). Nothing has been run against a real server. The next
blocks, in order: the `/mcp` modal, then tests for the client/OAuth/CLI (reuse
the `httptest` fake in `cmd/hex/mcp_test.go`), then GitHub's scrub keys, then
Slack (blocked on its credential). Sandbox notes for builds: `export
GOMODCACHE=/tmp/gomodcache-hex GOCACHE=/tmp/gocache-hex GOSUMDB=off
GOPRIVATE='*'`, and `go test ./...` needs a generous timeout (~40s).

Notes (2026-12-29):

- A hosted observability/chat stack is usually reachable through an **MCP
  server that already owns the auth**, which is the cheapest seam for Hex:
  connect, don't hold a credential.
- Third-party agent apps often serve Slack through a connector whose
  credential lives server-side with the vendor; that path is not reproducible
  in Hex, so the fallback is Hex's own app token.
- Sandbox gaps to close: `sandbox.ScrubEnv` does not strip
  `GRAFANA_TOKEN`/`SLACK_TOKEN`/`GITHUB_TOKEN`, and integration tokens kept
  under `~/.config` (e.g. `gh`) are readable from the bash tool.

- [ ] **MCP — landed, remaining tail below.** Everything through the CLI is
  in and committed (last: `1bd30a2 mcp: the hex mcp setup verbs`). Where it
  stands:
  - **Client** — `internal/mcp`: streamable-HTTP JSON-RPC
    (`initialize` → `tools/list` cached → `tools/call`), JSON *or* SSE bodies,
    `Mcp-Session-Id`, bearer / custom header / OAuth. OAuth in `oauth.go`
    (client-credentials + refresh grants, on-disk cache 0600, 401
    invalidation, issuer discovery) and `oauth_login.go` (authorization-code +
    PKCE, loopback callback, `SignIn`). `mcp.ReadTokenState` is what a listing
    or modal reads.
  - **Tools** — `internal/tools/mcp_tools.go`: one tool per server tool,
    named `mcp__<server>__<tool>`; `enabled_tools` is the read-only guarantee
    (empty = allow what the server advertises); 32 KiB output cap; the tool
    list is a cached snapshot behind a mutex because `Specs()` is called every
    round.
  - **Config** — `mcp.<name>`: `url`, `token_env`, `header_name`+`header_env`,
    `enabled_tools`, `timeout_ms`, `disabled`, `oauth:{issuer | token_url +
    authorization_endpoint, client_id_env, client_secret_env, scopes,
    redirect_uri, token_cache_path}`. `config.MCPOAuthSpec` is the single
    mapping from YAML to `mcp.OAuthSpec`; `token_env` *and* `oauth` is a load
    error. Static tokens resolve from the auth store as `<server>-mcp` then
    the env var.
  - **Runtime** — `cmd/hex/mcp.go` builds the clients and
    `buildToolRegistry` calls `registry.SetMCP`, so a session can reach a
    server. A disabled entry or a missing credential contributes no tools and
    is reported as an `MCPProblem`, never a failed session.
  - **CLI** — `hex mcp list|tools|login|logout|add` (`cmd/hex/mcp_cli.go`).
    `list` is local-state only; `tools` is the one verb that needs the server.
  - **Not done:**
    - `hex mcp add` has no `--oauth-issuer` / `--client-id-env` / `--scopes`
      yet, so an oauth server still needs a YAML edit for the oauth half.
    - No tests for the client itself (only response decoding), the OAuth
      grants/discovery/PKCE, or the CLI verbs. `cmd/hex/mcp_test.go` covers
      the wiring against an `httptest` MCP server — that fake is the thing to
      reuse.
    - Nothing has been run against a real MCP server: the internal grafana
      endpoint, and whether it is its own authorization server (the working
      assumption) or proxies an IdP, are both unverified.
    - Worth asking whether the internal grafana server runs grafana's
      `mcp-grafana` with `--disable-write`: a server that has no write tools
      is a stronger guarantee than our allowlist.
- [ ] **`/mcp` modal — what am I connected to:** the `ModalUsage` shape
  (`internal/tui/modal.go` name + render branch + key branch, a `refreshMCP()`
  on open, a `/mcp` slash command beside `/usage`). Local state only, so it
  never blocks on the network: name, url, enabled/disabled and auth state
  (none / token env / oauth signed-in with expiry, read from the token cache)
  come from config and disk; the tool count is the cached `tools/list`
  snapshot, refreshed on an explicit keypress.
- [ ] **GitHub (read-only):** nothing to build — `bash` + `gh` already covers
  reading PRs/issues, and `~/.config/gh` is readable from the sandbox. Add
  `GITHUB_TOKEN`/`GH_TOKEN` to the scrub list alongside the other provider
  keys (`internal/sandbox/policy.go`).
- [ ] **Slack (read-only):** an own app token: bot token with
  `channels:history`/`groups:history` and no `chat:` scope (a user token only
  if `search.messages` is required). Reachable natively or through the MCP
  client above if the workspace ships an MCP server.
- [ ] **Native grafana client (fallback):** a service-account token makes the
  native `grafana:` block (base URL, `allowed_datasources`, bearer) possible
  and simpler than MCP.
- [ ] **Skills reach Hex:** symlink skill collections into
  `~/.config/hex/skills` as flat `<name>.md` files, or teach `/skill` to read
  `<dir>/SKILL.md`; `/skill` resolves the dir through `config.ConfigDir` now,
  so `XDG_CONFIG_HOME` is honoured.

## 4. Misc/Extras

- [ ] **Improve the UX generally** (and the first part of this is to work with
  the user):
  - switching between providers when we run out of credits, and tracking credit
    usage across the providers I'm auth'd with
  - moving between sessions
  - opening a modal and being able to change "stuff" (I don't feel like I can
    yet do much in hex besides the core workflow)
- Usage modal/UI for all subs i.e hyper credits, openai/gemini credits.
  essentially want to know how much is remaining on the account. and token
  usage.
- vertex ai for gemini access without needing API key (double check this is
  correct before proceeding)

## 5. Workflow

- (adversarial) review skill (vs. human review)
- checking for repo / new PR changes
- daily summary of errors in the systems I watch
- workshop some more useful dev workflows.

## 6. Testing

- (human) think some more on more verification i.e how to ensure assertions are
  placed, how to ensure limits are placed i.e upper and lower?
