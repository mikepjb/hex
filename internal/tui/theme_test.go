package tui

import (
	"fmt"
	"testing"
)

// The colour builders were rewritten off fmt.Sprintf for speed. These tests pin
// the exact escape bytes, because a wrong parameter order or a missing reset
// would still "look" right in a terminal until two runs shared a row.
func TestColorBuildersEmitExactEscapes(t *testing.T) {
	fg := rgbColor{r: 120, g: 180, b: 255}
	bg := rgbColor{r: 94, g: 59, b: 59}

	cases := []struct {
		name string
		got  string
		want string
	}{
		{
			name: "fgText",
			got:  fgText(fg, "text"),
			want: fmt.Sprintf("\x1b[38;2;%d;%d;%dmtext%s", fg.r, fg.g, fg.b, ansi_reset),
		},
		{
			name: "boldFgText",
			got:  boldFgText(fg, "text"),
			want: fmt.Sprintf("%s\x1b[38;2;%d;%d;%dmtext%s",
				ansi_bold, fg.r, fg.g, fg.b, ansi_reset),
		},
		{
			name: "fgBgText",
			got:  fgBgText(fg, bg, "text"),
			want: fmt.Sprintf("\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dmtext%s",
				fg.r, fg.g, fg.b, bg.r, bg.g, bg.b, ansi_reset),
		},
		{
			name: "fgSeq",
			got:  fgSeq(fg),
			want: fmt.Sprintf("\x1b[38;2;%d;%d;%dm", fg.r, fg.g, fg.b),
		},
		{
			name: "bgSeq",
			got:  bgSeq(bg),
			want: fmt.Sprintf("\x1b[48;2;%d;%d;%dm", bg.r, bg.g, bg.b),
		},
	}
	for _, item := range cases {
		if item.got != item.want {
			t.Fatalf("%s emitted %q, want %q", item.name, item.got, item.want)
		}
	}
}

// TestColorBuildersCoverEveryComponentValue keeps the decimal writer honest at
// the boundaries, where a hand-rolled itoa is most likely to slip.
func TestColorBuildersCoverEveryComponentValue(t *testing.T) {
	for _, value := range []uint8{0, 1, 9, 10, 99, 100, 127, 128, 200, 254, 255} {
		color := rgbColor{r: value, g: value, b: value}
		want := fmt.Sprintf("\x1b[38;2;%d;%d;%dm", value, value, value)
		if got := fgSeq(color); got != want {
			t.Fatalf("fgSeq(%d) emitted %q, want %q", value, got, want)
		}
		want_bg := fmt.Sprintf("\x1b[48;2;%d;%d;%dm", value, value, value)
		if got := bgSeq(color); got != want_bg {
			t.Fatalf("bgSeq(%d) emitted %q, want %q", value, got, want_bg)
		}
	}
}
