package tui

import (
	"strings"
	"testing"

	"hex/internal/engine"
)

func TestExpandTabsRewritesRawTabsAsColumns(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"no tab unchanged", "plain text", "plain text"},
		{"leading tab", "\tx", "    x"},
		{"mid row tab", "ab\tc", "ab  c"},
		{"tab stop boundary", "abcd\te", "abcd    e"},
		{"two tabs", "\t\tx", "        x"},
		{"tab after wide glyph", "💎\tx", "💎  x"},
		{"tab after sgr", "\x1b[0m\tx", "\x1b[0m    x"},
	}
	for _, test_case := range cases {
		t.Run(test_case.name, func(t *testing.T) {
			got := expandTabs(test_case.text)
			if got != test_case.want {
				t.Fatalf("expandTabs(%q) = %q, want %q",
					test_case.text, got, test_case.want)
			}
			if strings.ContainsRune(got, '\t') {
				t.Fatalf("expandTabs(%q) left a raw tab: %q", test_case.text, got)
			}
			if visibleWidth(got) != visibleWidth(test_case.text) {
				t.Fatalf("expandTabs(%q) changed its column count",
					test_case.text)
			}
		})
	}
}

// TestFitVisibleExpandsTabs guards the invariant that no row reaching the
// terminal carries a raw tab: a terminal expands a tab against screen-absolute
// stops of its own, so a row wider than computed autowraps and leaves stale
// cells behind. fitVisible is what every rendered row passes through.
func TestFitVisibleExpandsTabs(t *testing.T) {
	for _, sample := range []string{
		"\treturn\t1",
		"ab\tc\t💎\td",
		"\x1b[38;2;1;2;3m\tindented\x1b[0m",
		strings.Repeat("\t", 5) + "deep",
	} {
		for _, width := range []int{5, 13, 40} {
			fitted := fitVisible(sample, width)
			if strings.ContainsRune(fitted, '\t') {
				t.Fatalf("fitVisible(%q, %d) kept a raw tab: %q",
					sample, width, fitted)
			}
			if got := terminalColumns(fitted); got != width {
				t.Fatalf("fitVisible(%q, %d) is %d columns: %q",
					sample, width, got, fitted)
			}
		}
	}
}

// tabbed_thinking is thinking text shaped like a model quoting code: fenced
// tab-indented lines plus a long prose run, so both the wrapPlain fast path
// (short lines keep their tabs) and the wrapping path are exercised.
var tabbed_thinking = "Reading the file:\n```\nfunc foo() {\n\treturn\t1\n}\n```\n" +
	strings.Repeat("word ", 40) + "\tfinal\tline\twith\ttabs"

// TestThinkingTabsRenderWithoutRawTabs is the regression that would have caught
// the tabs-above-the-animation-line bug: a thinking block containing code with
// tabs used to emit raw tab bytes inside a background-filled box row.
func TestThinkingTabsRenderWithoutRawTabs(t *testing.T) {
	for _, width := range frame_widths {
		eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
		app := NewApp(eng, "#78a9ff")
		app.SetSize(width, 30)
		inner := max(8, width-2*chat_margin_cols)
		snap := engine.StateSnapshot{
			Streaming:    true,
			LiveThinking: tabbed_thinking,
			Session: engine.Session{Entries: []engine.Entry{{
				Kind: engine.EntryAssistant, Thinking: tabbed_thinking,
				Content: "```go\n\tif x {\n\t\ty()\n\t}\n```\n",
			}}},
		}
		for idx, row := range app.renderTranscriptLines(snap, inner) {
			if strings.ContainsRune(row, '\t') {
				t.Fatalf("width %d row %d has a raw tab: %q", width, idx, row)
			}
			if got := terminalColumns(row); got > inner {
				t.Fatalf("width %d row %d is %d columns (max %d): %q",
					width, idx, got, inner, row)
			}
		}
		screen, _ := app.RenderFrame()
		for idx, row := range strings.Split(screen, "\r\n") {
			if strings.ContainsRune(row, '\t') {
				t.Fatalf("width %d frame row %d has a raw tab: %q",
					width, idx, row)
			}
			if got := terminalColumns(row); got != width {
				t.Fatalf("width %d frame row %d is %d columns, want %d: %q",
					width, idx, got, width, row)
			}
		}
	}
}
