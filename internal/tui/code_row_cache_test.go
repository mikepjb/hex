package tui

import (
	"slices"
	"strings"
	"testing"
)

// The live block's cache key is its whole text, so every streamed token misses
// it and the fence is re-rendered. The per-line code memo is what makes that
// affordable: a token only changes the last line, so the rows above it are
// reused. These tests pin that the memo cannot change what is drawn.

// streamedFences replays a fence the way a reply arrives: a line at a time,
// then a partial line growing by a character.
func streamedFences(base string) []string {
	lines := strings.Split(base, "\n")
	out := make([]string, 0, len(lines)*5)
	for count := 1; count <= len(lines); count++ {
		text := strings.Join(lines[:count], "\n")
		for partial := 0; partial < 5; partial++ {
			out = append(out, text+strings.Repeat("x", partial))
		}
	}
	return out
}

// TestCodeRowMemoMatchesUncachedRender is the load-bearing one: every
// intermediate state of a streamed fence must draw exactly what a cold render
// of the same text draws. A memo key missing a field - the language, the width,
// or the row text - would show up here as a row that survived a change it
// should not have.
func TestCodeRowMemoMatchesUncachedRender(t *testing.T) {
	blocks := []string{
		bench_code,
		"```python\ndef f(x):\n    return x + 1\n```",
		"```\nplain text block\nsecond line\n```",
		"```go\n\tindented with a tab\n\ttwo\ttabs\n```",
		bench_prose + "\n\n" + bench_code,
	}
	for _, block := range blocks {
		for _, width := range []int{bench_chat_in, 48} {
			streaming := NewMarkdownRenderer(PaletteFor("#78a9ff"))
			cold := NewMarkdownRenderer(PaletteFor("#78a9ff"))
			for _, text := range streamedFences(block) {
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

// TestCodeRowMemoSeparatesLanguagesAndWidths covers the two key fields that do
// not come from the row text. The same code line under `go` and under `python`
// highlights differently, and the same line at two widths is padded and
// truncated differently; neither may be served the other's row.
func TestCodeRowMemoSeparatesLanguagesAndWidths(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	line := "func f() { return 1 }"
	go_block := "```go\n" + line + "\n```"
	py_block := "```python\n" + line + "\n```"

	go_wide := renderer.RenderLive(go_block, bench_chat_in)
	py_wide := renderer.RenderLive(py_block, bench_chat_in)
	if slices.Equal(go_wide, py_wide) {
		t.Fatal("the same code line highlighted identically under two languages")
	}

	go_narrow := renderer.RenderLive(go_block, 32)
	cold_narrow := NewMarkdownRenderer(PaletteFor("#78a9ff")).renderUncached(go_block, 32)
	if !slices.Equal(go_narrow, cold_narrow) {
		t.Fatalf("narrow re-render served a wide row\n got: %q\nwant: %q",
			go_narrow, cold_narrow)
	}
	if go_wide[0] == go_narrow[0] {
		t.Fatal("a width change did not re-pad the code row")
	}
}

// TestCodeRowMemoStaysBounded covers the cap: a streamed fence adds one key per
// token, so the memo must not grow without bound. It clears rather than evicts
// one by one, which is what keeps drawing correct - a cleared memo re-renders
// the row it dropped.
func TestCodeRowMemoStaysBounded(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	for step := range code_rows_max * 3 {
		renderer.RenderLive("```go\nline "+strings.Repeat("z", step%64)+"\n```", bench_chat_in)
		if len(renderer.code_rows) > code_rows_max {
			t.Fatalf("code row memo grew to %d entries past its bound of %d",
				len(renderer.code_rows), code_rows_max)
		}
	}
	// After the clears the memo must still draw the same as a cold render.
	block := "```go\nline zzz\n```"
	got := renderer.RenderLive(block, bench_chat_in)
	want := NewMarkdownRenderer(PaletteFor("#78a9ff")).renderUncached(block, bench_chat_in)
	if !slices.Equal(got, want) {
		t.Fatalf("render after a memo clear differs\n got: %q\nwant: %q", got, want)
	}
}
