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
  repos (e.g. a release-invariant-heavy service) to plug domain-specific release/invariant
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

- [ ] **Grafana (read-only):** let Hex query dashboards and datasources while
  working — the model asks "what does this metric do during a deploy" and reads
  the answer instead of guessing. Read-only by construction: the credential is
  scoped to viewer, and no write endpoint is exposed as a tool. Needs a
  `grafana:` config block (base URL + API key or service-account token, an
  allowed-datasources list) and a small tool set (`grafana_datasources`,
  `grafana_query`). The existing `providers.*.allowed_hosts` allowlist is the
  pattern to follow, and the sandbox note about outbound network applies.
- [ ] **Slack (read-only):** the same shape for the conversation around the
  code — search a channel, read a thread, so a question about "why did we
  change this" can be answered from where it was discussed. Read-only: a bot
  token with `channels:history`/`groups:history`/`search:read` and no `chat:`
  scope, so a write is not possible rather than merely unused. Needs a `slack:`
  config block (workspace token, an allowed-channels list) and a tool set
  (`slack_search`, `slack_thread`). Both are opt-in by definition, the same way
  a project check is.

## 4. Misc/Extras

- [ ] **Consider making `AGENTS.md` loading configurable.** Hex already loads it
  from the configuration and working directories.
- [ ] **Really long sessions lag when scrolling.**
- [ ] **`git add`/`git commit` fail in the sandbox: `unable to migrate temporary
  objects` / `Invalid cross-device link`.** Not a repo problem. This sandbox
  rejects `renameat2` between two *different* directories with `EXDEV`
  (reproduced with bare `os.rename` in `/tmp` and under `.git`), and git 2.98
  stages loose objects in `.git/objects/incoming-*` then renames them into
  `.git/objects/ab/…`. So `git add`, `git commit` and `git write-tree` all
  abort with `error: unable to write file .git/objects/xx/…: Invalid
  cross-device link`. `git hash-object -w`, `git commit-tree` and `git
  update-ref` write directly and work, and the plumbing sequence that rebuilds
  a tree from the index and commits it is the workaround (`git ls-files -s` →
  `git hash-object -t tree -w --stdin` per directory, entries sorted by name
  with directory names suffixed `/` → `git commit-tree -p HEAD` →
  `git update-ref refs/heads/main`). Worth fixing at the sandbox level (allow
  rename within the workspace) or pinning an older git that does not use the
  incoming objdir; also worth a `Makefile` target so it is not retyped.
- [ ] **Improve the UX generally** (and the first part of this is to work with
  the user):
  - switching between providers when we run out of credits, and tracking credit
    usage across the providers I'm auth'd with
  - moving between sessions
  - opening a modal and being able to change "stuff" (I don't feel like I can
    yet do much in hex besides the core workflow)
- change how handoff looks, make it look a little nicer it's currently all green
  on gray background with no clear separation of the 'handoff' header
- Modals do not show anything to the left/right of them when overlaid on top of
  the chat history.
- the 300 line limit actually works really well for stopping either before or
  ONLY a little bit after (fine) - wondering if we can reword this to be clearer
  about this slightly different but practically beneficial setup.
- Ctrl + t (or similar) to cycle through available profiles i.e use case it to
  switch between neon/hydrogen/luna/sol etc commonly used models (because the
  full list of models is just too large LOL)
- Usage modal/UI for all subs i.e hyper credits, openai/gemini credits.
  essentially want to know how much is remaining on the account. and token
  usage.
- swap monokai code for plain/based on my vim/ghostty settings AND also darker
  red/green too

## 5. Workflow

- (adversarial) review skill (vs. human review)
- checking for repo / new PR changes
- daily summary of errors in the systems I watch
- workshop some more useful dev workflows.

## 6. Testing

- (human) think some more on more verification i.e how to ensure assertions are
  placed, how to ensure limits are placed i.e upper and lower?
