package tui

import (
	"context"
	"slices"
	"strings"
	"testing"

	"hex/internal/engine"
	"hex/internal/provider"
)

const sample_table = "Here is the breakdown:\n\n" +
	"| Provider | Model | Notes |\n" +
	"|----------|:-----:|------:|\n" +
	"| hyper | claude-sonnet-4 | fast |\n" +
	"| openai | **luna** | cheapest `tier` |\n" +
	"\nEnd."

func TestMarkdownRendersTablesAsAGrid(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	lines := renderer.Render(sample_table, 80)
	joined := plainRows(lines)

	if !strings.Contains(joined, "Provider") || !strings.Contains(joined, "cheapest tier") {
		t.Fatalf("table cells missing from render:\n%s", joined)
	}
	rows := 0
	for _, line := range lines {
		text := plainRow(line)
		if !strings.HasPrefix(text, "│") {
			continue
		}
		rows++
		if !strings.HasSuffix(strings.TrimRight(text, " "), "│") {
			t.Fatalf("table row is not closed on the right: %q", text)
		}
	}
	if !strings.Contains(joined, "├") || !strings.Contains(joined, "┼") {
		t.Fatalf("header rule missing from the grid:\n%s", joined)
	}
	if rows != 3 {
		t.Fatalf("expected a header and two body rows, got %d rows:\n%s", rows, joined)
	}
	// The delimiter row is structure, not content: it must not be printed.
	if strings.Contains(joined, ":-----:") {
		t.Fatalf("delimiter row leaked into the render:\n%s", joined)
	}
}

func TestMarkdownTableRowsFitTheWidthTheyAreGiven(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	for _, width := range []int{80, 40, 24} {
		for _, line := range renderer.Render(sample_table, width) {
			if got := visibleWidth(line); got > width {
				t.Fatalf("width %d: row is %d columns: %q",
					width, got, plainRow(line))
			}
		}
	}
}

func TestMarkdownTableAlignsCells(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	table, _, ok := parseTable([]string{
		"| left | center | right |",
		"|:-----|:------:|------:|",
		"| a    | b      | c     |",
	}, 0)
	if !ok {
		t.Fatal("expected a table")
	}
	want := []tableAlign{table_left, table_center, table_right}
	for index, alignment := range want {
		if table.align[index] != alignment {
			t.Fatalf("column %d alignment = %v, want %v", index, table.align[index], alignment)
		}
	}
	widths := renderer.columnWidths(renderer.resolveTable(table), 80)
	rendered := plainRow(renderer.renderTableRow(table.rows[0], widths, table.align, false))
	if !strings.Contains(rendered, "│ a") || !strings.Contains(rendered, "c │") {
		t.Fatalf("unexpected alignment:\n%s", rendered)
	}
	// `a` is left, `c` is right and `b` sits in the middle of its column, so a
	// centred `b` is the only one that is not flush against a rule.
	if strings.Index(rendered, "b") == strings.Index(rendered, "a")+2 {
		t.Fatalf("centre column did not centre: %q", rendered)
	}
}

func TestMarkdownTableNeedsADelimiterRow(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	prose := "we compare a | b in prose\n| not a table |\nstill prose"
	lines := renderer.Render(prose, 80)
	if strings.HasPrefix(plainRow(lines[0]), "│") {
		t.Fatalf("prose was mistaken for a table:\n%s", plainRows(lines))
	}
}

func TestMarkdownTableKeepsEscapedPipesInOneCell(t *testing.T) {
	table, next, ok := parseTable([]string{
		"| cmd | note |",
		"|-----|------|",
		"| `a \\| b` | piped |",
		"after the table",
	}, 0)
	if !ok {
		t.Fatal("expected a table")
	}
	if next != 3 {
		t.Fatalf("table consumed %d lines, want 3", next)
	}
	if len(table.rows) != 1 || len(table.rows[0]) != 2 {
		t.Fatalf("unexpected rows: %#v", table.rows)
	}
	if table.rows[0][0] != "`a | b`" {
		t.Fatalf("escaped pipe was not kept in its cell: %q", table.rows[0][0])
	}
}

