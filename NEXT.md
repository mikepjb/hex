# NEXT

Handoff notes for a fresh hex session. Last work: `baf293a tui: read the frame
scalars without a snapshot, fast-path visibleWidth`.

## Where the UI slowdown stands

Fixed. A frame is no longer linear in transcript length, and a streaming turn
sits far inside the 50 ms animation tick.

Measured on the 704-entry session
`~/.local/share/hex/sessions/6e390dc45ebea926.json`:

| benchmark                          | original | now      |
| ---------------------------------- | -------- | -------- |
| `FrameRealSession/warm`            | 193.5 ms | 0.33 ms  |
| `FrameRealSession/keystroke`       | 193.2 ms | 0.26 ms  |
| `FrameRealSession/live_block`      | —        | 0.17 ms  |
| `FrameTranscript/entries=800`      | 151.6 ms | 0.33 ms  |
| `FrameTranscript/entries=400`      | 77.9 ms  | 0.21 ms  |
| `FrameTranscript/entries=100`      | 19.6 ms  | 0.15 ms  |
| `FrameKeystroke/entries=400`       | 12.4 ms  | 0.23 ms  |
| `FitVisibleRows/rows=40`           | —        | 0.065 ms |

What each of the five commits did:

1. `4dc1478` cache rendered transcript rows per entry, keyed on the entry's
   fields + inner width + expansion state. A running block is never cached (its
   spinner glyph comes off the animation clock).
2. `c41d570` move the streaming markdown block into a slot of its own and evict
   quarter-wise instead of `clear()`ing at 512 keys; reject a non-table before
   allocating in `parseTable` (piped prose: 316 µs -> 7.2 µs).
3. `0353ce1` reserve the transcript row slice once per frame from the cache's
   row total, and style each table cell once (it was styled twice: measure and
   draw).
4. `baf293a` read the frame scalars through `Engine.ActiveModal`/`Streaming`
   instead of taking a whole snapshot per key press and per tick; skip an SGR
   run whole and fast-path ASCII in `visibleWidth`.

## Benchmark harness

`internal/tui/bench_test.go`.

```
go test ./internal/tui -run '^$' -bench Benchmark -benchtime 50x

# the reported case: replay a real session through the frame path
HEX_BENCH_SESSION=~/.local/share/hex/sessions/6e390dc45ebea926.json \
  go test ./internal/tui -run '^$' -bench BenchmarkFrameRealSession -benchtime 50x
```

On this sandbox the default `GOCACHE` under `~/.cache/go-build` can fail with
`permission denied` when writing profile output; `GOCACHE=/tmp/gocache` works.
`go tool pprof` is not installed in this toolchain.

Use `-benchtime 50x` or more for these: at `20x` the run-to-run spread on this
machine is wide enough to hide a 10% change.

## Next steps

Nothing here is on the lag path any more. In rough value order:

1. **`StripANSI` over the whole screen** runs on every row every frame, ~28 µs
   of a 330 µs warm frame and it never changes on a redraw where nothing
   changed. A memo of "source row -> plain row" would make it free.
2. **`RenderLiveBlock/code` is 587 µs** — the largest single number left, and
   it is per streamed token because the live block's key is its whole text. It
   is chroma tokenising the fenced block again. Tokenise only the changed tail,
   or cache per fence.
3. **`RenderDiffLines/lines=256` is 1.1 ms**, still the most expensive single
   render in the tree, though the transcript path only ever asks for a bounded
   preview now (`RenderDiffPreview`).
4. **Wire the benchmarks into a regression gate.** `internal/tui/tui_test.go` is
   already the correctness net; nothing stops a future change from re-growing a
   frame.

## Things worth knowing before editing `internal/tui`

- `entryRowCache` (`transcript_cache.go`) keys on the fields `renderEntry`
  reads; if you add a field that render reads, add it to `sameRenderedEntry` or
  the cache will serve stale rows. `TestTranscriptCache*` pins the behaviour.
- A block whose rendering depends on the animation clock must not be cached:
  `entryAnimates` walks `Running` down the child tree.
- `MarkdownRenderer.Render` is the completed-block map and `RenderLive` is the
  streaming slot. Do not send streaming text through `Render`.
- A table cell is resolved once (`styledCell`: styled text, raw markdown,
  measured width). Crop on `raw`, never on `text`: `stripInlineMarkup` does not
  know about SGR, so cropping styled text counts escapes as columns and empties
  the cell.
- `parseTable` rejects on the delimiter row before splitting the header;
  `tableCellCount` must agree with `splitTableRow`, including `\|`.
- `visibleWidth` fast-paths printable ASCII and skips escape runs whole; the
  escape terminator rule (first byte in `[a-zA-Z]`) is load-bearing for
  malformed input.
- `RenderDiffLines` is the full render and is still used by the tests; the
  transcript path goes through `App.diffPreviewLines` -> `RenderDiffPreview`,
  which takes `keep_tail`.
- `classifyDiffRows`/`renderRow` in `internal/tui/diff.go` is the single place
  the diff row rules live. Add a row kind there, not in the callers.
- Existing measurements in comments are real numbers from this machine, not
  estimates.
