# Hex Rules Catalog

Rules use descriptive names that state the invariant directly rather than naming
an author or style guide. All enforced rules are hard rules: a violation is a
failure to fix, never advice. Enforcement kinds:

- `lint`: deterministic line/indent, token, or AST check in the rule engine or
  language adapter
- `fmt`: formatter or compiler
- `test`: tests, fuzzing, or property checks
- `diff-gate`: checked on the change block/diff during verification
- `review`: prompt/agent/human review, not reliably mechanical yet

## Design principles (not directly lintable)

- Safety, performance, developer experience, in that order.
- Simplicity and elegance come from hard design work, not the first attempt.
- Zero technical debt policy: fix known issues while the code is hot.
- Abstractions are never zero cost; use the minimum excellent abstractions.

## Safety & Control Flow

| Rule | Description | Enforcement |
| --- | --- | --- |
| `no-recursion` | Use only simple, explicit control flow; do not use direct or mutual recursion. | `lint`, `review` |
| `minimal-abstractions` | Use only a minimum of excellent abstractions justified by the domain. | `review` |
| `bounded-loops-and-queues` | Put a fixed upper bound on loops, queues, buffers, and external I/O; fail fast. | `lint`, `review` |
| `explicit-integer-width` | Prefer explicitly-sized integers (`uint32`, `uint64`, `int64`, `u32`, `u64`) over architecture-dependent sizes where bit width or serialization matters. | `lint` |
| `assertions-for-programmer-errors` | Assertions detect programmer errors and crash; operating errors are distinct expected failures handled explicitly. | `review` |
| `assert-preconditions-and-invariants` | Assert function arguments, return values, pre/postconditions, and invariants (aim for two per non-trivial function). | `lint`, `review` |
| `pair-assertions` | Assert critical invariants across at least two independent code paths. | `review`, `test` |
| `assert-instead-of-obvious-comment` | Use a clear assertion instead of a comment for critical invariants. | `review` |
| `split-compound-assertions` | Split compound assertions (`&&` / `||`) into separate assertion statements. | `lint` |
| `positive-conditions` | State invariants positively; avoid unnecessary negations (`!`) in branch conditions. | `lint`, `review` |
| `simple-branch-conditions` | Split compound conditions and long `else if` chains into clear branches; handle or assert the negative branch. | `lint`, `review` |
| `explicit-error-handling` | Handle all errors explicitly; never ignore errors or swallow failures silently. | `lint`, `fmt` |
| `smallest-variable-scope` | Declare variables in the smallest scope and close to first use. | `lint`, `review` |
| `function-length-max` | Hard limit each function to 70 physical lines. | `lint` |
| `centralize-control-flow` | Keep branching and state transitions in parent/coordinator functions; keep leaf helpers pure and non-branchy. | `review` |
| `push-ifs-up` | Move internal conditionals and preconditions up to the caller so complex branching lives in one place. | `review`, `lint` |
| `push-fors-down` | Make batch operations the base case instead of looping over scalar helpers; avoid per-item I/O in loops. | `review`, `lint` |
| `hoist-loop-invariant-if` | Do not nest an `if`/`switch` inside a loop when its condition does not depend on the loop variable or mutated loop state. | `lint` |
| `no-scalar-loop-wrapper` | Warn when a loop body only forwards each element to a single scalar helper instead of owning the batch. | `lint`, `review` |
| `no-internal-param-guard` | Warn when a non-exported helper begins with a guard `if` depending solely on parameters instead of caller enforcement or an assertion. | `lint`, `review` |
| `explicit-options-at-callsite` | Pass options explicitly via an options struct rather than relying on implicit defaults or adjacent same-type primitives. | `lint`, `review` |
| `bound-external-work` | Do not react unboundedly to external events; bound work, bytes, and time per turn or tick. | `review` |
| `strict-compiler-warnings` | Enable and fix all compiler, vet, and linter warnings. | `fmt`, `lint` |
| `test-positive-and-negative-space` | Test valid, invalid, and boundary inputs exhaustively. | `test`, `review` |
| `explain-why-comments` | Comments explain *why* (rationale, invariants, trade-offs), not *what*; write them as full sentences with space after slash, capital letter, and punctuation. | `lint`, `review` |

## Performance & Data Flow

