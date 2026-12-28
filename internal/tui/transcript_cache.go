package tui

import (
	"slices"

	"hex/internal/engine"
)

// entryRow is one cached transcript block: the entry it was rendered from, the
// width and expansion state it was rendered for, and the rows that came out.
type entryRow struct {
	entry    engine.Entry
	width    int
	expanded bool
	rows     []string
}

// entryRowCache memoises rendered transcript rows per entry, so a frame only
// re-renders the blocks that actually changed. The whole transcript is redrawn
// on every keystroke and every streamed token, and rendering one entry costs
// orders of magnitude more than comparing the entry it came from, so without
// this a frame is linear in conversation length forever.
type entryRowCache struct {
	slots []entryRow
}

// reserve makes room for n entries so a session load does not regrow the slot
// slice once per entry.
func (cache *entryRowCache) reserve(n int) {
	if n <= len(cache.slots) {
		return
	}
	cache.slots = slices.Grow(cache.slots, n-len(cache.slots))[:n]
}

// truncate drops slots past the end of the transcript, so a switched or
// compacted session does not keep rendering rows nobody can see.
func (cache *entryRowCache) truncate(n int) {
	cache.slots = cache.slots[:min(len(cache.slots), n)]
}

// invalidate forgets every cached block.
func (cache *entryRowCache) invalidate() {
	cache.slots = nil
}

// rowTotal is how many rows the cached blocks add up to, so the caller can
// reserve the transcript row slice once instead of growing it per entry.
func (cache *entryRowCache) rowTotal() int {
	total := 0
	for _, slot := range cache.slots {
		total += len(slot.rows)
	}
	return total
}

// rowsFor returns the rendered rows of one transcript entry, re-rendering only
// when the entry, the width or its expansion state has changed. The index is
// the entry's position in the transcript, which is what makes a keystroke
// cheap: every entry but the one that changed compares in constant time.
func (cache *entryRowCache) rowsFor(
	app *App,
	index int,
	entry engine.Entry,
	width int,
) []string {
	if entryAnimates(entry) {
		// A running block draws the spinner, which changes every animation
		// frame, so its rows are never reusable.
		return app.renderEntry(entry, width)
	}
	expanded := app.entryExpanded(entry)
	if index < len(cache.slots) {
		slot := cache.slots[index]
		if slot.width == width && slot.expanded == expanded &&
			sameRenderedEntry(slot.entry, entry) {
			return slot.rows
		}
	}
	rows := app.renderEntry(entry, width)
	if index < len(cache.slots) {
		cache.slots[index] = entryRow{
			entry:    entry,
			width:    width,
			expanded: expanded,
			rows:     rows,
		}
	}
	return rows
}

// entryExpanded reports whether a clickable block is open. Only tool results
// and subagent blocks carry an expansion key; every other kind renders the
// same either way.
func (app *App) entryExpanded(entry engine.Entry) bool {
	if entry.Kind != engine.EntryTool && entry.Kind != engine.EntrySubagent {
		return false
	}
	return app.isExpanded(entryExpandKey(entry))
}

// entryAnimates reports whether drawing the entry reads the spinner. A running
// subagent's title icon and its running children both come from the animation
// clock, so they have to be redrawn every frame.
func entryAnimates(entry engine.Entry) bool {
	if entry.Running {
		return true
	}
	for _, child := range entry.Children {
		if entryAnimates(child) {
			return true
		}
	}
	return false
}

// sameRenderedEntry compares exactly the fields renderEntry reads, so a cache
// hit cannot serve rows that a stale field would have changed. Entries are
// appended rather than mutated and a snapshot clones the entry slice by
// header, so an unchanged entry's strings share their backing bytes and
// compare in constant time.
func sameRenderedEntry(a engine.Entry, b engine.Entry) bool {
	if a.Kind != b.Kind || a.Content != b.Content || a.Thinking != b.Thinking ||
		a.Summary != b.Summary || a.Diff != b.Diff || a.ToolCallID != b.ToolCallID ||
		a.IsError != b.IsError || a.Label != b.Label || a.Access != b.Access ||
		a.Task != b.Task || a.Running != b.Running ||
		a.ContextTokens != b.ContextTokens || a.Handoff != b.Handoff ||
		a.AddedLines != b.AddedLines || a.AddedLinesMax != b.AddedLinesMax {
		return false
	}
	return sameRenderedEntries(a.Children, b.Children)
}

func sameRenderedEntries(a []engine.Entry, b []engine.Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if !sameRenderedEntry(a[index], b[index]) {
			return false
		}
	}
	return true
}
