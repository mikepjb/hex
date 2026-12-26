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
func visibleWidth(text string) int {
	width := 0
	in_escape := false
	for index := 0; index < len(text); {
		if text[index] == '\x1b' {
			in_escape = true
			index++
			continue
		}
		if in_escape {
			if (text[index] >= 'a' && text[index] <= 'z') ||
				(text[index] >= 'A' && text[index] <= 'Z') {
				in_escape = false
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[index:])
		index += size
		width += nextColumns(r, width)
	}
	return width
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
func truncatePlain(text string, max_cols int) string {
	return clipColumns(flattenPlain(text), max_cols, ellipsis_columns)
}

func flattenPlain(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " ")
}

// clipColumns keeps the longest rune prefix whose column width plus reserve
// fits in max_cols and, when truncating, appends an ellipsis.
func clipColumns(text string, max_cols int, reserve int) string {
	if max_cols <= 0 {
		return ""
	}
	if visibleWidth(text) <= max_cols {
		return text
	}
	if max_cols <= reserve {
		return "…"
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
	}
	return builder.String()
}

// fitVisible pads or clips a rendered line to exactly width terminal columns,
// preserving SGR escapes so background fills reach the row's right edge.
func fitVisible(line string, width int) string {
	if width <= 0 {
		return ""
	}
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
