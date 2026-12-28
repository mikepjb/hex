# NEXT

Handoff notes for a fresh hex session. Last work: `ac2d306 tui: keep a
frame's allocations flat in transcript length`.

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

Then four more blocks landed on top of those five (see "Second pass" below).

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

## Second pass

Four commits after the table above, all on the same frame path:

| benchmark                     | before  | after   | commit    |
| ----------------------------- | ------- | ------- | --------- |
| `FrameRealSession/warm`       | 302 µs  | 252 µs  | `cd95448` |
| `FrameRealSession/keystroke`  | 339 µs  | 289 µs  | `cd95448` |
| `FrameKeystroke/entries=400`  | 241 µs  | 175 µs  | `cd95448` |
| `RenderLiveBlock/code`        | 520 µs  | 1.4 µs  | `01bbd5a` |
| stream *inside* an open fence | 550 µs  | 46 µs   | `01bbd5a` |
| `RenderLiveBlock/table64`     | 515 µs  | 298 µs  | `c475975` |
| `RenderLiveBlock/table12`     | 106 µs  | 67 µs   | `c475975` |
| `RenderLiveBlock/prose_x8`    | 205 µs  | 180 µs  | `c475975` |
| `RenderTranscriptLines/100`   | 52 µs   | 22 µs   | `c475975` |

1. `cd95448` memoise `StripANSI` over the screen rows (`plainRowCache`,
   positional per row: a scroll re-strips, which is correct, just not cached).
2. `01bbd5a` memoise highlighted code-fence rows per `(lang, code, width)` and
   the fence lexer per language. The live block's key is its whole text, so a
   token re-rendered the fence; now only the one changed line tokenises. Note the
   bench as written appends its token *after* the closing fence and so returns
   early — the 550→46 µs number is the real streaming shape, measured with a
   throwaway probe against a clean `HEAD` checkout.
3. `c475975` build the ANSI colour sequences without `fmt.Sprintf` (391 ns →
   153 ns a call; these run ~94 times per frame).
4. `8b5a38c` hoist the inline-markup `Replacer` out of `stripInlineMarkup`
   (1.3 µs → 312 ns; called per overflowing table cell per render).

### Third pass: the table

`RenderLiveBlock/table64` was the largest live-block number, so three more
commits went at the table render:

| benchmark                    | before | after | commit    |
| ---------------------------- | ------ | ----- | --------- |
| `RenderLiveBlock/table64`    | 515 µs | 75 µs | all three |
| `RenderLiveBlock/table12`    | 106 µs | 21 µs | all three |
| `BenchmarkParseTable/rows=64` | 34 µs | 15 µs | `a36779c` |

1. `8f2ed9f` build the table's fixed punctuation once (`tableFrame`) instead of
   nine `fgText` calls per row — 1.1 µs of a 1.5 µs row.
2. `c5655c3` memoise resolved rows keyed on the joined cell texts plus
   `is_header`. A table streamed one row at a time visits its 65 rows 2144
   times, so 97% of the styling was recomputed. The returned slice is shared
   and read-only.
3. `a36779c` `splitTableRow` fast path: a row with no backslash splits with
   `strings.Split`, 178 ns against 737 ns for the escape-aware byte loop.

`renderResolvedRow` ×65 is now the whole remaining cost of a table (49 µs of a
50 µs `renderTable`); parse 18 µs, resolve hits 7 µs, widths 0.5 µs.

### Fourth pass: prose and the allocation gate

| benchmark                    | before | after | commit    |
| ---------------------------- | ------ | ----- | --------- |
| `RenderLiveBlock/prose_x8`   | 180 µs | 7 µs  | `4b2c29e` |
| `RenderLiveBlock/prose`      | 16 µs  | 1.5 µs| `4b2c29e` |
| `FrameRealSession/warm`      | 252 µs | 205 µs| `ac2d306` |
| `FrameRealSession/keystroke` | 289 µs | 205 µs| `ac2d306` |
| `FrameTranscript/entries=800`| 293 µs | 246 µs| `ac2d306` |