func TestMarkdownTableDoesNotEatAFence(t *testing.T) {
	text := "| a | b |\n|---|---|\n| 1 | 2 |\n```\n| code | fence |\n```"
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	lines := plainRows(renderer.Render(text, 80))
	if !strings.Contains(lines, "| code | fence |") {
		t.Fatalf("fenced block lost:\n%s", lines)
	}
}

func plainRows(lines []string) string {
	plain := make([]string, len(lines))
	for index, line := range lines {
		plain[index] = plainRow(line)
	}
	return strings.Join(plain, "\n")
}

// TestMarkdownTableThroughChatTranscript renders a table the way a person sees
// it: an assistant entry in the chat viewport, after the viewport's own
// margins and the row clipping every rendered row goes through. The renderer
// tests call Render directly, so this is the one that would catch a table
// being laid out against a width the chat view never gave it.
func TestMarkdownTableThroughChatTranscript(t *testing.T) {
	fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{{
			Events: []provider.Event{{
				Kind: provider.EventTextDelta,
				Text: "Before the table.\n\n" +
					"| Adapter | Tool | Gate |\n" +
					"|---------|:----:|-----:|\n" +
					"| gofmt | gofmt | lint |\n" +
					"| py_compile | in-process | lint |\n" +
					"\nAfter the table.",
			}},
		}},
	}
	eng := engine.New(engine.Options{
		ProviderName: "fake",
		ModelName:    "luna",
		Client:       fake,
	})
	if err := eng.SendPrompt(context.Background(), "list the adapters"); err != nil {
		t.Fatal(err)
	}
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 30)
	rows, _ := app.RenderRows()
	joined := strings.Join(app.last_plain, "\n")

	if !strings.Contains(joined, "Adapter") || !strings.Contains(joined, "in-process") {
		t.Fatalf("table cells missing from the transcript:\n%s", joined)
	}
	if strings.Contains(joined, ":----:") {
		t.Fatalf("delimiter row leaked into the transcript:\n%s", joined)
	}
	table_rows := 0
	for _, row := range app.last_plain {
		if !strings.Contains(row, "│") {
			continue
		}
		table_rows++
	}
	if table_rows < 3 {
		t.Fatalf("expected a framed header and body rows, got %d:\n%s", table_rows, joined)
	}
	// Every screen row is padded or clipped to the chat width, so the frame
	// is what enforces it: a table row wider than the viewport would push the
	// margin off and leave a ragged right edge.
	for index, row := range rows {
		if got := terminalColumns(row); got != 80 {
			t.Fatalf("screen row %d is %d columns, want 80: %q",
				index, got, app.last_plain[index])
		}
	}
}

// plainRow drops the SGR escapes so a test can assert on the glyphs a person
// actually sees.
func plainRow(text string) string {
	var builder strings.Builder
	in_escape := false
	for index := 0; index < len(text); index++ {
		if text[index] == '\x1b' {
			in_escape = true
			continue
		}
		if in_escape {
			if (text[index] >= 'a' && text[index] <= 'z') ||
				(text[index] >= 'A' && text[index] <= 'Z') {
				in_escape = false
			}
			continue
		}
		builder.WriteByte(text[index])
	}
	return builder.String()
}

// A line of prose with a pipe in it is the common case parseTable has to
// reject, because renderUncached calls it for every line that contains one.
// The rejection has to happen before the header is split, or a streamed block
// of piped prose allocates a cell slice per line per token.
func TestParseTableRejectsPipedProseWithoutAllocating(t *testing.T) {
	lines := []string{
		"a line of prose with a | pipe in it",
		"another line of prose with a | pipe in it",
	}
	allocs := testing.AllocsPerRun(200, func() {
		if _, _, ok := parseTable(lines, 0); ok {
			t.Fatal("piped prose parsed as a table")
		}
	})
	if allocs > 0 {
		t.Fatalf("rejecting piped prose allocated %v times, want no allocations", allocs)
	}
}

