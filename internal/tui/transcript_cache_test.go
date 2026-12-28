package tui

import (
	"slices"
	"strings"
	"testing"

	"hex/internal/engine"
)

// The transcript cache is what stops frame cost growing with conversation
// length, so these tests pin the two things it can get wrong: serving rows
// that a changed entry (or changed expansion state) should have invalidated,
// and serving rows for the wrong block after the transcript shifts.

func cachedTranscriptLines(t *testing.T, app *App, entries []engine.Entry) []string {
	t.Helper()
	return app.renderTranscriptLines(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in)
}

// replayThroughApp appends n entries to the real session through the engine
// path, so the cache sees the same slice growth an interactive turn produces.
// It hands back a copy: a snapshot shares the engine's entry slice now, so a
// test that rewrites an entry to simulate a streamed token would otherwise be
// editing the engine's own transcript.
func replayThroughApp(t *testing.T, n int) (*App, []engine.Entry) {
	t.Helper()
	app := benchApp(t, benchEntries(n))
	entries := slices.Clone(app.engine.Snapshot().Session.Entries)
	cachedTranscriptLines(t, app, entries)
	return app, entries
}

func TestTranscriptCacheHitsOnUnchangedEntries(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	if got := len(app.transcript_cache.slots); got != len(entries) {
		t.Fatalf("cache holds %d slots for %d entries", got, len(entries))
	}
	// Every kind was rendered at least once, so a second frame must serve the
	// cached rows for all of them rather than re-rendering a subset.
	for index, slot := range app.transcript_cache.slots {
		if slot.rows == nil {
			t.Fatalf("entry %d (%s) was not cached", index, entries[index].Kind)
		}
	}
}

func TestTranscriptCacheInvalidatesOnContentChange(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	// Rewrite one assistant turn in place, the way a streamed token lands.
	target := slices.IndexFunc(entries, func(entry engine.Entry) bool {
		return entry.Kind == engine.EntryAssistant
	})
	if target < 0 {
		t.Fatal("bench transcript has no assistant entry")
	}
	entries[target].Content += "\n\nan appended paragraph"

	if got := cachedTranscriptLines(t, app, entries); !strings.Contains(
		strings.Join(got, "\n"), "an appended paragraph",
	) {
		t.Fatal("cache served stale rows after the entry content changed")
	}
}

func TestTranscriptCacheInvalidatesOnExpandCollapse(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	collapsed := cachedTranscriptLines(t, app, entries)
	app.toggleAllDetails()
	expanded := cachedTranscriptLines(t, app, entries)
	if len(expanded) <= len(collapsed) {
		t.Fatalf("expanded transcript has %d rows, collapsed has %d: cache ignored the toggle",
			len(expanded), len(collapsed))
	}
	app.toggleAllDetails()
	if got := cachedTranscriptLines(t, app, entries); !slices.Equal(got, collapsed) {
		t.Fatal("collapsing again did not reproduce the collapsed rows")
	}
}

func TestTranscriptCacheInvalidatesOnWidthChange(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	narrow := app.renderTranscriptLines(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in)
	wide := app.renderTranscriptLines(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in-20)
	if slices.Equal(narrow, wide) {
		t.Fatal("a narrower width reused the wider render")
	}
}

func TestTranscriptCacheDropsRowsForRemovedEntries(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	short := entries[:10]
	cachedTranscriptLines(t, app, short)
	if got := len(app.transcript_cache.slots); got != len(short) {
		t.Fatalf("cache holds %d slots after the transcript shrank to %d", got, len(short))
	}
	// A session load replaces the transcript wholesale; the new entries must
	// not be served the old session's rows just because the indexes line up.
	app.transcript_cache.invalidate()
	replacement := entries[20:30]
	lines := cachedTranscriptLines(t, app, replacement)
	for _, entry := range replacement {
		if strings.Contains(strings.Join(lines, "\n"), entry.Summary) {
			continue
		}
		if entry.Summary != "" {
			t.Fatalf("replacement entry %q missing from the transcript", entry.Summary)
		}
	}
}

