package tui

import (
	"strings"
	"testing"

	"hex/internal/engine"
)

// TestModalOverlayKeepsTheTranscriptEitherSide: the overlay used to replace a
// row with left padding plus the box, so everything the modal did not cover was
// blanked. The box is now spliced over the row, so the text either side of it
// survives and nothing shifts.
func TestModalOverlayKeepsTheTranscriptEitherSide(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(80, 20)
	// The box covers columns 29..50 at this width; the left run ends before 29
	// and the right run starts at 51, so both are wholly outside it.
	under := fgText(app.palette.Text, "LEFTMARK"+strings.Repeat("x", 21)+
		strings.Repeat("y", 22)+"RIGHTMARK")
	screen := make([]string, 20)
	for index := range screen {
		screen[index] = fitVisible(under, 80)
	}
	box_lines := []string{fitVisible("┌"+strings.Repeat("─", 20)+"┐", 22)}
	composited := append([]string{}, screen...)
	spliceModalBox(composited, box_lines, 5, 29, 22, 80)

	row := composited[5]
	if visibleWidth(row) != 80 {
		t.Fatalf("composited row is %d columns, want 80", visibleWidth(row))
	}
	plain := StripANSI(row)
	if !strings.HasPrefix(plain, "LEFTMARK") {
		t.Fatalf("lost the row's left run: %q", plain)
	}
	if !strings.Contains(strings.TrimRight(plain, " "), "RIGHTMARK") {
		t.Fatalf("lost the row's right run: %q", plain)
	}
	if !strings.Contains(plain, "┌") {
		t.Fatalf("the box was not drawn over the row: %q", plain)
	}
	// Rows the box does not reach must come back untouched.
	if composited[4] != screen[4] || composited[6] != screen[6] {
		t.Fatal("a row outside the box was modified")
	}
}

// TestColumnsSliceKeepsWidthAndColour: the slice is spliced between two other
// runs, so it has to occupy exactly the columns asked for, drop a wide glyph it
// cannot fit, and still carry the styling it inherited from before the cut.
func TestColumnsSliceKeepsWidthAndColour(t *testing.T) {
	line := fitVisible(fgText(rgbColor{r: 1, g: 2, b: 3}, "abcde💎fghij"), 40)
	for _, span := range [][2]int{{0, 5}, {3, 9}, {5, 12}, {39, 40}} {
		got := columnsSlice(line, span[0], span[1])
		if width := visibleWidth(got); width != span[1]-span[0] {
			t.Fatalf("slice %v is %d columns, want %d (%q)",
				span, width, span[1]-span[0], got)
		}
	}
	// "abcde" is 5 columns, so the diamond occupies 5 and 6: a span ending at 6
	// cuts it in half.
	mid := columnsSlice(line, 2, 6)
	if !strings.Contains(mid, fgSeq(rgbColor{r: 1, g: 2, b: 3})) {
		t.Fatalf("the slice dropped the styling it inherited: %q", mid)
	}
	if strings.Contains(mid, "💎") {
		t.Fatalf("a wide glyph that straddles the span must be dropped whole: %q", mid)
	}
	if got := columnsSlice(line, 4, 4); got != "" {
		t.Fatalf("an empty span must produce nothing, got %q", got)
	}
}