// The delimiter row's cell count is taken from the header without building the
// header's cells, so the count has to agree with what splitTableRow produces,
// including the `\|` escape and a row that omits its outer pipes.
func TestTableCellCountMatchesSplitTableRow(t *testing.T) {
	rows := []string{
		"| a | b | c |",
		"| a | b | c",
		"a | b | c",
		"| a \\| b | c |",
		"| `code | more` | b |",
		"| a |",
		"| a | b \\| |",
	}
	for _, raw := range rows {
		want := len(splitTableRow(raw))
		if got := tableCellCount(raw); got != want {
			t.Fatalf("tableCellCount(%q) = %d, splitTableRow gives %d", raw, got, want)
		}
	}
}

// A cell is styled once, then measured and drawn from that one resolution.
// The width that decides the column has to be the width the drawn cell reports,
// so a cropped cell is cropped against the columns it actually occupies.
func TestMarkdownTableCropsStyledCellsOnce(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	table, _, ok := parseTable([]string{
		"| small | wide |",
		"| --- | --- |",
		"| " + strings.Repeat("b", 30) + " | " + strings.Repeat("z", 40) + " |",
	}, 0)
	if !ok {
		t.Fatal("expected a table")
	}
	rendered := renderer.renderTable(table, 40)
	if len(rendered) != 3 {
		t.Fatalf("rendered %d rows for a header, a rule and one body row", len(rendered))
	}
	for _, line := range rendered {
		if got := visibleWidth(line); got != 40 {
			t.Fatalf("row is %d columns, want exactly 40:\n%s", got, plainRow(line))
		}
	}
	// Both columns are over their share, so both body cells end in the
	// ellipsis the crop puts on a truncated cell.
	body := plainRow(rendered[len(rendered)-1])
	if strings.Count(body, "…") != 2 {
		t.Fatalf("expected both cropped cells marked, got:\n%s", body)
	}
}

// TestStripInlineMarkupLeavesOtherTextAlone pins the package-scope replacer to
// the two markers it knows. Table cells crop on the stripped text, so a marker
// it silently started removing would change which characters a clipped cell
// keeps.
func TestStripInlineMarkupLeavesOtherTextAlone(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"**luna**", "luna"},
		{"`code`", "code"},
		{"**a** and `b`", "a and b"},
		{"a * b", "a * b"},
		{"plain", "plain"},
		{"**unclosed", "unclosed"},
	}
	for _, item := range cases {
		if got := stripInlineMarkup(item.raw); got != item.want {
			t.Fatalf("stripInlineMarkup(%q) = %q, want %q", item.raw, got, item.want)
		}
	}
}

// TestTableFrameMatchesPerRowStyling pins the pre-styled table punctuation to
// what building it with fgText per row produced. It is the same escapes either
// way, and a wrong pad or a missing reset would still read correctly in a
// terminal until two rows shared a background.
func TestTableFrameMatchesPerRowStyling(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	table, _, ok := parseTable(strings.Split(bench_tableRows(4), "\n"), 0)
	if !ok {
		t.Fatal("expected the bench table to parse")
	}
	resolved := renderer.resolveTable(table)
	widths := renderer.columnWidths(resolved, bench_chat_in)
	dim := renderer.palette.Dim

	got := renderer.renderResolvedRow(resolved[1], widths, table.align)
	var want strings.Builder
	want.WriteString(fgText(dim, "│"))
	for index, width := range widths {
		cell := styledCell{}
		if index < len(resolved[1]) {
			cell = cropStyledCell(resolved[1][index], width)
		}
		want.WriteString(fgText(dim, " "))
		want.WriteString(alignStyledCell(cell, width, table.align[index]))
		want.WriteString(fgText(dim, " │"))
	}
	if got != want.String() {
		t.Fatalf("framed row differs from per-row styling\n got: %q\nwant: %q",
			got, want.String())
	}

	rule := renderer.tableRule(widths)
	var want_rule strings.Builder
	want_rule.WriteString(fgText(dim, "├"))
	for index, width := range widths {
		want_rule.WriteString(fgText(dim, strings.Repeat("─", width+2)))
		if index < len(widths)-1 {
			want_rule.WriteString(fgText(dim, "┼"))
		}
	}
	want_rule.WriteString(fgText(dim, "┤"))
	if rule != want_rule.String() {
		t.Fatalf("header rule differs from per-row styling\n got: %q\nwant: %q",
			rule, want_rule.String())
	}
}

