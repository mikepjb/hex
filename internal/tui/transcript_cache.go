package tui

import (
	"slices"
	"strings"

	"hex/internal/engine"
)

// entryRow is one cached transcript block: the entry it was rendered from, the
// width and expansion state it was rendered for, the rows that came out, and the
// expansion key a click on those rows resolves to.
//
// expand_key is cached because it is a pure function of the entry - a
// concatenation of tool_expand_prefix with a call id or a summary - and
// appendEntryLines asked for one per expandable entry per frame. On an 800-entry
// transcript that was 266 allocations a frame, which is what made a warm frame's
// allocation count grow with the transcript.
type entryRow struct {
	entry      engine.Entry
	width      int
	expanded   bool
	expand_key string
	rows       []string
}

// entryRowCache memoises rendered transcript rows per entry, so a frame only
// re-renders the blocks that actually changed. The whole transcript is redrawn
// on every keystroke and every streamed token, and rendering one entry costs
// orders of magnitude more than comparing the entry it came from, so without
// this a frame is linear in conversation length forever.
type entryRowCache struct {
	slots []entryRow
	// joined_* memoise the transcript the slots add up to: their rows
	// concatenated with the blank spacer rows between blocks, plus the
	// per-row expansion key a click resolves through. Rebuilding those two
	// slices per frame was 160 KB and a 3167-row copy on a warm 704-entry
	// frame even though every slot was a hit; a whole frame is 386 KB.
	//
	// joined_valid is cleared when the slot count moves (reserve, truncate,
	// invalidate). A slot that is rewritten in place keeps it: allHit compares
	// the slots against the entries before the join is reused, so a rewritten
	// slot cannot slip past the memo.
	joined_lines     []string
	joined_keys      []string
	joined_prev_kind engine.EntryKind
	joined_width     int
	joined_valid     bool
	// joined_rev is the engine transcript revision the slots were filled from.
	// A frame whose revision still matches can skip comparing every entry: the
	// engine bumps it on the transcript's only writer (appendEntryLocked) and on
	// a session switch, so an equal revision means an equal transcript. Zero
	// means "no revision" - a snapshot built by hand or by a test - and always
	// takes the comparing path.
	joined_rev uint64
	// joined_expansion_rev is the app's expansion generation when the join was
	// (re)filled. Expansion is app state, not engine state, so the revision
	// alone cannot see a click; the two are checked together.
	joined_expansion_rev uint64
	// joined_animates records that a block in the join draws from the animation
	// clock. Those rows are never cached, so the join has to be rebuilt on
	// every frame however still the engine's revision is.
	joined_animates bool
	// joined_count is how many entries the join was built from. The slot count
	// will not do: reserve grows slots to the incoming length with empty rows,
	// so a transcript that grew would compare equal to a join it is not in.
	joined_count int
}

// reserve makes room for n entries so a session load does not regrow the slot
// slice once per entry.
func (cache *entryRowCache) reserve(n int) {
	if n <= len(cache.slots) {
		return
	}
	cache.slots = slices.Grow(cache.slots, n-len(cache.slots))[:n]
	cache.joined_valid = false
}

// truncate drops slots past the end of the transcript, so a switched or
// compacted session does not keep rendering rows nobody can see. It only drops
// the memoised join when the slot count actually moved: an unchanged transcript
// calls this every frame.
func (cache *entryRowCache) truncate(n int) {
	if len(cache.slots) <= n {
		return
	}
	cache.slots = cache.slots[:n]
	cache.joined_valid = false
}

// invalidate forgets every cached block.
func (cache *entryRowCache) invalidate() {
	cache.slots = nil
	cache.joined_valid = false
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
	if index < len(cache.slots) && slotMatches(cache.slots[index], entry, width, expanded) {
		return cache.slots[index].rows
	}
	rows := app.renderEntry(entry, width)
	if index < len(cache.slots) {
		cache.slots[index] = entryRow{
			entry:      entry,
			width:      width,
			expanded:   expanded,
			expand_key: expandKeyForEntry(entry),
			rows:       rows,
		}
	}
	return rows
}

// expandKeyAt returns the cached click target for the transcript entry at
// index. A slot that is missing - a running block is never cached - falls back
// to building the key, which is what an uncached row always cost.
func (cache *entryRowCache) expandKeyAt(index int, entry engine.Entry) string {
	if index < len(cache.slots) {
		return cache.slots[index].expand_key
	}
	return expandKeyForEntry(entry)
}

// slotMatches reports whether a cached block is the rows this entry, width and
// expansion state render to.
func slotMatches(slot entryRow, entry engine.Entry, width int, expanded bool) bool {
	return slot.width == width && slot.expanded == expanded &&
		sameRenderedEntry(slot.entry, entry)
}

