# Hex Tasks

Undone work, live-testing feedback, and future features. Completed items land
as `[x]` in the commit that finishes them and are dropped from this list.

## 1. Verification Adapters & Extensibility

_See VERIFICATION_PLAN.md in notes repo (ask user how to find it)_

Landed: the `Adapter` contract and registry, `Gate` on `Diagnostic`
(`lint`/`diff-gate`/`project`), the fail-open probe (`node_modules/.bin` →
PATH), the biome baseline check with an embedded rule set, and LSP sessions
(powernap client, mark→notify→wait→settle, cold/warm grace, backoff, importer
scan for cross-file breakage, idle eviction, `BindLSP` lifecycle). Adapters
run in `Verify` only — post-turn and the `verify` tool — not on the per-edit
inline path, which is heuristics only.

Measured numbers to design against (on `~/src/js-evergreen`, 188 source
files): tsserver cold start ~6s, warm re-check ~350ms, importer scan 20ms,
biome 44–160ms, `tsc --noEmit` 5s (slow tier only), full-workspace `didOpen`
~12s and 81 pre-existing findings (rejected). Go builds in the sandbox need
`export GOMODCACHE=/tmp/gomodcache-hex GOCACHE=/tmp/gocache-hex GOSUMDB=off
GOPRIVATE='*'` — the default module cache is root-owned.

- [ ] **End-of-pass test-suite tier:** run the project's own `test` script once
  per reviewable block (not per turn), advisory gate so a failing suite cannot
  trap the model in a retry loop. Everything current is per-turn.
- [ ] **Remaining language adapters:** Go (`gofmt`, `go vet`, opt-in
  `golangci-lint --new-from-rev=HEAD`), Zig (`zig fmt`, `zig ast-check`,
  opt-in `zig build test`), Java (`google-java-format`), Python (the other
  task item below). `gopls`/`zls` drop into the existing `lspServer` table.
- [ ] **Java LSP via a launcher we control:** `jdtls` is not in powernap's
  catalog and needs a launcher. `~/src/shell`'s `bin/jdtlsw` (removed in
  `3dfec08`, recoverable with `git show 3dfec08^:bin/jdtlsw`) pins a Java 21
  `JAVA_HOME`, finds the equinox launcher, sets
  `-Djava.import.generatesMetadataFilesAtProjectRoot=false`, and adds
  `-javaagent:$LOMBOK_PATH` when lombok is present. Port its argument
  construction into Go rather than shelling out.
- [ ] **Config surface:** `hex.yaml` gains `verify.adapters` / `verify.checks`
  and `lsp:` (per-server `command`, `args`, `extensions`, `root_markers`,
  `env`, `init_options`, `disabled`, `timeout`), so a repo can add a check or
  server without a code change.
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
  and is only consulted on the start path. Also: a hard kill (SIGKILL/crash)
  orphans language servers — fixing that needs process-group kill, which
  powernap does not expose.
- [ ] also need to support python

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
