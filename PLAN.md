# Hex MVP Plan

## Language: Zig (0.17.x, pinned)

Zig fits what Hex is trying to be: TigerStyle's safety rules are mostly
structural in Zig rather than advisory style rules.

- Explicit integer widths, explicit allocators/arenas, bounded memory, and
  assertion-heavy code align with TigerStyle (`RULES.md`) instead of fighting
  it the way Go's GC and hidden allocations would.
- The linter ecosystem is the real cost: Zig has no mature extensible linter.
  We avoid building an AST linter up front by leaning on `rg --json` plus a
  small line/indent scanner for heuristic rules, deferring `std.zig.Ast` checks
  until a rule genuinely needs AST precision.
- stdlib covers HTTP client, JSON, testing, and the build system, so the MVP
  stays near zero-dependency apart from host tools (`git`, `rg`, language
  formatters/compilers). Go/TS/JS/Java verification adapters still shell out to
  their own tools; the host language does not limit what we verify.
- Accepted tradeoffs: Zig std API churn, smaller TUI/ecosystem, and slower
  provider plumbing than Go. Mitigate with small provider adapters and an
  early HTTP/SSE risk spike before building layers on top.

## MVP scope

A single `hex` binary that runs a simple streaming chat REPL over provider HTTP
APIs. No TUI, no server mode, no SQLite, no tool calls or subagents yet.

Providers:

- local llama.cpp via OpenAI-compatible chat completions
- Hyper via its chat API
- OpenAI luna/sol via the Responses API
- Google Gemini via `:streamGenerateContent` (SSE)

The provider layer normalizes all of these to one message/event model. Provider
code only translates wire formats; chat logic never branches on provider name.

## Memory, bounds, and assertions

- Long-lived config and chat history use explicit allocators; each provider
  request gets an arena with a total byte cap, and each turn has a message and
  output bound.
- SSE lines are parsed into a fixed-capacity buffer with a hard maximum (e.g.
  64 KiB) and long lines error explicitly; loops and assertions follow the
  relevant `TIGER-SAFE-*` rules.
- Allocation failure, malformed provider output, timeouts, and cancellation
  are expected failures handled explicitly, not assertions.

## Package layout

```
build.zig, build.zig.zon
src/main.zig            entrypoint and subcommand dispatch
src/cli.zig             argument parsing (long-form flags)
src/config.zig          JSON config loading, env overrides
src/llm.zig             Message, Request, Event, Provider vtable
src/http.zig            bounded HTTP request/response + SSE line reader
src/provider/           openai.zig, openai_responses.zig, hyper.zig, google.zig, fake.zig
src/chat.zig            conversation loop, history, streaming output
src/verify.zig          diff scoping, adapter runner, Diagnostic model
src/verify/rules.zig    ripgrep/line-scanner rule engine and rule definitions
src/verify/adapters/    go.zig, tsjs.zig, java.zig, zig.zig
fixtures/               known-good/bad files per target language
```

## Provider contract

Keep the boundary small and explicit:

```zig
const Provider = struct {
    context: *anyopaque,
    stream_fn: *const fn (
        context: *anyopaque,
        request: *const Request,
        sink: *EventSink,
    ) Error!void,
    ...
};
```

- `Event` is a tagged union: text delta, thinking delta, tool call (unused at
  first), usage, done, error.
- `Request` has model, system prompt, message history, max output tokens,
  temperature, and provider-specific options.
- Streaming is first class; non-streaming providers can emit one text event and
  done.
- Timeouts, context/cancellation checks, response byte caps, bounded SSE line
  size, and no secret logging live in the shared HTTP/SSE helper.
- Tests use an in-process fake HTTP server and captured SSE fixtures. Live calls
  are behind a separate env-gated smoke test.

## Target languages for verification

All verification output is normalized to one `Diagnostic` shape (`path`,
`line_start`, `line_end`, `col`, `severity`, `rule_id`, `origin`, `message`)
so chat and diff filtering never care which language produced it.

| Language | Formatting / compiler checks | Custom rules |
| --- | --- | --- |
| Zig | `zig fmt --check`, `zig build test` | shared rg/line rules + `std.zig.Ast` only where AST precision is required |
| Go | `gofmt`, `go vet`, `go test`, `golangci-lint` | shared rg/line rules; `go/analysis` only for rules beyond golangci-lint |
| TypeScript / JavaScript | `prettier`/`tsc`, ESLint flat config | shared rg/line rules; local ESLint rules only where needed |
| Java | formatter (google-java-format/spotless), compiler | shared rg/line rules; Checkstyle/Error Prone only where needed |

