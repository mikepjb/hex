package tui

// strippedRow memoises one screen row: the styled row it was stripped from and
// the plain text that came out.
type strippedRow struct {
	styled string
	plain  string
}

// plainRowCache memoises StripANSI per screen row, so a redraw of a frame that
// did not change costs one string compare per row instead of one scan per row.
//
// RenderRows strips the whole screen because three readers want the plain form:
// the mouse selection, the recorded frame ring, and tests. On a 40-row screen at
// 120 columns that strip measured ~28 µs of a ~180 µs warm frame, and a warm
// frame repaints row for row identically - the row cache upstream means an
// unchanged transcript renders the same strings.
//
// The cache is positional rather than keyed by row index in the transcript: a
// scroll shifts every row up by the scroll delta, and a shifted row is a
// different row, so it misses and gets stripped again. That is the correct
// answer, just not a cached one, and it costs what an uncached frame cost.
type plainRowCache struct {
	rows  []strippedRow
	plain []string
}

// plainFor returns the unstyled rows of a rendered screen, re-stripping only
// the rows whose styled text changed.
func (cache *plainRowCache) plainFor(screen []string) []string {
	if len(cache.rows) < len(screen) {
		cache.rows = append(cache.rows, make([]strippedRow, len(screen)-len(cache.rows))...)
	} else {
		cache.rows = cache.rows[:len(screen)]
	}
	// Return the previous slice when nothing changed. Callers only read it, and
	// handing back the same backing array skips allocating a screenful of
	// headers on a frame that has nothing new to draw.
	changed := false
	for index, row := range screen {
		slot := &cache.rows[index]
		if slot.styled == row {
			continue
		}
		changed = true
		slot.styled = row
		slot.plain = StripANSI(row)
	}
	if !changed && cache.plain != nil && len(cache.plain) == len(screen) {
		return cache.plain
	}
	plain := make([]string, len(screen))
	for index := range screen {
		plain[index] = cache.rows[index].plain
	}
	cache.plain = plain
	return plain
}
