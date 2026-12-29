package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// tab_columns matches the 4-column tab expansion already used by the diff
	// and markdown renderers so a tab can never shift a row's column count.
	tab_columns int = 4
	// ellipsis_columns is the width of the truncation marker.
	ellipsis_columns int = 1
)

// runeColumns returns the terminal columns occupied by a single rune: 0 for
// combining marks and format characters, 2 for wide glyphs, 1 otherwise.
// Control characters are zero-width so a stray newline cannot inflate a row.
func runeColumns(r rune) int {
	if r < 0x20 || (r >= 0x7F && r <= 0x9F) {
		return 0
	}
	if r < 0x300 && r != 0xAD {
		return 1
	}
	if isZeroColumn(r) {
		return 0
	}
	if inWideColumns(r) {
		return 2
	}
	return 1
}

// isZeroColumn reports whether a rune occupies no columns at all: combining
// marks and format characters, plus the soft hyphen below the combining-mark
// block. The stdlib unicode tables are newer than any table vendored here, so
// they are the source of truth for this class.
func isZeroColumn(r rune) bool {
	if r == 0xAD {
		return true
	}
	return unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) ||
		unicode.Is(unicode.Cf, r)
}

// inWideColumns binary-searches the sorted, non-overlapping wide ranges.
func inWideColumns(r rune) bool {
	low := 0
	high := len(wide_column_ranges) - 1
	for low <= high {
		mid := low + (high-low)/2
		switch {
		case r < wide_column_ranges[mid].first:
			high = mid - 1
		case r > wide_column_ranges[mid].last:
			low = mid + 1
		default:
			return true
		}
	}
	return false
}

// visibleWidth returns the number of terminal columns a rendered string
// occupies. SGR escapes are skipped, tabs expand to tab stops, wide glyphs
// count as two columns, and combining marks as zero.
//
// An escape run is skipped whole rather than byte by byte: a rendered row is
// mostly escape bytes, and this runs on every row of every frame, so walking
// each parameter byte of `\x1b[38;2;120;180;255m` was the single largest cost
// in fitting a screenful of rows. The scan still uses the same terminator rule
// - the first byte in [a-zA-Z] ends the sequence - so a malformed escape
// behaves exactly as it did.
func visibleWidth(text string) int {
	width := 0
	for index := 0; index < len(text); {
		char := text[index]
		if char == '\x1b' {
			index = skipEscape(text, index)
			continue
		}
		// Printable ASCII is one column and one byte, which is what most of a
		// rendered row is; decoding it as a rune and looking the rune up in the
		// zero-column and wide tables is the cost this avoids.
		if char >= ' ' && char < 0x7F {
			index++
			width++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[index:])
		index += size
		width += nextColumns(r, width)
	}
	return width
}

// skipEscape returns the index just past the escape sequence starting at index,
// which must be an ESC byte. An unterminated sequence runs to the end of the
// string, matching the byte-at-a-time loop it replaces.
func skipEscape(text string, index int) int {
	index++
	for index < len(text) {
		char := text[index]
		index++
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') {
			return index
		}
	}
	return index
}

// nextColumns is the column advance of one rune at the given current column,
// which is all the tab-stop math needs to stay consistent everywhere.
func nextColumns(r rune, column int) int {
	if r == '\t' {
		return tab_columns - (column % tab_columns)
	}
	return runeColumns(r)
}

// padColumns appends spaces until text occupies cols terminal columns. Text
// already at or past the budget is returned unchanged so no call site can
// compute a negative pad or overshoot the row with a wide glyph.
func padColumns(text string, cols int) string {
	pad := cols - visibleWidth(text)
	if pad <= 0 {
		return text
	}
	return text + strings.Repeat(" ", pad)
}

// truncatePlain collapses newlines to spaces and clips text to max_cols
// terminal columns, marking the cut with an ellipsis. A wide glyph that would
// straddle the budget is dropped whole, so the result never exceeds max_cols.
// Tabs become spaces up front for the same reason wrapPlain expands them: the
// column budget is only meaningful if the terminal renders what was counted.
func truncatePlain(text string, max_cols int) string {
	clipped, _ := truncatePlainWidth(text, max_cols)
	return clipped
}

// truncatePlainWidth is truncatePlain plus the columns the result occupies, so
// a caller that needs both - cropStyledCell, for every table cell that overflows
// its column on every render - measures once instead of twice.
func truncatePlainWidth(text string, max_cols int) (string, int) {
	return clipColumns(expandTabs(flattenPlain(text)), max_cols, ellipsis_columns)
}

func flattenPlain(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " ")
}

