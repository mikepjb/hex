package tui

import (
	"strings"
	"testing"
)

func TestDiffPreviewIsBounded(t *testing.T) {
	palette := PaletteFor("#78a9ff")
	diff := "--- a/x.go\n+++ b/x.go\n@@ -1,20 +1,20 @@\n" +
		strings.Repeat(" context\n-removed\n+added\n", 10)
	full := RenderDiffLines(diff, 80, palette)
	if len(full) < 20 {
		t.Fatalf("expected a long diff, got %d rows", len(full))
	}
	for _, max_rows := range []int{1, 4, 16} {
		head := RenderDiffPreview(diff, 80, palette, max_rows, false)
		if len(head) > max_rows {
			t.Fatalf("head preview of %d rows produced %d", max_rows, len(head))
		}
		tail := RenderDiffPreview(diff, 80, palette, max_rows, true)
		if len(tail) > max_rows {
			t.Fatalf("tail preview of %d rows produced %d", max_rows, len(tail))
		}
		if max_rows >= 4 && len(head) != max_rows {
			t.Fatalf("head preview of %d rows only filled %d", max_rows, len(head))
		}
		if max_rows >= 4 && len(tail) != max_rows {
			t.Fatalf("tail preview of %d rows only filled %d", max_rows, len(tail))
		}
	}
}

func TestDiffPreviewMatchesTheSliceOfAFullRender(t *testing.T) {
	palette := PaletteFor("#78a9ff")
	diff := "--- a/x.go\n+++ b/x.go\n@@ -1,3 +1,3 @@\n context\n-old\n+new\n" +
		"@@ -20,3 +20,3 @@\n more\n-gone\n+here\n"
	full := RenderDiffLines(diff, 80, palette)
	for _, limit := range []int{1, 2, 5, len(full), len(full) + 3} {
		want := full[:min(len(full), limit)]
		for _, tail := range []bool{false, true} {
			got := RenderDiffPreview(diff, 80, palette, limit, tail)
			if limit < len(full) && tail {
				continue
			}
			if !equalLines(got, want) {
				t.Fatalf("limit=%d tail=%v:\n got %q\nwant %q", limit, tail, got, want)
			}
		}
	}
}

func TestDiffPreviewKeepsTheCellColours(t *testing.T) {
	palette := PaletteFor("#78a9ff")
	diff := "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old := 1\n+new := \"hello\""
	joined := strings.Join(RenderDiffPreview(diff, 70, palette, 4, false), "\n")
	if !strings.Contains(joined, bgSeq(palette.DiffAddBg)) ||
		!strings.Contains(joined, bgSeq(palette.DiffRemoveBg)) {
		t.Fatal("preview dropped the diff background tints")
	}
	tokens := strings.Split(joined, "\x1b[38;2;")
	if len(tokens) < 4 {
		t.Fatalf("expected per-token colours in the highlighted preview, got %q", joined)
	}
}

func TestPickDiffLexerCachesAndKeepsTheLanguage(t *testing.T) {
	diff := "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-x\n+y"
	first := pickDiffLexer(diff)
	if first == nil || first.Config().Name != "Go" {
		t.Fatalf("expected the Go lexer, got %v", first)
	}
	if second := pickDiffLexer(diff); second != first {
		t.Fatal("expected the cached lexer instance to be reused")
	}
	if plain := pickDiffLexer("--- a/blob\n+++ b/blob\n@@ -1 +1 @@\n-x\n+y"); plain == nil {
		t.Fatal("expected a fallback lexer for a file no lexer claims")
	}
	nested := "--- a/internal/verify/adapter.go\n+++ b/pkg/x/x.go\n+x"
	if got := diffPathBase(nested); got != "x.go" {
		t.Fatalf("expected the basename, got %q", got)
	}
	if got := diffPathBase("+++ /dev/null\n+x"); got != "" {
		t.Fatalf("expected no path for the null device, got %q", got)
	}
}

func equalLines(got []string, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}