| Rule | Description | Enforcement |
| --- | --- | --- |
| `design-for-bandwidth-and-latency` | Sketch network, disk, memory, and CPU costs during design; optimize the slowest frequent resource first. | `review` |
| `batch-io-and-work` | Amortize network, disk, memory, and CPU costs by batching accesses and separating control plane from data plane. | `review`, `lint` |
| `no-variable-aliasing` | Avoid duplicating or aliasing local variables unnecessarily. | `lint`, `review` |
| `compute-near-use` | Compute and check values close to where they are used to avoid stale state (TOCTOU). | `lint`, `review` |
| `simple-return-signatures` | Prefer the simplest return shape needed (`void` > `bool` > value > `(value, bool)` > `(value, error)`). | `review` |
| `distinct-index-count-size` | Keep `index`, `count`, and `size` concepts distinct with explicit unit suffixes and conversions. | `lint`, `test`, `review` |
| `group-resource-lifecycle` | Use blank lines to clearly separate resource acquisition and `defer` cleanup from surrounding logic. | `lint`, `review` |

## Naming & Style

| Rule | Description | Enforcement |
| --- | --- | --- |
| `big-endian-units-and-bounds` | Put the most significant noun first and append units before bounds (e.g. `latency_ms_max`, `line_count_max`). | `lint`, `review` |
| `no-abbreviations` | Avoid abbreviating identifiers except conventional unit suffixes (`ms`, `kb`) and standard loop indices where appropriate; use long-form CLI flags in scripts. | `lint`, `review` |
| `equal-length-paired-names` | Use equally sized related names where natural (`source`/`target`, not `src`/`dest`). | `lint`, `review` |
| `consistent-acronym-casing` | Keep acronym casing consistent (`HTTPClient`, `JSONServer`, not `HttpClient`). | `lint` |
| `top-down-file-order` | Order files top-down with primary entrypoints and types first, followed by methods and helpers. | `review` |
| `tool-formatted` | Format all source files with the language's standard formatter (`gofmt`, `prettier`, `zig fmt`, etc.). | `fmt` |
| `line-length-max` | Hard limit all lines to 100 columns on code files; prose files (`.md`, `.txt`, `.rst`, `.adoc`) are exempt because markdown tables and links cannot be wrapped. Tiger Style asks for the same 100, for the same reason: two copies of the file fit side by side on a screen. NASA's Power of Ten does not set a column limit — its width rule is the 60-line function. | `lint` |
| `blank-line-hygiene` | Keep related imports/constants together, separate logical groups/types/functions with a single blank line, and never strip blank lines to game line budgets. | `lint`, `review` |
| `minimal-dependencies` | Keep external dependencies minimal and justified; prefer standard library solutions first. | `diff-gate`, `review` |

## Workflow & Change Size

| Rule | Description | Enforcement |
| --- | --- | --- |
| `diff-additions-max` | A reviewable change block is about 300 added non-blank lines across all files (stopping just under, or a little over before finishing the thought, are both fine — an over-run is a handoff, not a failure) (tests included; blank lines and vendored/license files excluded; deletions unbounded). Every added line is charged, including notes documents: a handoff is a reply with the `verify` count, the files touched, and numbered next steps, never a file written to disk unless the user asks for notes in the session. Larger work splits into sequential reviewable blocks: implement the first block that stands on its own, hand back the reply, then stop. Alone, this diagnostic is a handoff: the turn ends instead of retrying. | `diff-gate` |

## Implementation notes

- Start with a fast, language-agnostic verification engine in Go using line/indent
  scanning and `rg` where helpful, scoped to added lines via `git diff -U0`.
- Every mechanically enforced rule is a hard rule: a diagnostic is a failure
  that must be resolved, not advice, so there is no severity/advisory tier.
  Structural heuristics (`function-length-max`, `hoist-loop-invariant-if`,
  `no-scalar-loop-wrapper`, `no-internal-param-guard`) get explicit
  allowlists/exclusions and escalate to AST/language adapters (`go/analysis`,
  ESLint, Checkstyle, `std.zig.Ast`) when heuristics are too noisy, rather than
  being downgraded.
- Rules marked `review` stay in prompts and review checklists rather than
  becoming brittle regexes.
- `diff-additions-max` is a handoff procedure, not a ceiling to cram under:
  300 is the reviewable size the number is aiming at, so stopping a little
  under it, or running a little over to finish the thought, are both correct
  outcomes. When work needs more than one block, implement the first block that
  stands on its own, hand back the `verify` count and numbered next steps, then
  stop. Never trim correct work to fit the budget.
- `verify` adds an advisory nudge at 240 of 300 added lines so a handoff can be
  planned before the hard limit. The advisory is guidance only and never fails a
  call; 300 itself stays a hard diagnostic.
- When the budget is the only remaining diagnostic, the post-turn verify loop
  stops instead of retrying, records the handoff in the transcript, and ends
  the turn. Retrying cannot clear it, so a retry only invites cramming.
- Target languages for later adapters: Go, TypeScript/JavaScript, Java, Zig.