// transcriptRows returns the whole transcript, one line per rendered row: every
// cached block's rows with a blank spacer row between blocks, and beside each
// row the click target it resolves to. It returns the kind of the last block
// that rendered, which is what keeps the spacing of the sections appended after
// the transcript right.
//
// A frame where every block is still current reuses the previous join. That is
// the difference between re-concatenating 3167 rows into 160 KB of new slices
// on every keystroke and reading two headers: a warm 704-entry frame allocated
// 386 KB, 160 KB of it here.
//
// The join is only reused when allHit says every slot is current. A block that
// has to be re-rendered - changed, resized, toggled, or running (never cached,
// its spinner moves every frame) - forces a rebuild, so the rows returned always
// match the entries they came from.
func (cache *entryRowCache) transcriptRows(
	app *App,
	entries []engine.Entry,
	width int,
	rev uint64,
) ([]string, []string, engine.EntryKind) {
	if cache.joined_valid && cache.joined_width == width &&
		cache.revIsCurrent(app, entries, rev) {
		return capToLen(cache.joined_lines), capToLen(cache.joined_keys),
			cache.joined_prev_kind
	}
	if cache.joined_valid && cache.joined_width == width &&
		cache.allHit(app, entries, width) {
		cache.joined_rev = rev
		cache.joined_expansion_rev = app.expansion_rev
		// allHit only succeeds when no block animates, so this join is
		// reusable from its revision now.
		cache.joined_animates = false
		cache.joined_count = len(entries)
		return capToLen(cache.joined_lines), capToLen(cache.joined_keys),
			cache.joined_prev_kind
	}
	lines, keys, prev_kind, animates := cache.joinEntries(app, entries, width)
	cache.joined_lines = lines
	cache.joined_keys = keys
	cache.joined_prev_kind = prev_kind
	cache.joined_width = width
	cache.joined_valid = true
	cache.joined_rev = rev
	cache.joined_expansion_rev = app.expansion_rev
	cache.joined_animates = animates
	cache.joined_count = len(entries)
	return capToLen(lines), capToLen(keys), prev_kind
}

// revIsCurrent is the O(1) form of allHit: nothing to compare, because the
// engine says the transcript it handed over is the one the slots were filled
// from and the renderer says the expansion state has not moved.
//
// It is what a frame costs while a reply streams. The live block is not part of
// the transcript, so the revision holds still while a token lands and the whole
// 704-entry compare is skipped for a comparison of four scalars.
//
// A zero revision means the snapshot was built by hand rather than taken from
// the engine, so there is no counter to trust and this declines: those frames
// take the comparing path.
func (cache *entryRowCache) revIsCurrent(
	app *App,
	entries []engine.Entry,
	rev uint64,
) bool {
	if rev == 0 || cache.joined_rev != rev || cache.joined_animates {
		return false
	}
	return cache.joined_expansion_rev == app.expansion_rev &&
		len(entries) == cache.joined_count
}

// capToLen clamps a shared slice's capacity to its length, so a caller that
// appends to it - renderTranscriptLinesWithMeta appends the live block and the
// queued prompts - is forced to copy instead of writing into the memoised join
// every later frame reads.
func capToLen(rows []string) []string {
	return rows[:len(rows):len(rows)]
}

// allHit reports whether every transcript entry still renders to the rows its
// slot holds. It is the compare-only half of a frame: it renders nothing, so
// the join can be skipped on the strength of it. The lengths must agree too, so
// a transcript that grew or shrank cannot be served the old join.
func (cache *entryRowCache) allHit(
	app *App,
	entries []engine.Entry,
	width int,
) bool {
	if len(entries) != len(cache.slots) {
		return false
	}
	for index, entry := range entries {
		if entryAnimates(entry) {
			return false
		}
		if !slotMatches(cache.slots[index], entry, width, app.entryExpanded(entry)) {
			return false
		}
	}
	return true
}

// joinEntries walks the transcript and concatenates the per-entry rows. This is
// the frame work the join memo skips: one pass that renders what changed and
// copies every row into the transcript, spacer rows between blocks included.
// It also reports whether any block it joined draws from the animation clock,
// which is what stops the revision fast path reusing that join next frame.
func (cache *entryRowCache) joinEntries(
	app *App,
	entries []engine.Entry,
	width int,
) ([]string, []string, engine.EntryKind, bool) {
	// One reservation for the whole transcript: growing these two slices entry
	// by entry copied the row array several times per frame, and after the row
	// cache landed that copy was most of the remaining transcript render.
	lines := make([]string, 0, cache.rowTotal())
	keys := make([]string, 0, cache.rowTotal()+len(entries))
	var prev_kind engine.EntryKind
	animates := false
	for index, entry := range entries {
		animates = animates || entryAnimates(entry)
		rendered := cache.rowsFor(app, index, entry, width)
		if len(rendered) == 0 {
			continue
		}
		if len(lines) > 0 && (prev_kind != engine.EntryTool || entry.Kind != engine.EntryTool) {
			lines = append(lines, "")
			keys = append(keys, "")
		}
		key := cache.expandKeyAt(index, entry)
		lines = append(lines, rendered...)
		for range rendered {
			keys = append(keys, key)
		}
		prev_kind = entry.Kind
	}
	return lines, keys, prev_kind, animates
}

// expandKeyForEntry is the click target for an entry, or "" for a block a click
// cannot open. It is the same rule appendEntryLines used to apply inline, moved
// here so the key is built once when the row is rendered instead of once per
// frame.
func expandKeyForEntry(entry engine.Entry) string {
	if entry.Kind == engine.EntrySubagent ||
		(entry.Kind == engine.EntryTool && strings.TrimSpace(entry.Content) != "") {
		return entryExpandKey(entry)
	}
	return ""
}

// entryExpanded reports whether a clickable block is open. Only tool results
// and subagent blocks carry an expansion key; every other kind renders the
// same either way.
//
// The map is consulted before the key is built. entryExpandKey concatenates
// tool_expand_prefix with the call id or the summary, so building it for every
// tool entry on every frame allocated a string per entry - a third of the
// allocations a warm 400-entry frame made - to look up a map that is empty
// until the user clicks something.
func (app *App) entryExpanded(entry engine.Entry) bool {
	if entry.Kind != engine.EntryTool && entry.Kind != engine.EntrySubagent {
		return false
	}
	if len(app.subagent_expanded) == 0 {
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
// appended rather than mutated and a snapshot shares the engine's entry slice
// (see engine.publishEntries), so an unchanged entry's strings are the same
// bytes and compare in constant time.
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