// clipColumns keeps the longest rune prefix whose column width plus reserve
// fits in max_cols and, when truncating, appends an ellipsis. It also returns
// the width of what it produced, so a caller that has to know the result's
// columns - cropStyledCell, per overflowing table cell per render - does not
// walk the string a second time.
func clipColumns(text string, max_cols int, reserve int) (string, int) {
	if max_cols <= 0 {
		return "", 0
	}
	if width := visibleWidth(text); width <= max_cols {
		return text, width
	}
	if max_cols <= reserve {
		return "…", ellipsis_columns
	}
	limit := max_cols - reserve
	var builder strings.Builder
	width := 0
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		step := nextColumns(r, width)
		if width+step > limit {
			break
		}
		builder.WriteRune(r)
		width += step
		index += size
	}
	if reserve > 0 {
		builder.WriteString("…")
		width += ellipsis_columns
	}
	return builder.String(), width
}

// expandTabs rewrites tab bytes as the spaces our tab-stop math already
// credits them with. A raw tab must never reach the terminal: the terminal
// expands it against screen-absolute stops of its own, so the rendered row
// comes out wider than computed, autowraps, and leaves stale cells behind.
// Expanding with nextColumns keeps visibleWidth unchanged, so callers that
// padded or clipped around the tab math stay consistent.
func expandTabs(text string) string {
	if !strings.ContainsRune(text, '\t') {
		return text
	}
	var builder strings.Builder
	builder.Grow(len(text))
	column := 0
	in_escape := false
	for index := 0; index < len(text); {
		if text[index] == '\x1b' {
			in_escape = true
			builder.WriteByte(text[index])
			index++
			continue
		}
		if in_escape {
			builder.WriteByte(text[index])
			if (text[index] >= 'a' && text[index] <= 'z') ||
				(text[index] >= 'A' && text[index] <= 'Z') {
				in_escape = false
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[index:])
		index += size
		step := nextColumns(r, column)
		if r == '\t' {
			builder.WriteString(strings.Repeat(" ", step))
		} else {
			builder.WriteRune(r)
		}
		column += step
	}
	return builder.String()
}

// columnsSlice returns the run of text occupying terminal columns [start, end)
// of a rendered row, keeping the SGR escapes that are in effect at start so the
// slice draws in the colours it had in place. A wide glyph straddling either
// edge is dropped whole, and the result is padded to exactly end-start columns
// so a caller splicing it into a row cannot shift what follows.
//
// This is what lets a modal sit on top of the transcript without blanking the
// rows either side of it: the box is drawn over one column range and the row's
// own left and right runs are put back around it.
func columnsSlice(line string, start int, end int) string {
	if end <= start {
		return ""
	}
	line = expandTabs(line)
	var builder strings.Builder
	column := 0
	written := 0
	// carried is every escape seen before the cut, replayed ahead of the first
	// rune inside the range: SGR state is a property of the whole row, so a
	// slice that starts mid-span has to restate the styling it inherited.
	var carried strings.Builder
	opened := false
	for index := 0; index < len(line); {
		if line[index] == '\x1b' {
			escape_end := skipEscape(line, index)
			escape := line[index:escape_end]
			if column < start && !opened {
				carried.WriteString(escape)
			} else if column >= start && column < end {
				builder.WriteString(escape)
			}
			index = escape_end
			continue
		}
		r, size := utf8.DecodeRuneInString(line[index:])
		index += size
		step := nextColumns(r, column)
		if column >= start && column+step <= end {
			if !opened {
				builder.WriteString(carried.String())
				opened = true
			}
			builder.WriteRune(r)
			written += step
		}
		column += step
		if column >= end {
			break
		}
	}
	if opened {
		builder.WriteString(ansi_reset)
	}
	if written < end-start {
		builder.WriteString(strings.Repeat(" ", end-start-written))
	}
	return builder.String()
}

func fitVisible(line string, width int) string {
	if width <= 0 {
		return ""
	}
	line = expandTabs(line)
	cur := visibleWidth(line)
	if cur < width {
		return line + strings.Repeat(" ", width-cur)
	}
	if cur == width {
		return line
	}
	var builder strings.Builder
	seen := 0
	in_escape := false
	for index := 0; index < len(line); {
		if line[index] == '\x1b' {
			in_escape = true
			builder.WriteByte(line[index])
			index++
			continue
		}
		if in_escape {
			builder.WriteByte(line[index])
			if (line[index] >= 'a' && line[index] <= 'z') ||
				(line[index] >= 'A' && line[index] <= 'Z') {
				in_escape = false
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(line[index:])
		step := nextColumns(r, seen)
		if seen+step > width {
			break
		}
		builder.WriteRune(r)
		seen += step
		index += size
	}
	if seen < width {
		// A straddling wide glyph can leave one column unused; pad it so the
		// row is still exactly width columns wide.
		builder.WriteString(strings.Repeat(" ", width-seen))
	}
	builder.WriteString(ansi_reset)
	return builder.String()
}
