package tui

import (
	"strings"
	"testing"

	"hex/internal/engine"
)

// TestComposerCursorColumnTracksWideGlyph asserts the caret column accounts for
// the two columns a wide glyph occupies, so the caret lands where the text ends
// in the rendered row instead of drifting left by one per wide glyph.
func TestComposerCursorColumnTracksWideGlyph(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(40, 20)

	app.composer.InsertString("ab💎")
	screen, _ := app.RenderFrame()
	rows := strings.Split(screen, "\r\n")
	_, col, visible := app.CursorPosition()
	if !visible {
		t.Fatal("expected a visible composer cursor")
	}
	plain := StripANSI(rows[app.cursor_row-1])
	prefix := " › ab💎"
	if !strings.HasPrefix(plain, prefix) {
		t.Fatalf("composer row = %q, want prefix %q", plain, prefix)
	}
	if want := terminalColumns(prefix) + 1; col != want {
		t.Fatalf("cursor column %d, want %d (one past %q)", col, want, prefix)
	}
}

// TestComposerWideGlyphsWrapByColumns wraps a run of wide glyphs and checks the
// rows, the rendered frame, and the up/down column goal all agree on columns.
func TestComposerWideGlyphsWrapByColumns(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(40, 20)
	app.composer.InsertString(strings.Repeat("💎", 100))
	width := app.composerTextWidth()
	rows := app.composer.VisualRows(width)
	if len(rows) < 2 {
		t.Fatalf("expected the wide glyph run to wrap, got %+v", rows)
	}
	runes := app.composer.Runes()
	for _, row := range rows {
		if got := terminalColumns(string(runes[row.start:row.end])); got > width {
			t.Fatalf("composer row %+v is %d columns (max %d)", row, got, width)
		}
	}
	screen, _ := app.RenderFrame()
	for idx, line := range strings.Split(screen, "\r\n") {
		if got := terminalColumns(line); got > 40 {
			t.Fatalf("row %d overflows: %d columns: %q", idx, got, line)
		}
	}

	app.composer.MoveLineEnd()
	goal_row, goal_col := app.composer.VisualCursor(rows)
	app.HandleKey(KeyEvent{Name: "up"})
	row, col := app.composer.VisualCursor(app.composer.VisualRows(width))
	if row != goal_row-1 {
		t.Fatalf("expected up to move to row %d, got %d", goal_row-1, row)
	}
	if col > goal_col {
		t.Fatalf("column goal drifted upward: %d > %d", col, goal_col)
	}
	if _, _, col_visible := app.CursorPosition(); !col_visible {
		t.Fatal("expected a visible cursor on the wrapped row")
	}
}
