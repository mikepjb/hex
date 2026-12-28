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
//
// A row with no backslash in it - which is nearly every row - splits with
// strings.Split and a trim per cell, 178 ns against 737 ns for the byte loop
// that has to look for an escaped pipe at all. The escaped path is unchanged,
// so `\|` still stays inside its cell.
func splitTableRow(raw string) []string {
	line := strings.TrimSpace(raw)
	line = strings.TrimPrefix(line, "|")
	if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, "\\|") {
		line = line[:len(line)-1]
	}
	if !strings.Contains(line, "\\") {
		cells := strings.Split(line, "|")
		for index := range cells {
			cells[index] = strings.TrimSpace(cells[index])
		}
		return cells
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
func (renderer *MarkdownRenderer) columnWidths(resolved [][]styledCell, width int) []int {
	widths := make([]int, len(resolved[0]))
	for _, row := range resolved {
		for index, cell := range row {
			widths[index] = max(widths[index], cell.width)
		}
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

// tableFrame holds the table's fixed punctuation, already styled.
//
// Every framed row writes the same four Dim-coloured pieces: the leading rule,
// the pad after it, the pad-plus-rule after each cell, and the rule under the
// header. Building them with fgText per row was nine colour sequences per row
// - 1.1 us of a 1.5 us row, measured - for strings that never change, so they
// are built once when the renderer is made and reused for every row of every
// table it draws.
type tableFrame struct {
	bar  string
	pad  string
	rule string
	top  string
	mid  string
	end  string
}

func newTableFrame(palette Palette) tableFrame {
	return tableFrame{
		bar:  fgText(palette.Dim, "│"),
		pad:  fgText(palette.Dim, " "),
		rule: fgText(palette.Dim, " │"),
		top:  fgText(palette.Dim, "├"),
		mid:  fgText(palette.Dim, "┼"),
		end:  fgText(palette.Dim, "┤"),
	}
}

// tableFrameColumns is the fixed column cost of a row: each cell carries a
// pad either side plus its rule, and the last rule closes the row.
func tableFrameColumns(columns int) int {
	return columns*table_border_columns + 1
}

func (renderer *MarkdownRenderer) renderTable(table tableBlock, width int) []string {
	resolved := renderer.resolveTable(table)
	widths := renderer.columnWidths(resolved, width)
	lines := make([]string, 0, len(table.rows)+2)
	lines = append(lines, renderer.renderResolvedRow(resolved[0], widths, table.align))
	lines = append(lines, renderer.tableRule(widths))
	for _, row := range resolved[1:] {
		lines = append(lines, renderer.renderResolvedRow(row, widths, table.align))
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

// styledCell is a cell resolved once: the styled string that will be drawn and
// the columns it occupies. Measuring and drawing used to style every cell
// twice, and each visibleWidth walks the SGR escapes byte by byte, which was
// most of what a table cost to render.
//
// raw is kept so a cell that overflows its column can be cropped on its plain
// text. Cropping must never run on text as it will be *drawn*: stripInlineMarkup
// only knows `**` and backticks, so it would leave the SGR escapes in place and
// the crop would count them as columns, emptying the cell.
type styledCell struct {
	text  string
	raw   string
	width int
}

// resolveCell styles a cell and measures it in one pass, so draw does not
// style it again.
func (renderer *MarkdownRenderer) resolveCell(cell string, is_header bool) styledCell {
	text := renderer.tableCell(cell, is_header)
	return styledCell{text: text, raw: cell, width: visibleWidth(text)}
}

// resolveTable styles every cell of a parsed table once, header included.
// resolveTable's result is indexed [row][column] with the header at row 0.
func (renderer *MarkdownRenderer) resolveTable(table tableBlock) [][]styledCell {
	resolved := make([][]styledCell, 0, len(table.rows)+1)
	resolved = append(resolved, renderer.resolveRow(table.header, true))
	for _, row := range table.rows {
		resolved = append(resolved, renderer.resolveRow(row, false))
	}
	return resolved
}

// rowKey names one resolved table row: its cells' texts and whether it is the
// header. Cells cannot contain a NUL because the markdown came from a text
// block - a NUL in a cell would already have been a control character, and the
// key only has to be injective over the strings a row can hold.
type rowKey struct {
	cells     string
	is_header bool
}

// table_row_cache_max bounds the row memo. A streamed table adds one row key
// per token while a cell is still being typed, so without the cap a long
// reply would keep every intermediate spelling of its last cell.
const table_row_cache_max int = 512

// resolveRow styles every cell of one row, served from the row memo when this
// exact row has been resolved before.
//
// A streamed table only ever appends rows: over a 64-row table arriving one row
// at a time the same 65 rows are visited 2144 times, so 97% of the styling was
// recomputed for a row whose text had not changed. Styling a cell is ~300 ns
// against ~40 ns to measure the styled result, so a hit is most of the row's
// cost back.
//
// The returned slice is shared with the memo and must be treated as read-only:
// callers measure and draw it, they never write to it.
func (renderer *MarkdownRenderer) resolveRow(cells []string, is_header bool) []styledCell {
	key := rowKey{cells: strings.Join(cells, "\x00"), is_header: is_header}
	if cached, ok := renderer.row_cache[key]; ok {
		return cached
	}
	row := make([]styledCell, len(cells))
	for index, cell := range cells {
		row[index] = renderer.resolveCell(cell, is_header)
	}
	if len(renderer.row_cache) >= table_row_cache_max {
		clear(renderer.row_cache)
	}
	renderer.row_cache[key] = row
	return row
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
	resolved := make([]styledCell, len(cells))
	for index, cell := range cells {
		resolved[index] = renderer.resolveCell(cell, is_header)
	}
	return renderer.renderResolvedRow(resolved, widths, align)
}

// renderResolvedRow draws a row whose cells are already styled and measured.
func (renderer *MarkdownRenderer) renderResolvedRow(
	cells []styledCell,
	widths []int,
	align []tableAlign,
) string {
	var builder strings.Builder
	builder.WriteString(renderer.table_frame.bar)
	for index, width := range widths {
		cell := styledCell{}
		if index < len(cells) {
			cell = cropStyledCell(cells[index], width)
		}
		builder.WriteString(renderer.table_frame.pad)
		builder.WriteString(alignStyledCell(cell, width, align[index]))
		builder.WriteString(renderer.table_frame.rule)
	}
	return builder.String()
}

// cropStyledCell trims a resolved cell to the column width, cropping the raw
// markdown rather than the styled text. A cell whose markers make the raw text
// look wide is cropped on its plain text, so `**luna**` in a column sized for
// `luna` keeps its letters instead of losing one to an ellipsis.
func cropStyledCell(cell styledCell, width int) styledCell {
	if cell.width <= width {
		return cell
	}
	plain, cols := truncatePlainWidth(stripInlineMarkup(cell.raw), width)
	return styledCell{text: plain, raw: plain, width: cols}
}

// inline_markup_stripper removes the two inline markers stripInlineMarkup
// knows about. It lives at package scope because building a Replacer per call
// was 1.3 us against 312 ns for reusing one, and this runs for every cell that
// overflows its column on every table render.
var inline_markup_stripper = strings.NewReplacer("**", "", "`", "")

// stripInlineMarkup drops the inline markers a table cell may carry. A cell
// with neither marker is returned untouched without walking it: the Replacer
// scans every byte, and most overflowing cells in a real table (`a longer cell
// that clips`) carry no markup at all.
func stripInlineMarkup(cell string) string {
	if !strings.ContainsAny(cell, "*`") {
		return cell
	}
	return inline_markup_stripper.Replace(cell)
}

func alignStyledCell(cell styledCell, width int, alignment tableAlign) string {
	gap := max(0, width-cell.width)
	left := 0
	switch alignment {
	case table_center:
		left = gap / 2
	case table_right:
		left = gap
	}
	return strings.Repeat(" ", left) + cell.text + strings.Repeat(" ", gap-left)
}

// tableRule draws the rule under the header, with the same cross junctions
// the columns sit between so the frame reads as one grid.
func (renderer *MarkdownRenderer) tableRule(widths []int) string {
	rule := func(text string) string {
		return fgText(renderer.palette.Dim, text)
	}
	var builder strings.Builder
	builder.WriteString(renderer.table_frame.top)
	for index, width := range widths {
		builder.WriteString(rule(strings.Repeat("─", width+2)))
		if index < len(widths)-1 {
			builder.WriteString(renderer.table_frame.mid)
		}
	}
	builder.WriteString(renderer.table_frame.end)
	return builder.String()
}
