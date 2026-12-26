package tui

import (
	"strings"
	"testing"

	"hex/internal/engine"
)

// frame_widths sweeps terminal widths narrow enough that wide glyphs straddle
// a padding budget at several of them.
var frame_widths = []int{40, 61, 80, 97}

// test_tab_columns is the test oracle's own tab stop, independent of the
// production constant so the oracle never agrees with itself by construction.
const test_tab_columns = 4

// test_wide_glyphs is the test oracle's own belief about glyph widths, kept
// independent of the production table so these tests fail on a tree that
// measures columns with rune counts rather than agreeing with itself.
var test_wide_glyphs = map[rune]bool{
	'💎': true, '｜': true, '⏳': true, '✅': true, '思': true, '＋': true,
}

// terminalColumns is the reference terminal column count for a rendered row.
func terminalColumns(text string) int {
	width := 0
	in_escape := false
	for _, char := range text {
		switch {
		case char == '\x1b':
			in_escape = true
		case in_escape:
			if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') {
				in_escape = false
			}
		case test_wide_glyphs[char]:
			width += 2
		case char == '\t':
			width += test_tab_columns - (width % test_tab_columns)
		default:
			width++
		}
	}
	return width
}

// renderWideFrame renders one 30-row frame whose transcript carries wide glyphs
// in assistant prose, thinking text, a code fence and a diff row. Content is
// long enough to force clipping at the row budget, which is where rune-counted
// padding under-fills and rune-counted clipping overflows.
func renderWideFrame(t *testing.T, width int) ([]string, *App) {
	t.Helper()
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(width, 30)
	wide_run := strings.Repeat("💎", 90)
	snap := engine.StateSnapshot{
		Session: engine.Session{
			Provider: "openai",
			Model:    "luna",
			Entries: []engine.Entry{
				{Kind: engine.EntryUser, Content: "what is 💎 doing? " + wide_run},
				{
					Kind: engine.EntryAssistant,
					Thinking: "⏳ waiting ✅ done ｜ wide 思 text " + wide_run +
						" tail",
					Content: "Here ✅ is a gem 💎 and ｜ column math " + wide_run +
						"\n```go\ns := \"✅\" // 思 " + wide_run + "\n```\n" +
						"… and a ⚠ warning with an ↗ arrow " + wide_run,
				},
				{
					Kind:    engine.EntryTool,
					Summary: "edit 💎 file " + wide_run,
					Diff: "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n" +
						"-old := \"✅\" " + wide_run + "\n+new := \"💎\" " +
						wide_run + "\n",
				},
			},
		},
	}
	inner := max(8, width-2*chat_margin_cols)
	for idx, row := range app.renderTranscriptLines(snap, inner) {
		if got := terminalColumns(row); got > inner {
			t.Fatalf("width %d transcript row %d is %d columns (max %d): %q",
				width, idx, got, inner, row)
		}
	}
	screen, _ := app.RenderFrame()
	rows := strings.Split(screen, "\r\n")
	if len(rows) != 30 {
		t.Fatalf("width %d: expected 30 rows, got %d", width, len(rows))
	}
	return rows, app
}

func TestFrameRowsNeverExceedTerminalWidth(t *testing.T) {
	for _, width := range frame_widths {
		rows, _ := renderWideFrame(t, width)
		for idx, row := range rows {
			if got := terminalColumns(row); got > width {
				t.Fatalf("width %d row %d overflows: %d columns: %q", width, idx, got, row)
			}
		}
	}
}

// TestBackgroundRowsFillTerminalWidth is the assertion that would have caught
// the stray-cell bug: a row painted with a background fill must be exactly the
// terminal width, or the terminal autowraps and leaves stale cells behind.
func TestBackgroundRowsFillTerminalWidth(t *testing.T) {
	for _, width := range frame_widths {
		rows, _ := renderWideFrame(t, width)
		for idx, row := range rows {
			if !strings.Contains(row, "\x1b[48;2;") {
				continue
			}
			if got := terminalColumns(row); got != width {
				t.Fatalf("width %d row %d is %d columns, want %d: %q",
					width, idx, got, width, row)
			}
		}
	}
}
