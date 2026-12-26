package tui

import (
	"unicode"
	"unicode/utf8"
)

// composerRow is one visual row of the soft-wrapped composer buffer. Hard
// newlines and automatic width wraps both produce rows so cursor placement and
// Up/Down movement stay aligned with what is rendered.
type composerRow struct {
	start int
	end   int
}

type Composer struct {
	runes    []rune
	cursor   int
	goal_col int
	has_goal bool
}

func (c *Composer) Value() string {
	return string(c.runes)
}

func (c *Composer) Cursor() int {
	return c.cursor
}

func (c *Composer) Runes() []rune {
	return c.runes
}

func (c *Composer) resetGoal() {
	c.has_goal = false
}

func (c *Composer) ReplaceRange(start int, end int, replacement string) {
	start = max(0, min(start, len(c.runes)))
	end = max(start, min(end, len(c.runes)))
	rep := []rune(replacement)
	updated := make([]rune, 0, start+len(rep)+(len(c.runes)-end))
	updated = append(updated, c.runes[:start]...)
	updated = append(updated, rep...)
	updated = append(updated, c.runes[end:]...)
	c.runes = updated
	c.cursor = start + len(rep)
	c.resetGoal()
}

func (c *Composer) Reset() {
	c.runes = nil
	c.cursor = 0
	c.resetGoal()
}

func (c *Composer) Insert(r rune) {
	if r < 32 && r != '\n' {
		return
	}
	c.runes = append(c.runes, 0)
	copy(c.runes[c.cursor+1:], c.runes[c.cursor:])
	c.runes[c.cursor] = r
	c.cursor++
	c.resetGoal()
}

func (c *Composer) InsertString(text string) {
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		c.Insert(r)
		index += size
	}
}

func (c *Composer) Backspace() {
	if c.cursor == 0 {
		return
	}
	copy(c.runes[c.cursor-1:], c.runes[c.cursor:])
	c.runes = c.runes[:len(c.runes)-1]
	c.cursor--
	c.resetGoal()
}

func (c *Composer) Delete() {
	if c.cursor >= len(c.runes) {
		return
	}
	copy(c.runes[c.cursor:], c.runes[c.cursor+1:])
	c.runes = c.runes[:len(c.runes)-1]
	c.resetGoal()
}

func (c *Composer) MoveLeft() {
	if c.cursor > 0 {
		c.cursor--
	}
	c.resetGoal()
}

func (c *Composer) MoveRight() {
	if c.cursor < len(c.runes) {
		c.cursor++
	}
	c.resetGoal()
}

func (c *Composer) MoveLineStart() {
	for c.cursor > 0 && c.runes[c.cursor-1] != '\n' {
		c.cursor--
	}
	c.resetGoal()
}

func (c *Composer) MoveLineEnd() {
	for c.cursor < len(c.runes) && c.runes[c.cursor] != '\n' {
		c.cursor++
	}
	c.resetGoal()
}

// MoveWordLeft mirrors readline backward-word: skip separators, then land on
// the start of the previous word.
func (c *Composer) MoveWordLeft() {
	c.cursor = c.wordStartLeft(true)
	c.resetGoal()
}

// MoveWordRight mirrors readline forward-word: advance past separators and the
// following word so repeated presses walk token by token.
func (c *Composer) MoveWordRight() {
	pos := c.cursor
	for pos < len(c.runes) && !isWordRune(c.runes[pos]) {
		pos++
	}
	for pos < len(c.runes) && isWordRune(c.runes[pos]) {
		pos++
	}
	c.cursor = pos
	c.resetGoal()
}

// KillRange removes runes in [start, end), parks the cursor at start, and
// returns the removed text so the caller can feed the kill buffer.
func (c *Composer) KillRange(start int, end int) string {
	start = max(0, min(start, len(c.runes)))
	end = max(start, min(end, len(c.runes)))
	killed := string(c.runes[start:end])
	updated := make([]rune, 0, start+(len(c.runes)-end))
	updated = append(updated, c.runes[:start]...)
	updated = append(updated, c.runes[end:]...)
	c.runes = updated
	c.cursor = start
	c.resetGoal()
	return killed
}

// KillWordBackward implements bash Ctrl+W: kill back to the previous
// whitespace boundary, not just the previous identifier boundary.
func (c *Composer) KillWordBackward() string {
	return c.KillRange(c.wordStartLeft(false), c.cursor)
}

// KillWordBackwardWord implements readline backward-kill-word (Alt+Backspace).
func (c *Composer) KillWordBackwardWord() string {
	return c.KillRange(c.wordStartLeft(true), c.cursor)
}

func (c *Composer) KillWordForward() string {
	end := c.cursor
	for end < len(c.runes) && isSpaceRune(c.runes[end]) {
		end++
	}
	for end < len(c.runes) && isWordRune(c.runes[end]) {
		end++
	}
	return c.KillRange(c.cursor, end)
}

func (c *Composer) KillToLineStart() string {
	start := c.cursor
	for start > 0 && c.runes[start-1] != '\n' {
		start--
	}
	return c.KillRange(start, c.cursor)
}

func (c *Composer) KillToLineEnd() string {
	end := c.cursor
	for end < len(c.runes) && c.runes[end] != '\n' {
		end++
	}
	return c.KillRange(c.cursor, end)
}