1. `4b2c29e` memoise rendered prose lines keyed on `(raw line, width)`. The
   prose counterpart of `codeRow`: a streamed 8-block reply visits 3648 lines
   against 68 distinct ones, and `wrapPlain` is 5.8 µs a long line.
2. `ac2d306` stop allocating per transcript entry on a warm frame. Two string
   builds to look something up in an *empty* map: `entryExpanded` built an
   expansion key per tool entry, and `appendEntryLines` built the click target
   per expandable entry (266 of them on an 800-entry transcript). The click
   target is a pure function of the entry, so it is now cached in the row slot.
   A warm frame went from 644 allocations at 800 entries to 112, flat.

**The allocation gate exists now.** `frame_alloc_test.go` compares allocations
at 100 and 800 entries and fails if a frame allocates per entry
(`per_entry_budget` 0.25). Allocations were the only signal that caught these
two: neither moved a correctness test, and timings sat in a noise band.

`RenderDiffLines/lines=256` (1.4 ms) was inspected and left alone: nothing on
the frame path calls it any more. All three transcript call sites go through
`App.diffPreviewLines` -> `RenderDiffPreview`, which is 40-61 µs at
`max_rows=6`. Of that, classification of 255 lines is 5 µs, so the preview is
already dominated by the rows it actually highlights.

### Fifth pass: the joined transcript

The join was the last per-frame whole-transcript copy: `appendEntryLines`
concatenated every cached block's rows into two fresh slices, 3167 rows and
160 KB on the 704-entry real session, and then `renderChatViewport` copied a
screenful out of the result. Now the join itself is memoised, and a warm frame
only compares.

| benchmark                        | before  | after   | allocs before | allocs after |
| -------------------------------- | ------- | ------- | ------------- | ------------ |
| `FrameRealSession/warm`          | 205 µs  | 156 µs  | 386 KB / 120  | 223 KB / 117 |
| `FrameRealSession/keystroke`     | 205 µs  | 154 µs  | 389 KB / 141  | 225 KB / 136 |
| `FrameRealSession/live_block`    | 99 µs   | 111 µs  | 166 KB / 27   | 150 KB / 31  |
| `FrameTranscript/entries=800`    | 246 µs  | 167 µs  | 302 KB / 112  | 254 KB / 109 |
| `RenderTranscriptLines/entries=400` | 22 µs | 32 µs  | —             | **0 B / 0**  |

That last row is the point: `renderTranscriptLines` (the transcript render alone,
no snapshot clone, no fit) now allocates nothing at all on a warm frame at 400
entries. `FrameRealSession/warm` still allocates 223 KB, and 197 KB of it is
`Engine.Snapshot`'s `slices.Clone` of the 704-entry slice — see the next steps.

What changed:

- `entryRowCache.transcriptRows` returns the memoised join when
  `allHit` says every slot still matches its entry, its width and its expansion
  state. `allHit` is the compare-only half of a frame: it renders nothing, so
  the join is skipped on the strength of it.
- `capToLen` clamps the returned slices' capacity to their length, because
  `renderTranscriptLinesWithMeta` appends the live block and the queued prompts
  to them; without the clamp that append would write into the memoised join.
- `truncate` now only clears the join when the slot count actually moved (it is
  called every frame and used to reassign `slots` unconditionally).
- `rowsFor` says `entryAnimates` at the top, so `allHit` asks the same question
  and a running block - never cached - forces the join to rebuild. Its rows come
  from the render pass, not from a slot: do not give an animating entry a slot.

`TestTranscriptJoin*` pins the four ways the join can go stale (a rewrite in
place, a resize, a running block, a reorder), that it is reused while nothing
changes (`&first[0] == &second[0]`), and that a live block does not overwrite it.

### Sixth pass: the snapshot and the compare

Two blocks, the two remaining items from the fifth pass's list:

