# NEXT

Handoff notes for a fresh hex session. Last work: `65e8a7e tui: bound diff
preview rendering and cache the diff lexer`.

## Where the UI slowdown stood

The TUI re-renders the whole transcript on every frame: every keystroke and
every streamed token. Frame cost was linear in transcript length. Diff
rendering was 87% of it and is fixed; the rest is still O(transcript).

Measured on the 704-entry session
`~/.local/share/hex/sessions/6e390dc45ebea926.json`:

| benchmark                            | before   | after   |
| ------------------------------------ | -------- | ------- |
| `FrameRealSession/warm`              | 193.5 ms | 27.5 ms |
| `FrameRealSession/keystroke`         | 193.2 ms | 28.1 ms |
| `FrameTranscript/entries=800`        | 151.6 ms | 10.8 ms |
| `FrameTranscript/entries=400`        | 77.9 ms  | 5.5 ms  |
| `FrameTranscript/entries=100`        | 19.6 ms  | 1.4 ms  |

28 ms per keystroke is still above the 50 ms animation tick once a turn is
also streaming, so typing during a reply is still sluggish.

## Benchmark harness

`internal/tui/bench_test.go`, committed in `8758c9c`.

```
go test ./internal/tui -run '^$' -bench Benchmark -benchtime 20x

# the reported case: replay a real session through the frame path
HEX_BENCH_SESSION=~/.local/share/hex/sessions/6e390dc45ebea926.json \
  go test ./internal/tui -run '^$' -bench BenchmarkFrameRealSession -benchtime 20x
```

On this sandbox the default `GOCACHE` under `~/.cache/go-build` can fail with
`permission denied` when writing profile output; `GOCACHE=/tmp/gocache` works.
`go tool pprof` is not installed in this toolchain.

Useful benchmarks to watch: `BenchmarkFrameTranscript` (scaling with
transcript length), `BenchmarkFrameKeystroke` (the path a typed character
takes), `BenchmarkRenderLiveBlock` (per-block-type streaming cost),
`BenchmarkFrameTranscriptExpanded` (Ctrl+X with every tool expanded).

## Next steps

1. **Cache rendered transcript rows per entry.** The remaining 27 ms is still
   O(transcript): all 704 entries re-render every frame though only one thing
   changed. Key each entry's rows on its content hash + inner width +
   expansion state so a keystroke or streamed token costs O(visible rows).
   This is the change that stops the lag growing with conversation length at
   all. Watch `BenchmarkFrameKeystroke` and `BenchmarkFrameTranscript`.

2. **Split the markdown cache per block.** `MarkdownRenderer.Render` keys on
   the whole block text, so the live streaming block is a new key on every
   token and never hits. The cache `clear()`s at 512 keys, which drops every
   completed block's cached render; a streamed prose block re-renders ~16 µs
   per token against a hit, a 64-row table ~424 µs. Separate the streaming
   slot from the completed-block map, and evict selectively instead of
   clearing everything. Watch `BenchmarkRenderLiveBlock`.

3. **Bound `parseTable`'s scan.** `parseTable` (`internal/tui/markdown_table.go`)
   is called from `renderUncached` for every line that contains a `|`, and
   rescans from every candidate header row, so a long streamed table
   compounds. This is the other active session's reported case (it was working
   on markdown tables). Watch `BenchmarkParseTable`.

4. **Check the per-frame engine snapshot.** `Engine.Snapshot` clones the
   whole entry slice (`slices.Clone`) and `RenderRows`, `CursorPosition` and
   `recordFrame` each take one, so a frame takes several. `BenchmarkSnapshot`
   says 166 µs at 1600 entries, so it is not the bottleneck yet, but it grows
   with the same linear shape. Worth a cheap guard (a version counter) once
   step 1 lands.

5. **Wire the benchmarks into a regression gate** once the numbers settle.
   Not urgent: `internal/tui/tui_test.go` is already the correctness net.

## Things worth knowing before editing `internal/tui`

- `RenderDiffLines` is the full render and is still used by the tests; the
  transcript path goes through `App.diffPreviewLines` ->
  `RenderDiffPreview`, which takes `keep_tail` (a collapsed tool row keeps the
  diff's opening rows; a running tool keeps its most recent rows).
- `classifyDiffRows`/`renderRow` in `internal/tui/diff.go` is the single place
  the diff row rules live. Add a row kind there, not in the callers.
- `visibleWidth`/`fitVisible`/`wrapPlain` in `internal/tui/width.go` walk SGR
  escapes rune by rune and are called per row per frame; anything that
  reduces calls to them shows up in `BenchmarkFitVisibleRows`.
- Existing measurements in comments (e.g. the 2 ms `lexers.Match` figure)
  are real numbers from this machine, not estimates.