// VisualRows splits the buffer into soft-wrapped rows at the given text width,
// preserving explicit newlines as row boundaries.
func (c *Composer) VisualRows(width int) []composerRow {
	width = max(1, width)
	rows := make([]composerRow, 0, 8)
	start := 0
	for idx := 0; idx <= len(c.runes); idx++ {
		if idx < len(c.runes) && c.runes[idx] != '\n' {
			continue
		}
		rows = append(rows, splitChunkRows(c.runes, start, idx, width)...)
		start = idx + 1
	}
	return rows
}

// splitChunkRows breaks one hard-line [start, end) into visual rows, preferring
// to wrap after the last whitespace that fits so words stay whole. Widths are
// terminal columns, so a wide glyph consumes two columns of its row.
func splitChunkRows(runes []rune, start int, end int, width int) []composerRow {
	if start >= end {
		return []composerRow{{start: start, end: start}}
	}
	rows := make([]composerRow, 0, (end-start)/width+1)
	for pos := start; pos < end; {
		limit, _ := rowLimit(runes, pos, end, width)
		if limit >= end {
			rows = append(rows, composerRow{start: pos, end: end})
			break
		}
		break_at := lastBreakIndex(runes, pos, limit)
		rows = append(rows, composerRow{start: pos, end: break_at})
		pos = break_at
	}
	return rows
}

// rowLimit returns the exclusive rune index where the row starting at start
// first exceeds width columns, plus the columns the row occupies. A single
// glyph wider than the whole row is still emitted alone so callers progress.
func rowLimit(runes []rune, start int, end int, width int) (int, int) {
	cols := 0
	idx := start
	for idx < end {
		step := nextColumns(runes[idx], cols)
		if cols+step > width && idx > start {
			break
		}
		cols += step
		idx++
	}
	return idx, cols
}

// runeIndexAtColumn maps a goal column onto the rune index inside [start, end)
// reached by advancing that many columns from start.
func runeIndexAtColumn(runes []rune, start int, end int, goal int) int {
	cols := 0
	idx := start
	for idx < end {
		step := nextColumns(runes[idx], cols)
		if cols+step > goal {
			break
		}
		cols += step
		idx++
	}
	return idx
}

// lastBreakIndex returns the exclusive end of the next row, breaking just past
// the last space inside [start, limit) or hard-breaking at limit when the word
// is longer than the row.
func lastBreakIndex(runes []rune, start int, limit int) int {
	for idx := limit; idx > start; idx-- {
		if isSpaceRune(runes[idx-1]) {
			return idx
		}
	}
	return limit
}

// VisualCursor returns the 0-based visual row and terminal column of the
// cursor. At a wrap boundary the cursor belongs to the start of the following
// row. The column is measured in terminal columns, not runes, so a wide glyph
// does not pull the caret left of the text it follows.
func (c *Composer) VisualCursor(rows []composerRow) (int, int) {
	row := len(rows) - 1
	for idx, candidate := range rows {
		if c.cursor < candidate.start {
			continue
		}
		if c.cursor > candidate.end {
			continue
		}
		row = idx
	}
	target := rows[row]
	col := 0
	for idx := target.start; idx < c.cursor; idx++ {
		col += nextColumns(c.runes[idx], col)
	}
	return row, col
}

// MoveVisualUp moves the cursor one wrapped row up, preserving the column goal.
// It reports whether a row was available so callers can fall back to history.
func (c *Composer) MoveVisualUp(width int) bool {
	return c.moveVisualRow(width, -1)
}

// MoveVisualDown mirrors MoveVisualUp for the row below.
func (c *Composer) MoveVisualDown(width int) bool {
	return c.moveVisualRow(width, 1)
}

// moveVisualRow relocates the cursor by delta visual rows at the goal column,
// converting the column goal back into a rune index in the target row.
func (c *Composer) moveVisualRow(width int, delta int) bool {
	rows := c.VisualRows(width)
	row, col := c.VisualCursor(rows)
	target_row := row + delta
	if target_row < 0 || target_row >= len(rows) {
		return false
	}
	goal := col
	if c.has_goal {
		goal = c.goal_col
	}
	target := rows[target_row]
	c.cursor = runeIndexAtColumn(c.runes, target.start, target.end, goal)
	c.goal_col = goal
	c.has_goal = true
	return true
}

// wordStartLeft walks back to a word start. With whitespace_only it matches
// bash's Ctrl+W boundary (skip whitespace, then stop at whitespace); otherwise
// it matches readline word boundaries (alnum/underscore runs).
func (c *Composer) wordStartLeft(word_boundary bool) int {
	pos := c.cursor
	for pos > 0 && isSpaceRune(c.runes[pos-1]) {
		pos--
	}
	if !word_boundary {
		for pos > 0 && !isSpaceRune(c.runes[pos-1]) {
			pos--
		}
		return pos
	}
	for pos > 0 && isWordRune(c.runes[pos-1]) {
		pos--
	}
	for pos > 0 && !isSpaceRune(c.runes[pos-1]) && !isWordRune(c.runes[pos-1]) {
		pos--
	}
	return pos
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isSpaceRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}
