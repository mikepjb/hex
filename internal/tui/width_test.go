package tui

import (
	"strings"
	"testing"
)

func TestVisibleWidthMeasuresColumns(t *testing.T) {
	cases := []struct {
		name string
		text string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "hello", 5},
		{"wide gem", "a💎b", 4},
		{"fullwidth bar", "｜", 2},
		{"hourglass", "⏳", 2},
		{"check mark", "✅", 2},
		{"cjk", "思", 2},
		{"fullwidth plus", "＋", 2},
		{"narrow symbols", "✦↳…⚠", 4},
		{"combining acute", "e\u0301", 1},
		{"sgr wrapped wide", "\x1b[38;2;1;2;3m💎\x1b[0m", 2},
		{"sgr zero width", "\x1b[0m", 0},
		{"tab stop", "a\tb", 5},
		{"two wide glyphs", "💎⏳", 4},
		{"control rune zero width", "a\rb", 2},
		{"soft hyphen zero width", "a\u00ADb", 2},
		{"zwj zero width", "a\u200Db", 2},
	}
	for _, test_case := range cases {
		t.Run(test_case.name, func(t *testing.T) {
			if got := visibleWidth(test_case.text); got != test_case.want {
				t.Fatalf("visibleWidth(%q) = %d, want %d",
					test_case.text, got, test_case.want)
			}
		})
	}
}

func TestPadColumnsExactAndClamped(t *testing.T) {
	cases := []struct {
		name string
		text string
		cols int
	}{
		{"empty row", "", 10},
		{"ascii row", "abc", 10},
		{"wide glyph row", "💎 ok", 10},
		{"exact fit", "｜abc", 5},
		{"over budget clamps", "💎💎💎", 4},
		{"zero budget", "abc", 0},
		{"negative budget", "abc", -3},
	}
	for _, test_case := range cases {
		t.Run(test_case.name, func(t *testing.T) {
			padded := padColumns(test_case.text, test_case.cols)
			if got := visibleWidth(padded); got < test_case.cols && test_case.cols > 0 {
				t.Fatalf("padColumns(%q, %d) is %d columns wide: %q",
					test_case.text, test_case.cols, got, padded)
			}
			if test_case.cols > 0 && visibleWidth(test_case.text) <= test_case.cols {
				if visibleWidth(padded) != test_case.cols {
					t.Fatalf("padColumns(%q, %d) is %d columns wide, want %d",
						test_case.text, test_case.cols, visibleWidth(padded), test_case.cols)
				}
			}
		})
	}
}

func TestTruncatePlainClipsByColumns(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		max_cols int
		want     string
	}{
		{"zero budget", "💎", 0, ""},
		{"ascii fit", "hello", 5, "hello"},
		{"ascii clip", "hello world", 8, "hello w…"},
		{"newline flatten", "a\nb", 4, "a b"},
		{"wide fit exactly", "💎💎", 4, "💎💎"},
		{"wide straddles budget", "abc💎", 4, "abc…"},
		{"wide clipped mid run", "💎💎💎", 5, "💎💎…"},
		{"one column budget", "💎", 1, "…"},
		{"sgr stripped measurement", "\x1b[38;2;1;2;3m💎\x1b[0m", 4, "\x1b[38;2;1;2;3m💎\x1b[0m"},
	}
	for _, test_case := range cases {
		t.Run(test_case.name, func(t *testing.T) {
			got := truncatePlain(test_case.text, test_case.max_cols)
			if got != test_case.want {
				t.Fatalf("truncatePlain(%q, %d) = %q, want %q",
					test_case.text, test_case.max_cols, got, test_case.want)
			}
			if test_case.max_cols > 0 && visibleWidth(got) > test_case.max_cols {
				t.Fatalf("truncatePlain(%q, %d) overflows: %d columns",
					test_case.text, test_case.max_cols, visibleWidth(got))
			}
			// truncatePlainWidth is the same clip with the width carried out
			// instead of measured again. The table crop path uses it to avoid a
			// second walk of every overflowing cell, so the two must agree.
			got_width, cols := truncatePlainWidth(test_case.text, test_case.max_cols)
			if got_width != got || cols != visibleWidth(got) {
				t.Fatalf("truncatePlainWidth(%q, %d) = (%q, %d), want (%q, %d)",
					test_case.text, test_case.max_cols,
					got_width, cols, got, visibleWidth(got))
			}
		})
	}
}

func TestFitVisibleAlwaysExactWidth(t *testing.T) {
	samples := []string{
		"",
		"plain ascii",
		"💎 wide gem ⏳",
		"｜｜｜",
		"\x1b[38;2;1;2;3m💎 thinking\x1b[0m",
		"a\tb\twide💎 tail",
		strings.Repeat("💎", 30),
	}
	for _, sample := range samples {
		for _, width := range []int{1, 2, 3, 5, 8, 13, 40} {
			fitted := fitVisible(sample, width)
			if got := visibleWidth(fitted); got != width {
				t.Fatalf("fitVisible(%q, %d) is %d columns: %q",
					sample, width, got, fitted)
			}
		}
	}
}
