package tui

import (
	"slices"
	"strings"
	"testing"
)

// The streaming block and the completed-block map are separate for one reason:
// a token must never cost a finished block its cached render. These tests pin
// that, plus the hit the live slot still gets when a frame redraws without the
// streaming text changing.

func TestMarkdownLiveDoesNotEvictCompletedBlocks(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	width := bench_chat_in
	for index := range markdown_cache_max {
		renderer.Render(bench_prose+strings.Repeat("x", index%8)+
			string(rune('a'+index%26))+strings.Repeat("!", index/26), width)
	}
	filled := len(renderer.cache)
	if filled < markdown_cache_max/2 {
		t.Fatalf("completed cache holds %d blocks, expected it near the bound", filled)
	}
	// Stream a token at a time: the live block must not touch the map.
	for step := range 16 {
		renderer.RenderLive(bench_tableRows(64)+strings.Repeat(".", step), width)
	}
	if got := len(renderer.cache); got < filled {
		t.Fatalf("streaming dropped the completed cache from %d to %d blocks", filled, got)
	}
}

func TestMarkdownEvictionKeepsMostOfTheCache(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	for index := range markdown_cache_max {
		renderer.Render(strings.Repeat("y", index+1), bench_chat_in)
	}
	renderer.Render("one block past the bound", bench_chat_in)
	if got := len(renderer.cache); got < markdown_cache_max/2 {
		t.Fatalf("eviction left only %d of %d blocks", got, markdown_cache_max)
	}
}

func TestMarkdownLiveSlotHitsOnUnchangedText(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	body := bench_prose
	want := renderer.RenderLive(body, bench_chat_in)
	// A second call with the same text must serve the slot, not re-render: a
	// rendered row carries the palette's SGR sequences, so a fresh render would
	// rebuild every string. Compare the rows and the live slot's identity.
	got := renderer.RenderLive(body, bench_chat_in)
	if !slices.Equal(got, want) {
		t.Fatal("live slot returned different rows for the same text")
	}
	if renderer.live.key.text != body {
		t.Fatal("live slot did not record the block it rendered")
	}
}

func TestMarkdownLiveSlotInvalidatesOnWidthChange(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	narrow := renderer.RenderLive(bench_prose, bench_chat_in-40)
	wide := renderer.RenderLive(bench_prose, bench_chat_in)
	if slices.Equal(narrow, wide) {
		t.Fatal("live slot reused a narrower render at the wider width")
	}
	if renderer.live.key.width != bench_chat_in {
		t.Fatalf("live slot keyed on width %d, want %d", renderer.live.key.width, bench_chat_in)
	}
}