func TestTranscriptCacheSkipsRunningBlocks(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	running := engine.Entry{
		Kind:    engine.EntrySubagent,
		Summary: "delegate_subagent",
		Running: true,
		Children: []engine.Entry{
			{Kind: engine.EntryTool, Summary: "grep the tree", Running: true},
		},
	}
	lines := cachedTranscriptLines(t, app, append(entries, running))
	if !strings.Contains(strings.Join(lines, "\n"), "grep the tree") {
		t.Fatal("running subagent's children were not rendered")
	}
	if got := len(app.transcript_cache.slots); got != len(entries)+1 {
		t.Fatalf("cache holds %d slots, want room for %d entries", got, len(entries)+1)
	}
	if app.transcript_cache.slots[len(entries)].rows != nil {
		t.Fatal("a running entry's rows were cached; its spinner changes every frame")
	}
}

// TestEntryExpandedShortCircuitsOnEmptyState pins the shortcut that keeps a warm
// frame from allocating an expansion key per tool entry. isExpanded must agree
// either way: the shortcut is only correct because an empty expansion map
// reports false for every key.
func TestEntryExpandedShortCircuitsOnEmptyState(t *testing.T) {
	app := benchApp(t, benchEntries(5))
	tool := engine.Entry{Kind: engine.EntryTool, ToolCallID: "call-1", Summary: "edit"}
	subagent := engine.Entry{Kind: engine.EntrySubagent, ToolCallID: "call-2"}

	for _, entry := range []engine.Entry{tool, subagent} {
		if app.entryExpanded(entry) {
			t.Fatal("a fresh app reported a block expanded")
		}
	}
	key := entryExpandKey(tool)
	app.setExpanded(key, true)
	if !app.entryExpanded(tool) {
		t.Fatal("an expanded tool entry did not report expanded")
	}
	if app.entryExpanded(subagent) {
		t.Fatal("expanding a tool entry leaked to a subagent")
	}
	// And the shortcut must not change what a folded entry says.
	app.subagent_expanded = map[string]bool{}
	app.expansion_rev++
	if app.entryExpanded(tool) {
		t.Fatal("a folded entry reported expanded")
	}
}

// The join memo is the cache's second half: the per-entry rows are memoised, and
// so is the transcript they concatenate to. What it can get wrong is serving a
// join that stopped matching the slots, so these pin the two ways a frame can
// change the transcript: an entry that renders something new, and a running
// block whose rows are never cached at all.
func TestTranscriptJoinIsReusedWhileNothingChanges(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	first, keys := app.renderTranscriptLinesWithMeta(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in)
	second, second_keys := app.renderTranscriptLinesWithMeta(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in)
	if len(first) != len(second) || len(keys) != len(second_keys) {
		t.Fatalf("warm frame changed the transcript shape: %d/%d rows, %d/%d keys",
			len(first), len(second), len(keys), len(second_keys))
	}
	if !slices.Equal(first, second) || !slices.Equal(keys, second_keys) {
		t.Fatal("warm frame did not reproduce the transcript rows and keys")
	}
	// The memo is the reason the warm frame is cheap, so it has to actually be
	// the same slice: a copy here is the 160 KB the memo exists to skip.
	if &first[0] != &second[0] {
		t.Fatal("warm frame rebuilt the transcript join instead of reusing it")
	}
}

// TestTranscriptJoinSurvivesALiveSplit covers the split between the transcript
// and the sections appended after it: the live block is added by the caller, not
// by the join, and must not write into the memoised rows the next frame reads.
func TestTranscriptJoinSurvivesALiveSplit(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	quiet := engine.StateSnapshot{Session: engine.Session{Entries: entries}}
	before, _ := app.renderTranscriptLinesWithMeta(quiet, bench_chat_in)

	live := quiet
	live.LiveContent = bench_prose
	streamed, _ := app.renderTranscriptLinesWithMeta(live, bench_chat_in)
	if len(streamed) <= len(before) {
		t.Fatalf("live block added %d rows to a %d-row transcript", len(streamed), len(before))
	}
	// The transcript itself must be untouched: the live block was appended to a
	// copy, not over the top of the memoised rows.
	after, _ := app.renderTranscriptLinesWithMeta(quiet, bench_chat_in)
	if !slices.Equal(before, after) {
		t.Fatal("a live block overwrote the memoised transcript rows")
	}
}

