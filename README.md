# Hex

Hex is an agent harness, built to be very simple and focus on these three
high-level features:

- Orchestration
- Verification
- Background / Scheduling

## Orchestration

Hex is purpose built to make changes in a way that breaks problems down into
human-reviewable sized chunks. Even if the change can be fully verified through
some other automation, what matters working in a way that makes communcation
easier with humans, whether that is the user trying to build a mental model in
their head or a peer reviewing the changes in a PR.

Tasks get broken down into independent reviewable change blocks of at most 300
added non-blank lines across all files in that block (tests included; blank
lines and vendored/license files excluded). This is a per-block/PR limit, not a
per-file limit; larger work is split into sequential blocks that make sense by
themselves.

Hex in it's system prompt has a set of rules for how this should be done i.e
migrations should be done first and always in complete isolation.

### Orchestration in more detail

- Use a todo like tool call to keep track of tasks (sidebar instead of convo
  area?)
- Allow user to pick up a task and in that case, tutor/guide them on it. (maybe
  this doesn't need any work and you can just do the work TBH).

## Verification

Hex places a high importance on verification, I don't know how we're going to do
that yet other than to look to make something like a generalised linter (most
likely we will delegate depending on language i.e golangci-lint with custom
rules around say, no allocations. This may very well spin out into it's own side
project however, ideally it's embedded so that hex remains a singular tool used
to command automation.

- All activity essentially is going to loop, if an edit/bloc to review happens:
    - lint it
    - lsp
    - tests (integration > unit)
    - snapshot/expect and golden tests
    - property-based testing, fuzzing
    - model based testing, differential testing (comparing two impls), contract
      tests
    - mutation testing
    - agent verification? starting point for enforcing rules until something
      more deterministic comes in?

- formal testing? TLA+?
- reference poteto pyramid where codebase > static analysis > verification >
  prose > human review. Another point here is that big AGENTS/prose burns token.
  - prose includes AGENTS.md, skills, rules
  - prose is also something that is interpreted differently by different models
    and you should eval to check it's interpretation which costs even more
    tokens!

### Verification in more detail

Verification should probably only be done on the diffs being added (unless being
told to do so i.e a task to clean up the codebase kinda thing) - this is because
otherwise all the rules we enforce will bloat every PR/change we want to add in
codebases with multiple actors.

Some lint/rule ideas:

- No line >100 cols (from tigerstyle, better readability)
- tool formatted (zig fmt/go fmt/black etc) although only for languages where
  this is already the case? Feels like java it might get a bit funky.
- no comments? why? does this force better readability? is it a liability of
  having something that can't be verified and can be outdated? exception for
  docstrings or package level comments describing purpose of package/module?
  where do we draw the line here?
- Blank-line grouping hygiene: keep related imports/consts together, separate
  logical groups/types/functions/tests with a single blank line, and never
  remove blank lines to game a line budget; reviewable chunk size is measured
  in added non-blank lines (e.g. <=300 per group, excluding blank lines and
  vendored/license files). Source: `readability + tigerstyle + workflow`.

Each lint/rule should have a source/origin label i.e `tigerstyle` to give
context for WHY the lint/rule is being applied in the first place, and/or maybe
tags? i.e `readability + tigerstyle`.

## Background / Scheduling

Like verification above it's unclear how this will be implemented. However I do
have some ideas such as having specific background sessions that operate in a
single directory (like a notes repo) and have a daemon to facilitate waiting to
execute (i.e every 30 mins, scan for new contributions/issues raised on a
project).

## Self-verification

Hex can operate in a server mode, which allows another harness (or hex itself)
to interact with it getting a JSON response of the state of program during
execution i.e what flags are set, whether a modal is being shown, the
conversation history of a chat etc.

Hopefully the responses can be given frame by frame kinda thing so we can see if
say a block keeps changing size, the LLM will see width as numbers and realise
it's not stable is my hope and be able to resolve the jank without actually
visually seeing it.

## License

Unless otherwise noted, this repository is licensed under the
[MIT License](LICENSES/MIT.txt).

Third-party code retains its original licensing; see its source headers
and accompanying license or notice files.
