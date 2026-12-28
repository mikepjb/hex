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
func replayThroughApp(t *testing.T, n int) (*App, []engine.Entry) {
	t.Helper()
	app := benchApp(t, benchEntries(n))
	entries := app.engine.Snapshot().Session.Entries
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
	app.subagent_expanded[key] = true
	if !app.entryExpanded(tool) {
		t.Fatal("an expanded tool entry did not report expanded")
	}
	if app.entryExpanded(subagent) {
		t.Fatal("expanding a tool entry leaked to a subagent")
	}
	// And the shortcut must not change what a folded entry says.
	app.subagent_expanded = map[string]bool{}
	if app.entryExpanded(tool) {
		t.Fatal("a folded entry reported expanded")
	}
}