// TestTranscriptJoinInvalidatesOnRunningBlock: a running block draws the
// spinner, so its rows are never cached and the join cannot be reused from the
// previous frame.
func TestTranscriptJoinInvalidatesOnRunningBlock(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	running := engine.Entry{
		Kind:    engine.EntrySubagent,
		Summary: "delegate_subagent",
		Running: true,
	}
	entries = append(entries, running)
	first, _ := app.renderTranscriptLinesWithMeta(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in)
	entries[len(entries)-1].Running = false
	entries[len(entries)-1].Label = "finished"
	second, _ := app.renderTranscriptLinesWithMeta(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in)
	if slices.Equal(first, second) {
		t.Fatal("finishing a running block reused the join from its spinner frame")
	}
	if !strings.Contains(strings.Join(second, "\n"), "finished") {
		t.Fatal("the finished block's rows are missing from the transcript")
	}
}

// TestTranscriptJoinInvalidatesOnWidthChange pins the join's width: a resize
// re-renders every block, so the join cannot be reused at the new width.
func TestTranscriptJoinInvalidatesOnWidthChange(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	snap := engine.StateSnapshot{Session: engine.Session{Entries: entries}}
	narrow, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in-20)
	wide, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if slices.Equal(narrow, wide) {
		t.Fatal("a resize reused the join rendered at the old width")
	}
	// And going back to the original width must reproduce it, not serve the
	// narrower rows the resize left in the join.
	again, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if !slices.Equal(wide, again) {
		t.Fatal("resizing back did not reproduce the wider join")
	}
}

// TestTranscriptJoinInvalidatesOnRewriteInPlace covers the transcript entry the
// engine rewrites rather than appends: the join is only valid while every slot
// still matches its entry, so a rewritten slot must force the rebuild even
// though the slot count, the width and the expansion state never moved.
func TestTranscriptJoinInvalidatesOnRewriteInPlace(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	snap := engine.StateSnapshot{Session: engine.Session{Entries: entries}}
	before, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)

	slices.Reverse(entries)
	after, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if slices.Equal(before, after) {
		t.Fatal("reordered entries reused the join from the order they were in")
	}
	if !slices.Equal(after, reverseTranscript(t, app, entries)) {
		t.Fatal("the rebuilt join does not match a fresh render of the reordered entries")
	}
}

// reverseTranscript renders entries through a second app, so the comparison
// above is against an unwarmed cache rather than against the join under test.
func reverseTranscript(t *testing.T, app *App, entries []engine.Entry) []string {
	t.Helper()
	fresh := benchApp(t, nil)
	fresh.markdown = app.markdown
	rows, _ := fresh.renderTranscriptLinesWithMeta(engine.StateSnapshot{
		Session: engine.Session{Entries: entries},
	}, bench_chat_in)
	return rows
}

// The revision fast path is the difference between a frame that compares every
// entry field by field (57 us on the 800-entry transcript) and one that compares
// four scalars. What it can get wrong is trusting a revision that did not move
// when the rows did, so these pin each way that can happen.
func TestTranscriptRevisionReusesTheJoinWithoutComparing(t *testing.T) {
	app, _ := replayThroughApp(t, 40)
	snap := app.engine.Snapshot()
	if snap.TranscriptRev == 0 {
		t.Fatal("a snapshot from the engine carries no transcript revision")
	}
	first, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if got := app.transcript_cache.joined_rev; got != snap.TranscriptRev {
		t.Fatalf("cache recorded revision %d, the snapshot was %d",
			got, snap.TranscriptRev)
	}
	second, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if !slices.Equal(first, second) {
		t.Fatal("a repeat frame on the same revision changed the transcript")
	}
	// Reused, not copied: a rebuilt join is the 160 KB this memo exists to skip.
	if &first[0] != &second[0] {
		t.Fatal("a repeat frame rebuilt the join instead of reusing it")
	}
}

