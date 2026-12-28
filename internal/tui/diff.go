package tui

import (
	"path/filepath"
	"strings"
	"sync"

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
	config := newDiffRenderConfig(diff_text, width, palette)
	rows := classifyDiffRows(strings.Split(strings.TrimRight(diff_text, "\n"), "\n"))
	output := make([]string, 0, len(rows))
	hunks := 0
	for _, row := range rows {
		output = config.renderRow(output, row, &hunks)
	}
	return output
}

// RenderDiffPreview renders only the rows a collapsed transcript row shows.
// The transcript keeps a handful of rows of every diff on screen, so rendering
// the whole diff and slicing it afterwards spent nearly all of a frame's time
// on rows nobody sees: on a 704-entry session, 91% of the 2969 rendered diff
// rows were discarded and the render was 87% of the frame.
//
// `tail` selects which end survives the cut. A collapsed row keeps the diff's
// opening rows, so the first lines the agent wrote are what its summary shows.
// A running tool keeps the tail: it is the output most recently written.
func RenderDiffPreview(
	diff_text string,
	width int,
	palette Palette,
	max_rows int,
	tail bool,
) []string {
	if max_rows <= 0 {
		return nil
	}
	config := newDiffRenderConfig(diff_text, width, palette)
	rows := classifyDiffRows(strings.Split(strings.TrimRight(diff_text, "\n"), "\n"))
	if tail {
		rows = rows[max(0, len(rows)-max_rows):]
	}
	output := make([]string, 0, min(len(rows)+1, max_rows))
	hunks := 0
	for _, row := range rows {
		if len(output) >= max_rows {
			break
		}
		output = config.renderRow(output, row, &hunks)
	}
	// A hunk draws its separator blank and the hunk row together, so the last
	// row can step one past the budget. Cutting it here is what makes a
	// preview identical to the same number of rows sliced off a full render.
	if len(output) > max_rows {
		output = output[:max_rows]
	}
	return output
}

// diffRow is one classified diff line: what kind it is and, for the kinds that
// carry code, the text to highlight without its leading marker.
type diffRow struct {
	kind diffRowKind
	text string
}

type diffRowKind uint8

const (
	diffRowContext diffRowKind = iota
	diffRowAdded
	diffRowRemoved
	diffRowHunk
	diffRowOther
)

// classifyDiffRows is the single classifier for diff lines. Full renders,
// head previews and tail previews all consume its output, so the row rules
// (which markers count as what, and that the file headers never draw) live in
// exactly one place. The file header rows are consumed to pick the language but
// not drawn: the tool summary already names the file, so the header was two
// lines of noise.
func classifyDiffRows(raw_lines []string) []diffRow {
	rows := make([]diffRow, 0, len(raw_lines))
	for _, raw := range raw_lines {
		switch {
		case strings.HasPrefix(raw, "+++"), strings.HasPrefix(raw, "---"):
		case strings.HasPrefix(raw, "@@"):
			rows = append(rows, diffRow{kind: diffRowHunk, text: raw})
		case len(raw) > 0 && raw[0] == '+':
			rows = append(rows, diffRow{kind: diffRowAdded, text: raw[1:]})
		case len(raw) > 0 && raw[0] == '-':
			rows = append(rows, diffRow{kind: diffRowRemoved, text: raw[1:]})
		case len(raw) > 0 && raw[0] == ' ':
			rows = append(rows, diffRow{kind: diffRowContext, text: raw[1:]})
		default:
			rows = append(rows, diffRow{kind: diffRowOther, text: raw})
		}
	}
	return rows
}

// diffRenderConfig is the per-call render state: the width budget, the palette
// and the lexer and style every row of one diff shares.
type diffRenderConfig struct {
	available  int
	code_width int
	lexer      chroma.Lexer
	style      *chroma.Style
	palette    Palette
}

func newDiffRenderConfig(diff_text string, width int, palette Palette) diffRenderConfig {
	style := styles.Get("monokai")
	if style == nil {
		style = styles.Fallback
	}
	return diffRenderConfig{
		available:  max(8, width),
		code_width: max(1, max(8, width)-1),
		lexer:      pickDiffLexer(diff_text),
		style:      style,
		palette:    palette,
	}
}

// renderRow draws one classified diff row into output. Each hunk after the
// first is preceded by a blank row so a multi-hunk diff does not read as one
// undifferentiated block; hunks counts the drawn hunk rows for that rule.
func (config diffRenderConfig) renderRow(
	output []string,
	row diffRow,
	hunks *int,
) []string {
	switch row.kind {
	case diffRowHunk:
		if *hunks > 0 {
			output = append(output, "")
		}
		*hunks++
		text := truncatePlain(row.text, config.available)
		return append(output, fgText(config.palette.AccentDim, text))
	case diffRowAdded:
		background := &config.palette.DiffAddBg
		return append(output, renderDiffCodeLine(
			"+", row.text, config.code_width, config.available,
			config.palette.DiffAdd, background,
			config.lexer, config.style, config.palette.Text,
		))
	case diffRowRemoved:
		background := &config.palette.DiffRemoveBg
		return append(output, renderDiffCodeLine(
			"-", row.text, config.code_width, config.available,
			config.palette.DiffRemove, background,
			config.lexer, config.style, config.palette.Text,
		))
	case diffRowContext:
		return append(output, renderDiffCodeLine(
			" ", row.text, config.code_width, config.available,
			config.palette.Dim, nil,
			config.lexer, config.style, config.palette.Text,
		))
	default:
		text := truncatePlain(row.text, config.available)
		return append(output, fgText(config.palette.Muted, text))
	}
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

var (
	diff_lexer_mu    sync.RWMutex
	diff_lexer_cache = map[string]chroma.Lexer{}
)

// pickDiffLexer returns the lexer for the diff's target file. chroma's Match
// walks every registered lexer's filename globs on each call, which measures
// at ~2ms a call against the vendored registry, and a frame asks for one per
// diff-bearing entry. Matching by basename is all Match does anyway once it has
// taken filepath.Base, so the cache is keyed on that: a session edits the same
// handful of files over and over, and a miss costs what the uncached lookup
// always did.
//
// The cache is process-wide because chroma's registry is process-wide and a
// matched lexer carries compiled rules that are cheaper shared than rebuilt. A
// fallback result is cached too, so a file no lexer claims does not repeat the
// full scan on the next frame.
func pickDiffLexer(diff_text string) chroma.Lexer {
	base := diffPathBase(diff_text)
	if base == "" {
		return chroma.Coalesce(lexers.Fallback)
	}
	diff_lexer_mu.RLock()
	cached, ok := diff_lexer_cache[base]
	diff_lexer_mu.RUnlock()
	if ok {
		return cached
	}
	lexer := lexers.Match(base)
	if lexer == nil {
		lexer = lexers.Fallback
	}
	coalesced := chroma.Coalesce(lexer)
	diff_lexer_mu.Lock()
	diff_lexer_cache[base] = coalesced
	diff_lexer_mu.Unlock()
	return coalesced
}

// diffPathBase reads the target filename off a diff's `+++ b/<path>` row, which
// is the only place a diff names the language it is written in. It returns ""
// when there is no such row or the path is the null device.
func diffPathBase(diff_text string) string {
	for _, raw := range strings.Split(diff_text, "\n") {
		if !strings.HasPrefix(raw, "+++ ") {
			continue
		}
		candidate := strings.TrimSpace(strings.TrimPrefix(raw[4:], "b/"))
		if candidate == "" || candidate == "/dev/null" {
			continue
		}
		return filepath.Base(candidate)
	}
	return ""
}