// TestRowMemoMatchesUncachedResolve pins the resolved-row memo to a cold
// resolve. The key is the joined cell texts plus the header flag; a key missing
// either would serve a body row's styling for the header or vice versa, and
// only a table whose header and body spell the same words would notice.
func TestRowMemoMatchesUncachedResolve(t *testing.T) {
	blocks := []string{
		bench_tableRows(64),
		"| a | b |\n| --- | --- |\n| a | b |\n| `a` | **b** |\n",
		"| **bold** | `code` |\n| --- | --- |\n",
	}
	for _, block := range blocks {
		cached := NewMarkdownRenderer(PaletteFor("#78a9ff"))
		cold := NewMarkdownRenderer(PaletteFor("#78a9ff"))
		lines := strings.Split(strings.TrimRight(block, "\n"), "\n")
		// Replay it the way a streamed table arrives: one row at a time.
		for count := 3; count <= len(lines); count++ {
			table, _, ok := parseTable(lines[:count], 0)
			if !ok {
				t.Fatalf("table broke at line %d of %q", count, block)
			}
			got := cached.resolveTable(table)
			want := cold.resolveTable(table)
			if len(got) != len(want) {
				t.Fatalf("row count %d != %d", len(got), len(want))
			}
			for index := range want {
				if !slices.Equal(got[index], want[index]) {
					t.Fatalf("row %d resolved differently:\n got: %+v\nwant: %+v",
						index, got[index], want[index])
				}
			}
		}
	}
}

// TestRowMemoSeparatesHeaderFromBody covers the is_header half of the key: the
// same words render bold-accent as a header and inline-styled as a body row.
func TestRowMemoSeparatesHeaderFromBody(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	cells := []string{"same", "words"}
	header := renderer.resolveRow(cells, true)
	body := renderer.resolveRow(cells, false)
	if slices.Equal(header, body) {
		t.Fatal("a header and a body row with the same cells resolved identically")
	}
}

// TestRowMemoStaysBounded covers the cap: a streamed cell adds one key per
// token, so the memo must not grow without bound, and a cleared memo must still
// resolve what it dropped.
func TestRowMemoStaysBounded(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	for step := range table_row_cache_max * 2 {
		renderer.resolveRow([]string{"cell", strings.Repeat("z", step%64)}, false)
		if len(renderer.row_cache) > table_row_cache_max {
			t.Fatalf("row memo grew to %d entries past its bound of %d",
				len(renderer.row_cache), table_row_cache_max)
		}
	}
	got := renderer.resolveRow([]string{"after", "clear"}, false)
	cold := NewMarkdownRenderer(PaletteFor("#78a9ff")).resolveRow([]string{"after", "clear"}, false)
	if !slices.Equal(got, cold) {
		t.Fatalf("resolve after a memo clear differs\n got: %+v\nwant: %+v", got, cold)
	}
}

// TestSplitTableRowFastPathMatchesEscapedPath pins the no-backslash shortcut to
// the byte loop it replaces. A cell holding a literal pipe only reaches the
// escaped path, so the two must produce identical cells for every row shape.
func TestSplitTableRowFastPathMatchesEscapedPath(t *testing.T) {
	rows := []string{
		"| a | b | c |",
		"| a | b | c",
		"a | b | c",
		"| a \\| b | c |",
		"| `code | more` | b |",
		"| a |",
		"| a | b \\| |",
		"|  spaced   cells  | x |",
		"|",
		"| |",
		"a",
	}
	for _, raw := range rows {
		line := strings.TrimSpace(raw)
		line = strings.TrimPrefix(line, "|")
		if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, "\\|") {
			line = line[:len(line)-1]
		}
		want := referenceSplitTableRow(line)
		got := splitTableRow(raw)
		if !slices.Equal(got, want) {
			t.Fatalf("splitTableRow(%q) = %q, reference gives %q", raw, got, want)
		}
	}
}

// referenceSplitTableRow is the byte loop the fast path replaces, kept so the
// two can be compared directly.
func referenceSplitTableRow(line string) []string {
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