// TestTranscriptRevisionSeesAToggle: expansion is app state, so no engine
// revision can see a click. The expansion generation is what has to.
func TestTranscriptRevisionSeesAToggle(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	snap := app.engine.Snapshot()
	collapsed, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if app.transcript_cache.joined_rev != snap.TranscriptRev {
		t.Fatal("cache did not record the snapshot's revision")
	}
	app.toggleAllDetails()
	expanded, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if len(expanded) <= len(collapsed) {
		t.Fatalf("expanded transcript has %d rows, collapsed has %d: the revision "+
			"fast path served the pre-toggle join", len(expanded), len(collapsed))
	}
	if got := len(app.transcript_cache.slots); got != len(entries) {
		t.Fatalf("cache holds %d slots for %d entries", got, len(entries))
	}
}

// TestTranscriptRevisionDeclinesWithoutOne: a snapshot built by hand carries no
// revision, so the cache has nothing to trust and has to compare entries rather
// than assume its join is current.
func TestTranscriptRevisionDeclinesWithoutOne(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	snap := engine.StateSnapshot{Session: engine.Session{Entries: entries}}
	if snap.TranscriptRev != 0 {
		t.Fatal("a hand-built snapshot unexpectedly carries a revision")
	}
	app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if got := app.transcript_cache.joined_rev; got != 0 {
		t.Fatalf("cache recorded revision %d from a snapshot with none", got)
	}
	// And it still re-renders: the comparing path is doing the work.
	rewritten := slices.Clone(entries)
	rewritten[1].Content += "\n\nan appended paragraph"
	after, _ := app.renderTranscriptLinesWithMeta(engine.StateSnapshot{
		Session: engine.Session{Entries: rewritten},
	}, bench_chat_in)
	if !strings.Contains(strings.Join(after, "\n"), "an appended paragraph") {
		t.Fatal("the comparing path served stale rows for a changed entry")
	}
}

// TestTranscriptRevisionRebuildsAroundARunningBlock: a running block's rows come
// off the animation clock and are never cached, so a still revision must not
// make the join reusable while one is in the transcript.
func TestTranscriptRevisionRebuildsAroundARunningBlock(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	running := engine.Entry{
		Kind:    engine.EntrySubagent,
		Summary: "delegate_subagent",
		Running: true,
	}
	rev := uint64(app.engine.Snapshot().TranscriptRev)
	with_running := append(slices.Clone(entries), running)
	snap := engine.StateSnapshot{
		Session:       engine.Session{Entries: with_running},
		TranscriptRev: rev,
	}
	app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if !app.transcript_cache.joined_animates {
		t.Fatal("cache did not notice the running block in the join")
	}
	// Same revision, but the spinner moved: the join cannot be the same slice.
	first, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	second, _ := app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
	if &first[0] == &second[0] {
		t.Fatal("the revision fast path reused a join containing a running block")
	}
}

// TestTranscriptRevisionClearsTheAnimatingFlag: a join built around a running
// block is not reusable from its revision. Once the comparing path - the one a
// hand-built snapshot takes - proves every slot current with nothing animating,
// the flag must clear, or the transcript would pay the per-entry compare
// forever.
func TestTranscriptRevisionClearsTheAnimatingFlag(t *testing.T) {
	app, entries := replayThroughApp(t, 40)
	quiet := engine.StateSnapshot{Session: engine.Session{Entries: entries}}
	app.renderTranscriptLinesWithMeta(quiet, bench_chat_in)
	if app.transcript_cache.joined_animates {
		t.Fatal("a transcript with nothing running set the animating flag")
	}
	// A running block is never cached, so this join is not reusable.
	running := append(slices.Clone(entries), engine.Entry{
		Kind: engine.EntrySubagent, Summary: "sub", Running: true,
	})
	app.renderTranscriptLinesWithMeta(engine.StateSnapshot{
		Session: engine.Session{Entries: running},
	}, bench_chat_in)
	if !app.transcript_cache.joined_animates {
		t.Fatal("cache did not notice the running block it joined")
	}
	// Back to a transcript the comparing path can prove current: the flag has
	// to clear, or the revision fast path never resumes.
	app.renderTranscriptLinesWithMeta(quiet, bench_chat_in)
	if app.transcript_cache.joined_animates {
		t.Fatal("the animating flag outlived the running block")
	}
}
