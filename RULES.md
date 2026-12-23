# Hex Rules Catalog

Sources:

- [TigerStyle](https://raw.githubusercontent.com/tigerbeetle/tigerbeetle/refs/heads/main/docs/TIGER_STYLE.md) (`tigerstyle`)
- [Push Ifs Up And Fors Down](https://matklad.github.io/2023/11/15/push-ifs-up-and-fors-down.html) (`matklad`)
- Hex README workflow rules (`workflow`, `readability`)

Origin labels keep the reason for a rule visible wherever it is reported.
Enforcement kinds:

- `lint`: deterministic line/indent, token, or AST check in the rule engine or language adapter
- `fmt`: formatter or compiler
- `test`: tests, fuzzing, or property checks
- `diff-gate`: checked on the change block/diff by `hex verify`
- `review`: prose/agent/human review, not reliably mechanical yet

## Design principles (not directly lintable)

- Safety, performance, developer experience, in that order.
- Simplicity and elegance come from hard design work, not the first attempt.
- Zero technical debt policy: fix known issues while the code is hot.
- Abstractions are never zero cost; use the minimum excellent abstractions.

## Safety (`TIGER-SAFE-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| TIGER-SAFE-01 | Use only simple, explicit control flow. Do not use recursion. | `lint` (direct/mutual recursion), `review` |
| TIGER-SAFE-02 | Use only a minimum of excellent abstractions, only when the domain justifies them. | `review` |
| TIGER-SAFE-03 | Put a limit on everything: loops and queues have fixed upper bounds, fail fast, non-terminating event loops assert termination. | `lint` (bounded loops/queues, static capacities), `review` |
| TIGER-SAFE-04 | Use explicitly-sized types (`u32`, `u64`); avoid architecture-specific `usize` (Go `int`/`uint`/`uintptr` are equivalents to flag). | `lint` |
| TIGER-SAFE-05 | Assertions detect programmer errors and crash; operating errors are distinct expected failures (see `TIGER-SAFE-24`). | `review` |
| TIGER-SAFE-06 | Assert function arguments, return values, pre/postconditions, and invariants; average at least two assertions per function. | `lint` (assertion density), `review` |
| TIGER-SAFE-07 | Pair assertions: assert a property on at least two different code paths. | `review`, `test` |
| TIGER-SAFE-08 | Use a blatantly true assertion instead of a comment for critical, surprising invariants. | `review` |
| TIGER-SAFE-09 | Split compound assertions into separate assertions. | `lint` (assert with `and`/`&&`/`||`) |
| TIGER-SAFE-10 | Use single-line `if (a) assert(b)` for implications. | `lint` (style) |
| TIGER-SAFE-11 | Assert relationships of compile-time constants, type sizes, and subtle invariants with compile-time assertions. | `lint`/`fmt` (compile-time asserts), `review` |
| TIGER-SAFE-12 | Assert positive and negative space; test exhaustively with valid, invalid, and boundary data. | `test`, `review` |
| TIGER-SAFE-13 | Assertions are a safety net, not a substitute for a correct mental model. | `review` |
| TIGER-SAFE-14 | Allocate all memory statically at startup; no dynamic allocation, free, or reallocation after initialization. | `lint` (alloc calls outside init), `test` (allocator instrumentation); Hex MVP adaptation: per-turn arena with hard cap |
| TIGER-SAFE-15 | Declare variables in the smallest scope and minimize variables in scope. | `lint` (wide declarations), `review` |
| TIGER-SAFE-16 | Hard limit each function to 70 lines (estimated one page). | `lint` (function start regex + brace/indent scanner counting physical lines) |
| TIGER-SAFE-17 | Centralize control flow in the parent function and keep leaf functions non-branchy (push-ifs/for-down checks in `MATKLAD-*`). | `review` |
| TIGER-SAFE-18 | Centralize state manipulation in the parent; helpers compute changes, leaf functions stay pure. | `review` |
| TIGER-SAFE-19 | Prefer function shape with few parameters and meaty logic between the braces (return type hierarchy in `TIGER-CACHE-05`). | `review` (optional parameter-count warning) |
| TIGER-SAFE-20 | Enable and respect all compiler warnings at the strictest setting. | `fmt`/compiler |
| TIGER-SAFE-21 | Do not react directly to external events; run at your own pace and bound work per time period (batching in `TIGER-PERF-03`/`04`). | `review` |
| TIGER-SAFE-22 | Split compound conditions into simple nested `if`/`else` branches; split complex `else if` chains into `else { if { } }` trees; handle or assert the matching negative branch. | `lint` (compound conditions, `else if` chains), `review` |
| TIGER-SAFE-23 | State invariants positively; avoid negations in conditions. | `lint` (`!`/`not` and negated comparisons), `review` |
| TIGER-SAFE-24 | Handle all errors explicitly. | `lint` (ignored errors, empty catch, unreachable/panic catch), `fmt`/compiler |
| TIGER-SAFE-25 | Pass options explicitly at library call sites instead of relying on defaults. | `lint`/`review` (internal APIs with options structs) |
| TIGER-SAFE-26 | Always motivate and say why: explain rationale in comments, commit messages, and tests. | `review` (comment format in `TIGER-NAME-15`) |

## Performance (`TIGER-PERF-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| TIGER-PERF-01 | Think about performance during design; sketch network/disk/memory/CPU bandwidth and latency. | `review` |
| TIGER-PERF-02 | Optimize the slowest resource first, adjusted for usage frequency. | `review` |
| TIGER-PERF-03 | Separate control plane and data plane; batch so assertions stay cheap. | `review` |
| TIGER-PERF-04 | Amortize network, disk, memory, and CPU costs by batching accesses. | `review`, `lint` heuristic (per-item I/O calls in loops; also `MATKLAD-02`) |
| TIGER-PERF-05 | Keep CPU execution predictable and in large chunks; avoid zig-zagging. | `review` |
| TIGER-PERF-06 | Be explicit, minimize reliance on compiler cleverness; extract hot loops to standalone functions with primitive arguments and no `self`. | `review` |

## Developer Experience / Naming (`TIGER-NAME-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| TIGER-NAME-01 | Get nouns and verbs just right; names capture the domain. | `review` |
| TIGER-NAME-02 | Use `snake_case` for functions, variables, and file names. Follow language conventions where they conflict (for example Go exports/Java methods). | `lint` |
| TIGER-NAME-03 | Do not abbreviate names except primitive integer sort/matrix arguments; use long-form CLI flags in scripts; single-letter flags only for interactive use. | `lint` (short identifiers, CLI flags) |
| TIGER-NAME-04 | Use proper capitalization for acronyms (`VSRState`, not `VsrState`). | `lint` (identifier casing pattern) |
| TIGER-NAME-05 | Follow the language style guide for everything else. | `fmt` |
| TIGER-NAME-06 | Add units/qualifiers last, sorted by descending significance (`latency_ms_max`, not `max_latency_ms`). | `lint` (unit/qualifier suffix order) |
| TIGER-NAME-07 | Infuse names with meaning (`gpa`, `arena`), especially allocators. | `review` |
| TIGER-NAME-08 | Related names should have equal length where natural (`source`/`target`, not `src`/`dest`). | `lint` heuristic (`src`/`dest`-style pairs), `review` |
| TIGER-NAME-09 | Prefix helper or callback names with the calling function name (`read_sector_callback`). | `lint` heuristic, `review` |
| TIGER-NAME-10 | Callbacks go last in parameter lists. | `lint` |
| TIGER-NAME-11 | Order files top-down with important things first and `main` first; structs order fields, then types, then methods; sort alphabetically when unsure. | `lint` (file/section ordering heuristic), `review` |
| TIGER-NAME-12 | Do not overload names with context-dependent meanings. | `review` |
| TIGER-NAME-13 | Prefer nouns for names used outside the code (docs, comms); avoid adjectives/participles. | `review` |
| TIGER-NAME-14 | Use named/options arguments when arguments can be mixed up; two `u64` arguments require an options struct; nullable arguments must make `null` meaningful; singleton deps positional general to specific. | `lint` (adjacent same-type params, option structs), `review` |
| TIGER-NAME-15 | Write descriptive commit messages (not just PR descriptions); explain how tests work; comments are sentences with space after slash, capital letter, and full stop or colon (trailing comments may be phrases). Rationale/why is covered by `TIGER-SAFE-26`. | `lint` (comment format), `review` |

## Cache Invalidation and Data Flow (`TIGER-CACHE-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| TIGER-CACHE-01 | Do not duplicate variables or take aliases to them. | `lint` heuristic (local aliases), `review` |
| TIGER-CACHE-02 | Pass arguments larger than 16 bytes as `*const` unless copying is intended. | `lint`/`fmt` (type sizes), `review` |
| TIGER-CACHE-03 | Construct larger structs in place via an out pointer; preserve pointer stability and immovable types. | `lint` heuristic (return large struct), `review` |
| TIGER-CACHE-04 | Compute/check variables close to where they are used; do not introduce variables before they are needed (POCPOU/TOCTOU); scope minimization is `TIGER-SAFE-15`. | `lint` (declaration-to-first-use distance), `review` |
| TIGER-CACHE-05 | Prefer simpler signatures/returns: `void` > `bool` > `u64` > `?u64` > `!u64`. | `review` |
| TIGER-CACHE-06 | Functions run to completion without suspending so preconditions hold throughout. | `lint` (suspension/await in core functions), `review` |
| TIGER-CACHE-07 | Guard against buffer bleeds; zero padding and initialize buffers fully. | `lint` heuristic (partial initialization), `test` |
| TIGER-CACHE-08 | Use newlines to group resource allocation and deallocation: before allocation and after `defer` (general grouping in `HEX-READABILITY-01`). | `lint` (blank-line pattern), `review` |

## Off-By-One Safety (`TIGER-OFFBYONE-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| TIGER-OFFBYONE-01 | Treat `index`, `count`, and `size` as distinct types; make casts explicit; index to count adds one, count to size multiplies by unit. | `lint` (unit-suffixed names, cast checks), `test`, `review` |
| TIGER-OFFBYONE-02 | Show division intent explicitly (`@divExact`, `@divFloor`, `div_ceil`, or language helper). | `lint` (bare `/` in Zig, helper usage) |

## Style By The Numbers (`TIGER-STYLE-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| TIGER-STYLE-01 | Run the formatter (`zig fmt`, or language equivalent); use 4 spaces of indentation, not 2. | `fmt` |
| TIGER-STYLE-02 | Hard limit all lines to 100 columns, without exception. | `lint` |
| TIGER-STYLE-03 | Add braces to `if` statements unless the whole statement fits on one line. | `lint` |

## Dependencies and Tooling (`TIGER-DEPS-*`, `TIGER-TOOLS-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| TIGER-DEPS-01 | Zero dependencies apart from the language toolchain; keep an explicit allowlist if any exception is accepted. | `lint`/`diff-gate` (manifest check) |
| TIGER-TOOLS-01 | Keep a small standardized toolbox; prefer typed Zig scripts over shell scripts for portability and safety. | `lint` (shell script files), `review` |

## Hex Workflow Additions (`HEX-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| HEX-WORKFLOW-01 | A reviewable change block has at most 300 added non-blank lines across all files, including tests; blank lines and vendored/license files are excluded; deleted lines have no limit. This is per block/PR, not per file; larger work is split into sequential reviewable blocks. | `diff-gate` (`hex verify`, counts added non-blank lines via git diff) |
| HEX-READABILITY-01 | Blank-line grouping hygiene: keep related imports/constants together, separate logical groups/types/functions/tests with one blank line, and never remove blank lines to game the line budget. | `lint`, `review` |
| HEX-COMMENTS-01 | Draft decision: whether to restrict non-doc comments. Conflicts with TigerStyle `TIGER-SAFE-26`/`TIGER-NAME-15` which require why/how comments; do not add a "no comments" rule until this is resolved. | open decision |

## Push Ifs Up And Fors Down (`MATKLAD-*`)

| ID | Rule | Enforcement |
| --- | --- | --- |
| MATKLAD-01 | Push `if`s up: move internal conditionals and preconditions to the caller/central control-flow function so complex branching lives in one place. | `review`, `lint` heuristic (`MATKLAD-05`) |
| MATKLAD-02 | Push `for`s down: make batch operations the base case instead of looping over a scalar operation; avoid per-item work in loops when a batch operation can do it. | `review`, `lint` heuristic (`MATKLAD-03`/`04`) |
| MATKLAD-03 | Loop/conditional nesting check: no `for`/`while`/`foreach` may enclose an `if`/`switch`/`match` whose condition is loop-invariant (references no loop variable/index or identifier bound/mutated in the loop body). Hoist it above the loop; element-dependent conditions remain allowed. | `lint` heuristic (line/indent + identifier scan; escalate to AST only if needed) |
| MATKLAD-04 | Warn when a loop body is a single call that only passes the loop element to a scalar helper, suggesting a batch function owns the loop. | `lint` heuristic, `review` |
| MATKLAD-05 | Warn when a non-public function starts with a guard `if` that only returns/errors and depends solely on parameters, suggesting caller enforcement or an assertion. | `lint` heuristic (allowlistable), `review` |

## Implementation notes

- Prefer a ripgrep/line-scan rule engine first. Purely lexical rules are hard
  errors; structural rules (function length, loop-invariant conditionals,
  guard clauses) are heuristics with allowlists/suppressions, escalating to
  AST/tool checks only when false positives make them unusable.
- `MATKLAD-03`/`04`/`05` are the concrete heuristics for the push-ifs/for-down
  principles. They miss aliases and side effects through function calls and can
  false-positive on outer state mutated in a loop; treat them as advisory.
- Rules marked `review` stay in the prompt/review checklist rather than
  becoming fake lint checks; deterministic checks replace them only when a
  precise definition exists.
- Cross-language mapping notes: Zig `usize`, Go `int`/`uint`/`uintptr`, Zig
  `@divExact`/`@divFloor`, Go/Java/TS fixed-width type differences, and naming
  conventions that conflict with language requirements (`snake_case` vs Go
  exports/Java methods) must be handled per language adapter.
