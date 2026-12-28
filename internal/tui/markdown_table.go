package tui

import (
	"strings"
)

const (
	// table_column_min is the narrowest a shrunk column may get. A column of
	// one glyph is all ellipsis and no information, so the table stops
	// shrinking there and lets the row be clipped rather than destroying it.
	table_column_min int = 3
	// table_border_columns is the fixed cost a row's frame adds per column:
	// a leading pad, a trailing pad and the rule between cells. Plus one for
	// the last rule, which tableFrameColumns counts.
	table_border_columns int = 3
)

type tableAlign int

const (
	table_left tableAlign = iota
	table_center
	table_right
)

// tableBlock is a parsed pipe table: the header cells, the alignment taken
// from the delimiter row, and the body rows.
type tableBlock struct {
	header []string
	align  []tableAlign
	rows   [][]string
}

// parseTable reads a pipe table starting at start: a header row, a delimiter
// row of `---`/`:--:` cells, then the body rows up to the first line that is
// not a table row. Both rows must agree on the column count, which is what
// keeps ordinary prose containing a `|` from being mistaken for a table.
//
// The delimiter row is checked before the header is split. Splitting a header
// builds cells and a delimiter check builds cells too, so testing the cheap
// half first means prose that happens to contain a pipe is rejected without
// allocating anything. That is the case this runs on for every line of a
// streamed block, not the table itself.
func parseTable(lines []string, start int) (tableBlock, int, bool) {
	if start+1 >= len(lines) {
		return tableBlock{}, start, false
	}
	if !strings.Contains(lines[start], "|") {
		return tableBlock{}, start, false
	}
	// A delimiter row is dashes and colons with a pipe, so a line without a
	// dash cannot be one. This is the cheapest test that rejects almost every
	// non-table line.
	if !strings.Contains(lines[start+1], "-") {
		return tableBlock{}, start, false
	}
	align, ok := parseTableAlignments(lines[start+1], tableCellCount(lines[start]))
	if !ok {
		return tableBlock{}, start, false
	}
	header := splitTableRow(lines[start])
	if len(header) != len(align) {
		return tableBlock{}, start, false
	}
	table := tableBlock{header: header, align: align}
	next := start + 2
	for ; next < len(lines); next++ {
		if !strings.Contains(lines[next], "|") {
			break
		}
		if strings.HasPrefix(strings.TrimSpace(lines[next]), "```") {
			break
		}
		table.rows = append(table.rows, fitTableRow(splitTableRow(lines[next]), len(header)))
	}
	return table, next, true
}

// tableCellCount counts the cells a row will split into without building them,
// so the delimiter check can run before the header is split.
func tableCellCount(raw string) int {
	line := strings.TrimSpace(raw)
	line = strings.TrimPrefix(line, "|")
	if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, "\\|") {
		line = line[:len(line)-1]
	}
	count := 1
	for index := 0; index < len(line); index++ {
		switch line[index] {
		case '\\':
			// `\|` is one escaped pipe inside a cell, not a cell boundary.
			index++
		case '|':
			count++
		}
	}
	return count
}

// parseTableAlignments reads the delimiter row. It has to pin one cell per
// column, and every cell has to be a run of dashes with optional colons.
func parseTableAlignments(raw string, columns int) ([]tableAlign, bool) {
	cells := splitTableRow(raw)
	if len(cells) != columns {
		return nil, false
	}
	align := make([]tableAlign, len(cells))
	for index, cell := range cells {
		parsed, ok := parseTableAlignment(cell)
		if !ok {
			return nil, false
		}
		align[index] = parsed
	}
	return align, true
}

func parseTableAlignment(cell string) (tableAlign, bool) {
	left := strings.HasPrefix(cell, ":")
	right := strings.HasSuffix(cell, ":")
	body := strings.TrimSuffix(strings.TrimPrefix(cell, ":"), ":")
	if strings.Trim(body, "-") != "" || len(body) == 0 {
		return table_left, false
	}
	switch {
	case left && right:
		return table_center, true
	case right:
		return table_right, true
	default:
		return table_left, true
	}
}

// splitTableRow cuts one row into trimmed cells, honouring `\|` so a cell can
// hold the pipe character and still stay one cell.
func splitTableRow(raw string) []string {
	line := strings.TrimSpace(raw)
	line = strings.TrimPrefix(line, "|")
	if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, "\\|") {
		line = line[:len(line)-1]
	}
	cells := make([]string, 0, 2)
	var cell strings.Builder
	for index := 0; index < len(line); index++ {
		if line[index] == '\\' && index+1 < len(line) && line[index+1] == '|' {
			cell.WriteByte('|')
			index++
			continue
		}
		if line[index] == '|' {
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
			continue
		}
		cell.WriteByte(line[index])
	}
	return append(cells, strings.TrimSpace(cell.String()))
}

