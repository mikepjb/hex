package tui

import (
	"strings"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
)

// RenderDiffLines renders a unified diff for the transcript. The file header
// rows (--- / +++) are consumed to pick the language but not drawn: the tool
// summary already names the file, so the header was two lines of noise. Each
// hunk after the first is preceded by a blank row so a multi-hunk diff does not
// read as one undifferentiated block.
func RenderDiffLines(diff_text string, width int, palette Palette) []string {
	available := max(8, width)
	code_width := max(1, available-1)
	lexer := pickDiffLexer(diff_text)
	style := styles.Get("monokai")
	if style == nil {
		style = styles.Fallback
	}

	raw_lines := strings.Split(strings.TrimRight(diff_text, "\n"), "\n")
	output := make([]string, 0, len(raw_lines))
	hunks := 0
	for _, raw := range raw_lines {
		switch {
		case strings.HasPrefix(raw, "+++"), strings.HasPrefix(raw, "---"):
			continue
		case strings.HasPrefix(raw, "@@"):
			if hunks > 0 {
				output = append(output, "")
			}
			hunks++
			output = append(output, fgText(palette.AccentDim, truncatePlain(raw, available)))
		case len(raw) > 0 && raw[0] == '+':
			line := renderDiffCodeLine(
				"+",
				raw[1:],
				code_width,
				available,
				palette.DiffAdd,
				&palette.DiffAddBg,
				lexer,
				style,
				palette.Text,
			)
			output = append(output, line)
		case len(raw) > 0 && raw[0] == '-':
			line := renderDiffCodeLine(
				"-",
				raw[1:],
				code_width,
				available,
				palette.DiffRemove,
				&palette.DiffRemoveBg,
				lexer,
				style,
				palette.Text,
			)
			output = append(output, line)
		case len(raw) > 0 && raw[0] == ' ':
			line := renderDiffCodeLine(
				" ",
				raw[1:],
				code_width,
				available,
				palette.Dim,
				nil,
				lexer,
				style,
				palette.Text,
			)
			output = append(output, line)
		default:
			output = append(output, fgText(palette.Muted, truncatePlain(raw, available)))
		}
	}
	return output
}

func renderDiffCodeLine(
	symbol string,
	raw_code string,
	code_width int,
	available int,
	symbol_fg rgbColor,
	bg *rgbColor,
	lexer chroma.Lexer,
	style *chroma.Style,
	fallback_fg rgbColor,
) string {
	cleaned := strings.ReplaceAll(raw_code, "\t", "    ")
	code := truncatePlain(cleaned, code_width)
	highlighted := highlightCode(lexer, style, code, bg, fallback_fg)

	var builder strings.Builder
	if bg != nil {
		builder.WriteString(bgSeq(*bg))
		builder.WriteString(fgSeq(symbol_fg))
		builder.WriteString(symbol)
		builder.WriteString(highlighted)
		pad := available - visibleWidth(symbol) - visibleWidth(code)
		if pad > 0 {
			builder.WriteString(bgSeq(*bg))
			builder.WriteString(strings.Repeat(" ", pad))
		}
		builder.WriteString(ansi_reset)
		return builder.String()
	}
	builder.WriteString(fgText(symbol_fg, symbol))
	builder.WriteString(highlighted)
	return fitVisible(builder.String(), available)
}

func highlightCode(
	lexer chroma.Lexer,
	style *chroma.Style,
	code string,
	bg *rgbColor,
	fallback_fg rgbColor,
) string {
	iterator, err := lexer.Tokenise(nil, code)
	if err != nil {
		if bg != nil {
			return fgBgText(fallback_fg, *bg, code)
		}
		return fgText(fallback_fg, code)
	}
	var builder strings.Builder
	if bg != nil {
		for token := iterator(); token != chroma.EOF; token = iterator() {
			value := strings.TrimSuffix(token.Value, "\n")
			if value == "" {
				continue
			}
			builder.WriteString(fgBgText(tokenColor(style, token.Type, fallback_fg), *bg, value))
		}
		return builder.String()
	}
	for token := iterator(); token != chroma.EOF; token = iterator() {
		value := strings.TrimSuffix(token.Value, "\n")
		if value == "" {
			continue
		}
		builder.WriteString(fgText(tokenColor(style, token.Type, fallback_fg), value))
	}
	return builder.String()
}

func tokenColor(style *chroma.Style, token_type chroma.TokenType, fallback rgbColor) rgbColor {
	entry := style.Get(token_type)
	if entry.Colour.IsSet() {
		return rgbColor{
			r: entry.Colour.Red(),
			g: entry.Colour.Green(),
			b: entry.Colour.Blue(),
		}
	}
	return fallback
}

func pickDiffLexer(diff_text string) chroma.Lexer {
	path := ""
	for _, raw := range strings.Split(diff_text, "\n") {
		if strings.HasPrefix(raw, "+++ ") {
			candidate := strings.TrimSpace(strings.TrimPrefix(raw[4:], "b/"))
			if candidate != "" && candidate != "/dev/null" {
				path = candidate
				break
			}
		}
	}
	var lexer chroma.Lexer
	if path != "" {
		lexer = lexers.Match(path)
	}
	if lexer == nil {
		lexer = lexers.Fallback
	}
	return chroma.Coalesce(lexer)
}
