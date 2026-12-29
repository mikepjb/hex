package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v2"
)

// TestCodeStyleIsTheCarbonfoxPalette: the fenced-code and diff highlighters
// used to pull chroma's "monokai" style, whose yellow strings and pink
// operators belong to a different palette from the one the rest of the TUI is
// derived from. This pins the mapping for the token classes a code block is
// mostly made of, so a drift back to a stock style shows up here.
func TestCodeStyleIsTheCarbonfoxPalette(t *testing.T) {
	if got := code_style.Name; got != "carbonfox" {
		t.Fatalf("expected the carbonfox style, got %q", got)
	}
	cases := []struct {
		token chroma.TokenType
		want  string
	}{
		{chroma.Comment, code_comment_hex},
		{chroma.CommentSingle, code_comment_hex},
		{chroma.Keyword, code_keyword_hex},
		{chroma.KeywordNamespace, code_operator_hex},
		{chroma.NameFunction, code_function_hex},
		{chroma.NameVariable, code_variable_hex},
		{chroma.LiteralString, code_string_hex},
		{chroma.LiteralNumber, code_number_hex},
		{chroma.KeywordType, code_type_hex},
		{chroma.Text, code_text_hex},
	}
	for _, item := range cases {
		entry := code_style.Get(item.token)
		if !entry.Colour.IsSet() {
			t.Fatalf("%s has no colour in the code style", item.token)
		}
		got := strings.ToLower(entry.Colour.String())
		if got != item.want {
			t.Fatalf("%s is %s, want %s", item.token, got, item.want)
		}
	}
}

// TestHighlightedCodeUsesTheCodeStyle: the style has to reach the renderer, not
// just exist. A Go string literal and a comment must come out in the style's
// own colours rather than a flat fallback.
func TestHighlightedCodeUsesTheCodeStyle(t *testing.T) {
	renderer := NewMarkdownRenderer(PaletteFor("#78a9ff"))
	rows := renderer.Render("```go\n// note\ns := \"hello\"\n```", 60)
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, fgComponents(code_string_hex)) {
		t.Fatalf("expected the string literal in %s, got %q", code_string_hex, joined)
	}
	if !strings.Contains(joined, fgComponents(code_comment_hex)) {
		t.Fatalf("expected the comment in %s, got %q", code_comment_hex, joined)
	}
}

// fgComponents renders one hex colour as the foreground parameter run the
// colour builders emit. A code row paints its background too, so the run is
// `38;2;r;g;b;48;2;...` rather than a complete fgSeq, and matching the prefix
// is what a row can be searched for.
func fgComponents(hex string) string {
	color, ok := parseHexRGB(hex)
	if !ok {
		return ""
	}
	return fmt.Sprintf("38;2;%d;%d;%d;", color.r, color.g, color.b)
}