Shared rules live in Hex core as ripgrep/line-scan checks where possible, with
AST/tool implementations only where a regex/indent check would be too noisy.
Every rule keeps its origin label. See `RULES.md` for the rule catalog, IDs,
origins, and enforcement mapping.

## Verification loop

Build the checking loop before the chat surface grows, and dogfood it while
writing Hex. Start with a ripgrep/line-scan rule engine; only escalate to AST
or compiler APIs when a check cannot be made useful without them.

1. Tier 0 rule engine (`rg --json` + line/indent scanner): run the lexical
   rules from `RULES.md` as hard errors and structural heuristics as advisory
   candidates.
2. Structural heuristics: run `MATKLAD-03`/`04`/`05` and function-length checks
   from `RULES.md`, with per-line/rule allowlists for false positives.
3. Tier 1 language tools: run the formatter, compiler/typechecker, tests, and
   ecosystem linters from the target-language table.
4. `hex verify` runs checks on changed files and filters diagnostics to added
   lines using `git diff -U0`, attributing structural diagnostics to added
   lines inside the affected range. It also enforces `HEX-WORKFLOW-01` (300
   added non-blank lines per block) from the diff itself.
5. After each assistant turn in chat, run `hex verify` and feed diagnostics back
   as a follow-up message. Keep this fast enough for interactive use.
6. Add the Go, TypeScript/JavaScript, and Java adapters in that order, each
   invoking its tools with bounded output and fixture-based tests.
7. Later additions (not MVP): golden tests, fuzzing, mutation testing,
   model-based and differential testing, optional AST-precise linter.

## Type checking and LSP

- MVP: one-shot compiler/typechecker diagnostics from the target-language
  table run by `hex verify` on changed files, normalized into `Diagnostic`.
- Post-MVP: persistent LSP sessions (`gopls`,
  `typescript-language-server`/`tsserver`, `jdtls`, `zls`) using JSON-RPC with
  bounded message sizes and timeouts, per-workspace initialization, file sync,
  and pull/pushed diagnostics. Hover/definition/references are explicit tool
  calls rather than automatic on every edit.
- LSP is complementary to rg/line rules; compilers/tests remain the
  authoritative gate. Fall back to one-shot checks if LSP is unavailable or
  times out.

## Milestones

| Milestone | Deliverable | Done when |
| --- | --- | --- |
| M0 | Zig skeleton, pinned toolchain, build/test steps, rg/line rule engine with line-length and function-length rules, plus HTTP/SSE risk spike | `zig build test` and `hex verify --rules-only` pass; a bounded SSE line can be read from a local HTTP server |
| M1 | `src/llm.zig` types, provider vtable, fake provider, stdin/stdout chat loop, config loading, arena/bounds policy | Chat works end-to-end against fake provider; tests cover loop, cancellation, and caps |
| M2 | OpenAI-compatible provider (streaming SSE) + local llama.cpp target | Streaming chat works against a local llama.cpp server, tested via fixture server |
| M3 | OpenAI Responses provider for luna/sol | Model selection switches provider; streaming works, tested via fixtures |
| M4 | Hyper provider | Live smoke test succeeds with Hyper credentials; wire format isolated in own adapter |
| M5 | Google Gemini provider | Live smoke test succeeds; streaming and errors normalized |
| M6 | `hex verify` diff-scoped checks wired into post-turn loop | A deliberately bad edit gets lint/test feedback injected into the next turn |
| M7 | Go and TypeScript/JavaScript adapters | Fixture repos catch style rules on added lines only |
| M8 | Java adapter | Fixture repo produces normalized diagnostics |
| M9 | Persistent LSP diagnostics client for one language (likely Go/Zig), with one-shot fallback | Diagnostic updates on file edit match one-shot typechecker; timeouts/caps tested |
| M10 | MVP hardening: flags/env config, clear errors, usage display, live smoke script | Fresh clone + config runs chat against all four provider targets; no secrets in logs |

## CLI shape for MVP

```
hex chat --provider local --model <model>
hex chat --provider openai --model luna
hex chat --provider hyper --model <model>
hex chat --provider google --model <model>
hex verify
```

Config lives in `~/.config/hex/config.json` with env var overrides for base URLs
and API keys. Session persistence is deferred; chat history is in memory.

## Explicitly out of scope for MVP

TUI, JSON state/control server, scheduling/background sessions, tool calls,
subagents, sandboxing, SQLite sessions, and the self-verification frame API.
Persistent LSP orchestration is post-MVP (see Type checking and LSP).
