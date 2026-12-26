package tui

import "testing"

// TestSelectionIndexesByTerminalColumns drags across a row containing wide
// glyphs. Mouse columns are terminal columns, so selecting the columns "gem"
// occupies must return the gem and its neighbours, not the rune two places
// along the row.
func TestSelectionIndexesByTerminalColumns(t *testing.T) {
	lines := []string{"ab💎cd", "｜x"}
	cases := []struct {
		name      string
		start_col int
		start_row int
		end_col   int
		end_row   int
		want      string
	}{
		{"ascii span", 0, 0, 0, 0, "a"},
		{"select gem and left neighbour", 0, 0, 3, 0, "ab💎"},
		{"select gem and right neighbour", 2, 0, 4, 0, "💎c"},
		{"column inside gem clamps to its start", 3, 0, 3, 0, "💎"},
		{"whole row", 0, 0, 6, 0, "ab💎cd"},
		{"end column past row end clamps", 0, 0, 99, 0, "ab💎cd"},
		{"start in trailing ascii to past end", 5, 0, 99, 0, "d"},
		{"second row fullwidth", 0, 1, 2, 1, "｜x"},
		{"two rows", 2, 0, 1, 1, "💎cd\n｜"},
	}
	for _, test_case := range cases {
		t.Run(test_case.name, func(t *testing.T) {
			got := ExtractSelection(
				lines,
				test_case.start_col,
				test_case.start_row,
				test_case.end_col,
				test_case.end_row,
			)
			if got != test_case.want {
				t.Fatalf("ExtractSelection(%v) = %q, want %q",
					[]int{
						test_case.start_col,
						test_case.start_row,
						test_case.end_col,
						test_case.end_row,
					}, got, test_case.want)
			}
		})
	}
}