// fitTableRow pads or crops a row to the header's column count so a ragged
// body row renders as a gap rather than shifting every column after it.
func fitTableRow(cells []string, columns int) []string {
	row := make([]string, columns)
	copy(row, cells)
	return row
}

// columnWidths sizes each column to its widest *rendered* cell — inline
// markup costs no columns once it is styled — then takes columns down a glyph
// at a time while the row is wider than the terminal. The widest column gives
// way first, which is what keeps a table's short columns intact.
func (renderer *MarkdownRenderer) columnWidths(table tableBlock, width int) []int {
	widths := make([]int, len(table.header))
	measure := func(cells []string, header bool) {
		for index, cell := range cells {
			widths[index] = max(widths[index],
				visibleWidth(renderer.tableCell(cell, header)))
		}
	}
	measure(table.header, true)
	for _, row := range table.rows {
		measure(row, false)
	}
	budget := width - tableFrameColumns(len(widths))
	for tableColumns(widths) > budget {
		widest := widestShrinkable(widths)
		if widest < 0 {
			break
		}
		widths[widest]--
	}
	return widths
}

// widestShrinkable is the index of the widest column still above the minimum
// width, or -1 when nothing can give way.
func widestShrinkable(widths []int) int {
	widest := -1
	for index, value := range widths {
		if value <= table_column_min {
			continue
		}
		if widest < 0 || value > widths[widest] {
			widest = index
		}
	}
	return widest
}

func tableColumns(widths []int) int {
	total := 0
	for _, value := range widths {
		total += value
	}
	return total
}

// tableFrameColumns is the fixed column cost of a row: each cell carries a
// pad either side plus its rule, and the last rule closes the row.
func tableFrameColumns(columns int) int {
	return columns*table_border_columns + 1
}

func (renderer *MarkdownRenderer) renderTable(table tableBlock, width int) []string {
	widths := renderer.columnWidths(table, width)
	lines := make([]string, 0, len(table.rows)+2)
	lines = append(lines, renderer.renderTableRow(table.header, widths, table.align, true))
	lines = append(lines, renderer.tableRule(widths))
	for _, row := range table.rows {
		lines = append(lines, renderer.renderTableRow(row, widths, table.align, false))
	}
	return lines
}

// tableCell is one cell as it will be drawn: the inline markup resolved to
// styled text, and either way measured by what survives on screen.
func (renderer *MarkdownRenderer) tableCell(cell string, is_header bool) string {
	if is_header {
		return boldFgText(renderer.palette.AccentBright, cell)
	}
	return renderer.styleInline(cell)
}

// renderTableRow draws one framed row. Cells are cropped to the column width
// before they are styled so a long cell ends in an ellipsis instead of pushing
// the row past the budget it was given.
func (renderer *MarkdownRenderer) renderTableRow(
	cells []string,
	widths []int,
	align []tableAlign,
	is_header bool,
) string {
	var builder strings.Builder
	builder.WriteString(fgText(renderer.palette.Dim, "│"))
	for index, width := range widths {
		cell := ""
		if index < len(cells) {
			cell = cropTableCell(cells[index], width)
		}
		builder.WriteString(fgText(renderer.palette.Dim, " "))
		builder.WriteString(renderer.alignTableCell(cell, width, align[index], is_header))
		builder.WriteString(fgText(renderer.palette.Dim, " │"))
	}
	return builder.String()
}

// cropTableCell trims a cell to the column width, which was measured on the
// styled cell. A cell whose markers make the raw text look wide is cropped on
// its plain text, so `**luna**` in a column sized for `luna` keeps its letters
// instead of losing one to an ellipsis.
func cropTableCell(cell string, width int) string {
	if visibleWidth(cell) <= width {
		return cell
	}
	return truncatePlain(stripInlineMarkup(cell), width)
}

func stripInlineMarkup(cell string) string {
	return strings.NewReplacer("**", "", "`", "").Replace(cell)
}

func (renderer *MarkdownRenderer) alignTableCell(
	cell string,
	width int,
	alignment tableAlign,
	is_header bool,
) string {
	styled := renderer.tableCell(cell, is_header)
	gap := max(0, width-visibleWidth(styled))
	left := 0
	switch alignment {
	case table_center:
		left = gap / 2
	case table_right:
		left = gap
	}
	return strings.Repeat(" ", left) + styled + strings.Repeat(" ", gap-left)
}

// tableRule draws the rule under the header, with the same cross junctions
// the columns sit between so the frame reads as one grid.
func (renderer *MarkdownRenderer) tableRule(widths []int) string {
	rule := func(text string) string {
		return fgText(renderer.palette.Dim, text)
	}
	var builder strings.Builder
	builder.WriteString(rule("├"))
	for index, width := range widths {
		builder.WriteString(rule(strings.Repeat("─", width+2)))
		if index < len(widths)-1 {
			builder.WriteString(rule("┼"))
		}
	}
	builder.WriteString(rule("┤"))
	return builder.String()
}
