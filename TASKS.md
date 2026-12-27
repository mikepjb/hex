# Hex Tasks

Undone work, live-testing feedback, and future features. Completed items land
as `[x]` in the commit that finishes them and are dropped from this list.

## 1. Verification Adapters & Extensibility

_See VERIFICATION_PLAN.md in notes repo (ask user how to find it)_

**Where to start in a new session:** the verification work landed in five
blocks, ending at `verify: own the lsp connection instead of powernap's client`.
The only untested piece is the jdtls launcher (`internal/verify/java_lsp.go`),
so item 3 below — its tests — is the natural next block. Everything is
committed; the tree is clean.

Landed: the `Adapter` contract and registry, `Gate` on `Diagnostic`
(`lint`/`diff-gate`/`project`), the fail-open probe (`node_modules/.bin` →
PATH), the biome baseline check with an embedded rule set, the Go adapters
(`gofmt`, `go vet`), the Zig adapters (`zig fmt --check`, `zig ast-check`), the
Java adapter (`google-java-format`, diff-scoped through `--lines`), the jdtls
launcher (`java_lsp.go`), and our own LSP connection (`lsp_connection.go`,
replacing powernap's client) with the session machinery: mark→notify→wait→settle,
cold/warm grace, backoff, importer scan for cross-file breakage, idle eviction,
`BindLSP` lifecycle. Adapters run in `Verify` only — post-turn and the `verify`
tool — not on the per-edit inline path, which is heuristics only.

Adapters registered in `defaultAdapters()`: biome, gofmt, go vet, zig fmt,
zig ast-check, google-java-format, typescript-language-server, jdtls. A check
whose tool is missing is a `Skipped` note, never a diagnostic.

Measured numbers to design against (on `~/src/js-evergreen`, 188 source
files): tsserver cold start ~6s, warm re-check ~350ms, importer scan 20ms,
biome 44–160ms, `tsc --noEmit` 5s (slow tier only), full-workspace `didOpen`
~12s and 81 pre-existing findings (rejected). Go: `go vet` cold ~4.5s for one
small package, warm 70ms (hence the 30s `slowAdapter` tier); `gofmt` ~40ms.
Zig: `zig fmt --check` and `zig ast-check` ~40ms. Java:
`google-java-format` ~0.7s JVM start per call (slow tier), jdtls ~4s
end-to-end to a published diagnostic on a one-file project.

Sandbox notes: Go builds need `export GOMODCACHE=/tmp/gomodcache-hex
GOCACHE=/tmp/gocache-hex GOSUMDB=off GOPRIVATE='*'` — the default module cache
is root-owned. `~/.local/share/hex` is **not writable in the sandbox**, so
anything that writes under `config.DataDir` (jdtls workspaces) needs
`HEX_DATA_DIR` pointed at a temp dir. Tool probes that could not be installed
in the repo: `google-java-format-1.28.0-all-deps.jar` was fetched to
`/tmp/gjf/gjf.jar` and passed via `JAVA_FMT_JAR`; jdtls was unpacked to
`/tmp/jdtlsprobe` (from `download.eclipse.org/jdtls/snapshots/
jdt-language-server-latest.tar.gz`) and passed via `HEX_JDTLS_HOME`. Neither is
in the repo, and `/tmp` does not survive a reboot — re-fetch both by hand when
re-running those integration paths (the tests skip when the tool is absent).

- [ ] **End-of-pass test-suite tier:** run the project's own `test` script once
  per reviewable block (not per turn), advisory gate so a failing suite cannot
  trap the model in a retry loop. Everything current is per-turn.
- [ ] **Remaining language adapters:** Python (the other item below), Zig's
  opt-in `zig build test`, Go's opt-in `golangci-lint --new-from-rev=HEAD`.
  `gopls`/`zls` drop into the existing `lspServer` table (each needs a `Launch`
  func only if it needs more than a binary + fixed args).
- [ ] **jdtls launcher tests:** `java_lsp.go` has no test file yet — the block
  that landed it was over budget before tests. Cover: arg construction
  (`jdtlsArgs`), `.sdkmanrc` version resolution walking up parent dirs, the
  below-Java-21 candidate gate, `jdtlsLauncherJar` with and without the
  versioned filename, `jdtlsWorkspaceDir` hashing, and workspace-dir creation.
  There IS a live end-to-end check (jdtls → published diagnostic through
  `startLSPClient`) but it needs an install: `HEX_JDTLS_HOME` + writable
  `HEX_DATA_DIR`, so it was verified by hand rather than committed as a test.
- [ ] **jdtls start-path details worth revisiting:** `-Dlog.protocol=true` and
  `-Dlog.level=ALL` (inherited from `jdtlsw`) send the whole protocol log to
  stderr, which our client now discards — wasted I/O, worth dropping or
  scoping. jdtls also reports `The declared package "demo" does not match the
  expected package ""` when a file's directory does not match its package
  declaration; that is real but noisy on non-maven/gradle layouts.
- [ ] **Config surface:** `hex.yaml` gains `verify.adapters` / `verify.checks`
  and `lsp:` (per-server `command`, `args`, `extensions`, `root_markers`,
  `env`, `init_options`, `disabled`, `timeout`), so a repo can add a check or
  server without a code change. Would also give `HEX_JDTLS_HOME`, `JAVA_FMT_JAR`
  and the lombok path a first-class home instead of env vars.
- [ ] **Retire overlapping heuristics per language:** `function-length-max` and
  `hoist-loop-invariant-if` are brace-counting regexes that now double-report
  against biome on TS/JS. Decide whether they go quiet once a language has an
  adapter.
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
- [ ] **Available() should use the memoised probe:** `lspAdapter.Available()`
  still calls `resolveBinary` directly per turn; the memo lives in the manager
  and is only consulted on the start path. `Available()` also probes the
  process's directory rather than the project's (it is asked before a Request
  is in hand), so a project-local server binary is not seen there.
  Also: a hard kill (SIGKILL/crash) orphans language servers — fixing that
  needs process-group kill, which `jsonrpc2` does not expose; our own
  `lspConnection` now spawns the process, so `SysProcAttr{Setpgid: true}` plus
  `kill(-pgid)` is now ours to add.
- [ ] **Also need to support Python** — opt-in `ruff` adapter (not installed
  here, so it would probe-fail-open) plus a `python3 -m py_compile` tier for
  repos without ruff. A Python LSP would be `pyright`/`pylsp` in the
  `lspServer` table; `lspLanguageID` needs `.py` → `"python"`.

## 2. Future Sandbox & Ruleset Features

- [ ] **Configurable `bash` outbound network allowlist** (domain/host allowlist
  enforced inside the sandbox).
- [ ] **Configurable rulesets / modes** (e.g. toggling bounded 300-line
  enforcement vs. unrestricted mode).

## 3. Misc/Extras

- [ ] **Diff/code display could be improved:** no syntax highlighting at the
  moment and the background green/reds aren't the best colors (red actually
  looks reddy/blue/brown kinda thing). Syntax highlighting does exist when the
  LLM responds with a code block, so the chroma dep is being used somewhere.
- [ ] **Consider making `AGENTS.md` loading configurable.** Hex already loads it
  from the configuration and working directories.
- [ ] **Really long sessions lag when scrolling.**
- [ ] **Improve the UX generally** (and the first part of this is to work with
  the user):
  - switching between providers when we run out of credits, and tracking credit
    usage across the providers I'm auth'd with
  - moving between sessions
  - opening a modal and being able to change "stuff" (I don't feel like I can
    yet do much in hex besides the core workflow)
- change how handoff looks, make it look a little nicer it's currently all green
  on gray background with no clear separation of the 'handoff' header