| benchmark                          | before       | after        | allocs before | allocs after |
| ---------------------------------- | ------------ | ------------ | ------------- | ------------ |
| `BenchmarkSnapshot/entries=1600`   | 220 µs / 467 KB | 0.19 µs / 0 B | 1 | 0 |
| `FrameTranscript/entries=800`      | 207 µs / 254 KB | 29 µs / 17 KB | 109 | 108 |
| `FrameRealSession/warm`            | 223 KB / 117 | 18 KB / 116  | 117 | 116 |
| `FrameRealSession/keystroke`       | 225 KB / 136 | 20 KB / 131  | 136 | 131 |
| `RenderTranscriptLines/entries=400`| 32 µs        | 81 ns        | 0 | 0 |

1. `5598131` **`publishEntries` replaces the snapshot's `slices.Clone` of the
   entry slice** (197 KB of the 223 KB a warm frame allocated). The transcript is
   append-only: `appendEntryLocked` is the only writer, a session switch/load
   replaces the slice wholesale, nothing rewrites an element in place. So a
   snapshot can share the array — clamped to its length (`entries[:len:len]`)
   so a reader cannot append into the engine's spare capacity. `persistSession`
   takes the same view. `TestSnapshotSharesTheTranscriptReadOnly` pins the
   sharing and the clamp (it fails with `len 2, cap 8` if the clamp is dropped);
   `TestSnapshotDoesNotCopyTheTranscriptWithLength` gates on *bytes*, because a
   clone is one allocation at any length and a count gate would not see it.
   TUI tests that rewrite an entry must clone the snapshot first: `replayThroughApp`
   now does.
2. `c82e1bf` **reuse the join by engine revision** instead of comparing 704
   entries. `Engine.transcript_revision` is bumped by `appendEntryLocked` and by
   a session switch/load, and travels on `StateSnapshot.TranscriptRev`
   (`json:"-"`). `entryRowCache.revIsCurrent` is the O(1) half of `allHit`: equal
   revision, equal expansion generation, equal join count, nothing animating.
   Three things it must not be fooled by, each pinned in `TestTranscriptRevision*`:
   - **expansion** is app state, so no engine revision sees a click. `App.expansion_rev`
     counts writes and *all* writes go through `App.setExpanded` — a direct
     `app.subagent_expanded[k] = v` would silently defeat the fast path.
   - **a running block** draws the spinner and is never cached, so `joined_animates`
     records that a join contained one and forces the comparing path until a
     settle clears it.
   - **a hand-built snapshot** has revision 0 and falls through to the comparing
     path; tests that build `StateSnapshot` literals therefore still exercise it.
   The join's entry count is tracked in `joined_count`, not read off
   `len(cache.slots)`: `reserve` grows `slots` to the incoming length with empty
   rows, so a transcript that merely grew compares equal to the old slot count.

Remaining, in rough value order:

1. **`sameRenderedEntry` on the comparing path** is still 16 field compares plus
   a recursive `Children` walk per entry (57 µs at 800 entries). Only frames that
   take it pay — a hand-built snapshot, a toggle, or the frame a running block
   settled on — so this is now cold-path work, not frame work.
2. **`FrameRealSession/live_block` is 150 KB / 55 allocs**: the live markdown
   block is a fresh string per token and re-renders per frame. `RenderLiveBlock`
   is already 1.4 µs for code and 7 µs for `prose_x8`, so what is left is the
   row slice copies, not the rendering.
