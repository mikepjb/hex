package tui

import (
	"slices"
	"strings"
	"testing"
)

// streamedProse replays a reply the way tokens arrive: a line at a time, then a
// partial line growing by a character.
func streamedProse(base string) []string {
	lines := strings.Split(base, "\n")
	out := make([]string, 0, len(lines)*4)
	for count := 1; count <= len(lines); count++ {
		text := strings.Join(lines[:count], "\n")
		for partial := 0; partial <= 8; partial += 2 {
			out = append(out, text+strings.Repeat("w", partial))
		}
	}
	return out
}

// TestProseCacheMatchesUncachedRender is the load-bearing one: every
// intermediate state of a streamed reply must draw exactly what a cold render of
// the same text draws. A key missing the width, or the raw text before the
// heading/bullet rewrite, would show up here as a stale row.
func TestProseCacheMatchesUncachedRender(t *testing.T) {
	blocks := []string{
		bench_prose,
		strings.Repeat(bench_prose+"\n\n", 3),
		"# heading\n\n- bullet one\n- bullet two with `code`\n\n**bold** text",
		"---\n\nplain line",
		bench_prose + "\n\n" + bench_code,
	}
	for _, block := range blocks {
		for _, width := range []int{bench_chat_in, 48} {
			streaming := NewMarkdownRenderer(PaletteFor("#78a9ff"))
			cold := NewMarkdownRenderer(PaletteFor("#78a9ff"))
			for _, text := range streamedProse(block) {
				got := streaming.RenderLive(text, width)
				want := cold.renderUncached(text, width)
				if !slices.Equal(got, want) {
					t.Fatalf("streamed render differs from a cold one at width %d\n"+
						"text: %q\n got: %q\nwant: %q", width, text, got, want)
				}
			}
		}
	}
}

// TestProseCacheSeparatesWidths covers the width half of the key: the same
// paragraph wraps differently at two widths, so a wide row must never be served
// for a narrow one.
func TestProseCacheSeparatesWidths(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	wide := renderer.RenderLive(bench_prose, bench_chat_in)
	narrow := renderer.RenderLive(bench_prose, 48)
	if slices.Equal(wide, narrow) {
		t.Fatal("the same paragraph wrapped identically at two widths")
	}
	cold := NewMarkdownRenderer(PaletteFor("#78a9ff")).renderUncached(bench_prose, 48)
	if !slices.Equal(narrow, cold) {
		t.Fatalf("narrow render served a wide row\n got: %q\nwant: %q", narrow, cold)
	}
}

// TestProseCacheStaysBounded covers the cap: a streamed line adds one key per
// token, and a cleared memo must still draw what it dropped.
func TestProseCacheStaysBounded(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	for step := range prose_cache_max * 2 {
		renderer.RenderLive("line "+strings.Repeat("z", step%64), bench_chat_in)
		if len(renderer.prose_cache) > prose_cache_max {
			t.Fatalf("prose memo grew to %d entries past its bound of %d",
				len(renderer.prose_cache), prose_cache_max)
		}
	}
	got := renderer.RenderLive("after the clear", bench_chat_in)
	cold := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	want := cold.renderUncached("after the clear", bench_chat_in)
	if !slices.Equal(got, want) {
		t.Fatalf("render after a memo clear differs\n got: %q\nwant: %q", got, want)
	}
}
