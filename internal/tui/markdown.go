package tui

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
)

type markdownCacheKey struct {
	text  string
	width int
}

// MarkdownRenderer caches rendered lines per completed block and renders
// streaming text incrementally by stable newline chunks to prevent TUI lag.
type MarkdownRenderer struct {
	palette Palette
	cache   map[markdownCacheKey][]string
	style   *chroma.Style
}

func NewMarkdownRenderer(palette Palette) *MarkdownRenderer {
	style := styles.Get("monokai")
	if style == nil {
		style = styles.Fallback
	}
	return &MarkdownRenderer{
		palette: palette,
		cache:   make(map[markdownCacheKey][]string),
		style:   style,
	}
}

func (renderer *MarkdownRenderer) Render(text string, width int) []string {
	width = max(8, width)
	key := markdownCacheKey{text: text, width: width}
	if cached, ok := renderer.cache[key]; ok {
		return slices.Clone(cached)
	}
	lines := renderer.renderUncached(text, width)
	// Bound cache size so long sessions never accumulate unbounded memory.
	if len(renderer.cache) >= 512 {
		clear(renderer.cache)
	}
	renderer.cache[key] = lines
	return slices.Clone(lines)
}

func (renderer *MarkdownRenderer) renderUncached(text string, width int) []string {
	raw_lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	output := make([]string, 0, len(raw_lines))
	in_fence := false
	var fence_lexer chroma.Lexer

	for index := 0; index < len(raw_lines); index++ {
		raw := raw_lines[index]
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			if !in_fence {
				lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				fence_lexer = lexers.Get(lang)
				if fence_lexer == nil {
					fence_lexer = lexers.Fallback
				}
				fence_lexer = chroma.Coalesce(fence_lexer)
				in_fence = true
			} else {
				in_fence = false
				fence_lexer = nil
			}
			continue
		}
		if in_fence {
			code := truncatePlain(strings.ReplaceAll(raw, "\t", "    "), max(1, width-2))
			highlighted := highlightCode(
				fence_lexer,
				renderer.style,
				code,
				&renderer.palette.Surface,
				renderer.palette.Text,
			)
			pad := max(0, width-2-visibleWidth(code))
			line := " " + highlighted +
				fgBgText(renderer.palette.Text, renderer.palette.Surface, strings.Repeat(" ", pad))
			output = append(output, line)
			continue
		}
		// A pipe table is a block, not a line: the header, the delimiter and
		// the body rows have to be laid out against one another to be drawn.
		if table, next, ok := parseTable(raw_lines, index); ok {
			output = append(output, renderer.renderTable(table, width)...)
			index = next - 1
			continue
		}
		output = append(output, renderer.renderProseLine(raw, width)...)
	}
	return output
}

func (renderer *MarkdownRenderer) renderProseLine(raw string, width int) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{""}
	}
	if strings.HasPrefix(trimmed, "#") {
		heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		wrapped := wrapPlain(heading, width)
		out := make([]string, len(wrapped))
		for idx, line := range wrapped {
			out[idx] = boldFgText(renderer.palette.AccentBright, line)
		}
		return out
	}
	if trimmed == "---" || trimmed == "***" {
		return []string{fgText(renderer.palette.Dim, strings.Repeat("─", min(width, 48)))}
	}
	prefix := ""
	body := raw
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
		prefix = fgText(renderer.palette.Accent, "• ")
		body = strings.TrimSpace(trimmed[2:])
	}
	wrap_width := max(8, width-visibleWidth(prefix))
	wrapped := wrapPlain(body, wrap_width)
	out := make([]string, len(wrapped))
	for idx, line := range wrapped {
		styled := renderer.styleInline(line)
		switch {
		case idx == 0:
			out[idx] = prefix + styled
		case prefix != "":
			out[idx] = "  " + styled
		default:
			out[idx] = styled
		}
	}
	return out
}

func (renderer *MarkdownRenderer) styleInline(line string) string {
	var builder strings.Builder
	index := 0
	for index < len(line) {
		if line[index] == '`' {
			end := strings.IndexByte(line[index+1:], '`')
			if end >= 0 {
				code := line[index+1 : index+1+end]
				styled_code := fgBgText(
					renderer.palette.AccentBright,
					renderer.palette.Surface,
					code,
				)
				builder.WriteString(styled_code)
				index += end + 2
				continue
			}
		}
		if strings.HasPrefix(line[index:], "**") {
			end := strings.Index(line[index+2:], "**")
			if end >= 0 {
				bold := line[index+2 : index+2+end]
				builder.WriteString(boldFgText(renderer.palette.Text, bold))
				index += end + 4
				continue
			}
		}
		next := index + 1
		for next < len(line) && line[next] != '`' && !strings.HasPrefix(line[next:], "**") {
			next++
		}
		builder.WriteString(fgText(renderer.palette.Text, line[index:next]))
		index = next
	}
	return builder.String()
}

// wrapPlain wraps text to width terminal columns, keeping words whole where a
// word fits on a row of its own and hard-breaking the ones that never fit.
// Width is measured in columns, not runes, so a row of wide glyphs can't
// overshoot the budget it was given. Tabs are expanded first so every row's
// padding is counted in spaces the terminal cannot re-interpret.
func wrapPlain(text string, width int) []string {
	text = expandTabs(text)
	if width <= 0 || visibleWidth(text) <= width {
		return []string{text}
	}
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	current := ""
	current_cols := 0
	for _, word := range words {
		for _, piece := range hardWrapWord(word, width) {
			piece_cols := visibleWidth(piece)
			switch {
			case current == "":
				current = piece
				current_cols = piece_cols
			case current_cols+1+piece_cols <= width:
				current += " " + piece
				current_cols += 1 + piece_cols
			default:
				lines = append(lines, current)
				current = piece
				current_cols = piece_cols
			}
		}
	}
	if current != "" {
		lines = append(lines, current)
	}
	return lines
}

// hardWrapWord splits a single whitespace-free word into row-sized pieces at
// terminal column boundaries. A word that fits is returned unchanged, and a
// glyph wider than the whole row is still emitted alone so callers progress.
func hardWrapWord(word string, width int) []string {
	if width <= 0 || visibleWidth(word) <= width {
		return []string{word}
	}
	var pieces []string
	start := 0
	cols := 0
	for index := 0; index < len(word); {
		r, size := utf8.DecodeRuneInString(word[index:])
		step := nextColumns(r, cols)
		if cols+step > width && index > start {
			pieces = append(pieces, word[start:index])
			start = index
			cols = 0
			continue
		}
		cols += step
		index += size
	}
	if start < len(word) {
		pieces = append(pieces, word[start:])
	}
	return pieces
}