3. **`visibleWidth` on an already-styled string** is ~147 ns for a styled 40-char
   cell against 37 ns plain (every byte of an SGR run is walked by `skipEscape`).
   `229238b` took the redundant measurement out of the table crop path
   (`truncatePlainWidth` carries the width `clipColumns` already computed) and
   added a markerless fast path to `stripInlineMarkup`: a plain overflowing cell
   crops in 255 ns, down from 420. A cell with `` `code` `` in it is still ~500 ns,
   and the cost is the `strings.Replacer`, not the measuring — replacing it by
   hand needs care because the existing one matches `**` before `` ` ``.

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

**`git add` / `git commit` do not work in this sandbox.** `renameat2` between
two different directories returns `EXDEV` here, and git 2.98 stages loose
objects in `.git/objects/incoming-*` then renames them into `.git/objects/ab/…`,
so both abort with `unable to migrate temporary objects`. `git hash-object -w`,
`git commit-tree` and `git update-ref` write directly and work; the plumbing
helper that rebuilds the tree from the index and commits it lives at
`.git/plumb/commit.py` (untracked, inside `.git`). Full write-up in `TASKS.md`.
`internal/verify`'s `TestVerifyDiffAdditionsMaxInGitRepo` fails here for the same
reason, on clean `HEAD` too.

Use `-benchtime 50x` or more for these: at `20x` the run-to-run spread on this
machine is wide enough to hide a 10% change.

## Things worth knowing before editing `internal/tui`

- `entryRowCache` (`transcript_cache.go`) keys on the fields `renderEntry`
  reads; if you add a field that render reads, add it to `sameRenderedEntry` or
  the cache will serve stale rows. `TestTranscriptCache*` pins the behaviour.
- `entryRow.expand_key` is cached beside the rows because it is a pure function
  of the entry. Rebuilding it per frame was 266 allocations on an 800-entry
  transcript. Do not move it back into `appendEntryLines`; the keys also become
  `app.subagent_spans`, so a blank key is not a harmless cache miss - it is a
  click that expands nothing (this was tried and reverted).
- `entryExpanded` short-circuits on an empty expansion map before building a
  key. `isExpanded` returns false for every key when the map is empty, so the
  shortcut cannot change an answer - `TestEntryExpandedShortCircuitsOnEmptyState`
  pins that.
- A warm frame must not allocate per transcript entry. `frame_alloc_test.go` is
  the gate: allocations at 100 and 800 entries, fail if they grow with length.
- A block whose rendering depends on the animation clock must not be cached:
  `entryAnimates` walks `Running` down the child tree.
- `MarkdownRenderer.Render` is the completed-block map and `RenderLive` is the
  streaming slot. Do not send streaming text through `Render`.
- `codeRow` in `markdown.go` is the one place a fenced code line is turned into
  a row; both `renderUncached` and the live path go through it, so it is also
  the only place that memo can be bypassed.
- A table cell is resolved once (`styledCell`: styled text, raw markdown,
  measured width). Crop on `raw`, never on `text`: `stripInlineMarkup` does not
  know about SGR, so cropping styled text counts escapes as columns and empties
  the cell.
- `parseTable` rejects on the delimiter row before splitting the header;
  `tableCellCount` must agree with `splitTableRow`, including `\|`.
- `plainRowCache` (`plain_cache.go`) is positional on the screen row, not keyed
  by transcript entry: a scroll is a different row per position and must miss.
  `TestPlainRowCache*` pins it, including across a scroll and a resize.
- `MarkdownRenderer.code_rows` / `code_lexers` memoise per *line*, keyed on
  `(lang, code, width)`; the key must keep all three or a language or width
  change serves the wrong row. Cleared whole at 256 entries, never evicted
  individually. `TestCodeRow*` pins equivalence against `renderUncached`.
- The colour builders in `theme.go` emit the escapes by hand now; the exact
  bytes are pinned by `TestColorBuilders*` and the fg/bg prefixes are split
  (`ansi_fg_prefix` vs `ansi_bg_only_prefix`) because `fgBgText` emits one
  sequence and `bgSeq` emits another.
- `stripInlineMarkup` shares one package-scope `Replacer`; the table crop calls
  it per overflowing cell per render, so do not move it back inside.
- `tableFrame` holds the table's pre-styled punctuation, built once in
  `NewMarkdownRenderer`. `renderResolvedRow` and `tableRule` must take those
  strings, not call `fgText` per row.
- `MarkdownRenderer.row_cache` keys a resolved table row on the cells joined
  with NUL plus `is_header`; both halves matter (a header and a body row with
  the same words resolve differently). It returns a **shared** slice — read it,
  never write to it. Cleared whole at 512 entries.
- `splitTableRow` has two paths: a no-backslash `strings.Split` fast path and
  the escape-aware byte loop. `tableCellCount` must agree with whichever runs,
  and `\|` must only ever reach the byte loop.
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
