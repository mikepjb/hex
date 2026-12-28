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

// markdown_cache_max bounds the completed-block map. Streaming never lands in
// it, so the eviction it triggers only touches finished blocks.
const markdown_cache_max int = 512

// MarkdownRenderer caches rendered lines per completed block and keeps the
// block being streamed in a slot of its own.
//
// The split matters because the streaming block is a new string on every
// token: keyed into the same map it could never hit, and once the map filled
// its eviction dropped every completed block's render. Keeping the live block
// out of the map means a long session keeps its completed renders and the live
// block still gets the one render it actually repeats - the same text at the
// same width, on a frame that redrew for some other reason.
type MarkdownRenderer struct {
	palette  Palette
	cache    map[markdownCacheKey][]string
	live     liveBlock
	live_set bool
	style    *chroma.Style
	// code_rows memoises one highlighted code-fence row, and code_lexers the
	// lexer each fence language resolves to. Both are keyed on the fence
	// language, which is what makes a streaming code block cheap: a token only
	// changes the last line, so the rows above it are reused instead of being
	// re-tokenised by chroma every frame.
	code_rows   map[codeRowKey]string
	code_lexers map[string]chroma.Lexer
	// table_frame is the table's styled punctuation, built once, and row_cache
	// holds resolved table rows keyed on their cell texts.
	table_frame tableFrame
	row_cache   map[rowKey][]styledCell
	// prose_cache holds rendered prose lines keyed on their raw text and width.
	prose_cache map[proseKey][]string
}

// codeRowKey names one highlighted code-fence row: the fence language, the
// code after tab expansion and truncation, and the block width the row is
// padded to. Width is part of the key because the pad and the truncation both
// come from it.
type codeRowKey struct {
	lang  string
	code  string
	width int
}

// code_rows_max bounds the per-line memo. A streamed code block grows one key
// per token, so without a cap a long reply would keep every intermediate
// spelling of its last line forever.
const code_rows_max int = 256

// liveBlock is the streaming slot's key and rows.
type liveBlock struct {
	key  markdownCacheKey
	rows []string
}

func NewMarkdownRenderer(palette Palette) *MarkdownRenderer {
	style := styles.Get("monokai")
	if style == nil {
		style = styles.Fallback
	}
	return &MarkdownRenderer{
		palette:     palette,
		cache:       make(map[markdownCacheKey][]string),
		style:       style,
		code_rows:   make(map[codeRowKey]string),
		code_lexers: make(map[string]chroma.Lexer),
		table_frame: newTableFrame(palette),
		row_cache:   make(map[rowKey][]styledCell),
		prose_cache: make(map[proseKey][]string),
	}
}

// Render draws a finished markdown block, served from the completed-block map
// when it has been seen before at this width.
func (renderer *MarkdownRenderer) Render(text string, width int) []string {
	width = max(8, width)
	key := markdownCacheKey{text: text, width: width}
	if cached, ok := renderer.cache[key]; ok {
		return slices.Clone(cached)
	}
	lines := renderer.renderUncached(text, width)
	renderer.evictIfFull()
	renderer.cache[key] = lines
	return slices.Clone(lines)
}

// RenderLive draws the block currently streaming. It keeps one slot of its own
// so a token never evicts a completed block, and still hits when a frame
// redraws without the text changing.
func (renderer *MarkdownRenderer) RenderLive(text string, width int) []string {
	width = max(8, width)
	key := markdownCacheKey{text: text, width: width}
	if renderer.live_set && renderer.live.key == key {
		return slices.Clone(renderer.live.rows)
	}
	lines := renderer.renderUncached(text, width)
	renderer.live = liveBlock{key: key, rows: lines}
	renderer.live_set = true
	return slices.Clone(lines)
}

// evictIfFull makes room for one more completed block. The whole map used to
// be cleared, which threw away every block a long transcript was still
// displaying; dropping a slice of it keeps the table while bounding memory.
func (renderer *MarkdownRenderer) evictIfFull() {
	if len(renderer.cache) < markdown_cache_max {
		return
	}
	drop := markdown_cache_max / 4
	for key := range renderer.cache {
		delete(renderer.cache, key)
		drop--
		if drop == 0 {
			return
		}
	}
}

func (renderer *MarkdownRenderer) renderUncached(text string, width int) []string {
	raw_lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	output := make([]string, 0, len(raw_lines))
	in_fence := false
	lang := ""
	var fence_lexer chroma.Lexer

	for index := 0; index < len(raw_lines); index++ {
		raw := raw_lines[index]
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") {
			if !in_fence {
				lang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				fence_lexer = renderer.fenceLexer(lang)
				in_fence = true
			} else {
				in_fence = false
				fence_lexer = nil
				lang = ""
			}
			continue
		}
		if in_fence {
			output = append(output, renderer.codeRow(lang, fence_lexer, raw, width))
			continue
		}
		// A pipe table is a block, not a line: the header, the delimiter and
		// the body rows have to be laid out against one another to be drawn.
		if table, next, ok := parseTable(raw_lines, index); ok {
			output = append(output, renderer.renderTable(table, width)...)
			index = next - 1
			continue
		}
		output = append(output, renderer.proseRow(raw, width)...)
	}
	return output
}

// proseKey names one rendered prose line: its raw text and the width it wraps
// to. Paragraphs are wrapped and inline-styled per line, so a streamed reply
// re-does all of its prose on every token even though only the last line
// changed - 3648 line visits against 68 distinct lines over a streamed 8-block
// reply.
type proseKey struct {
	raw   string
	width int
}

// prose_cache_max bounds the prose-line memo. A streamed paragraph adds one key
// per token while its last line is still arriving.
const prose_cache_max int = 512

// proseRow renders one prose line, served from the prose memo when this text
// has been drawn at this width before.
//
// This is the prose counterpart of codeRow: the block cache is keyed on the
// whole text, so a streamed token re-rendered every paragraph of the reply.
// wrapPlain is the cost - 5.8 us for a long line, most of it hardWrapWord
// measuring each word's width twice.
//
// The returned slice is shared with the memo and must be treated as read-only;
// renderUncached appends it into its own slice without writing to it.
func (renderer *MarkdownRenderer) proseRow(raw string, width int) []string {
	key := proseKey{raw: raw, width: width}
	if cached, ok := renderer.prose_cache[key]; ok {
		return cached
	}
	lines := renderer.renderProseLine(raw, width)
	if len(renderer.prose_cache) >= prose_cache_max {
		clear(renderer.prose_cache)
	}
	renderer.prose_cache[key] = lines
	return lines
}

// fenceLexer resolves a fence language to a coalesced lexer. lexers.Get falls
// back to a full registry glob match when the name is not an exact alias, so
// the result is cached: a streaming fence resolves the same language once per
// token otherwise.
func (renderer *MarkdownRenderer) fenceLexer(lang string) chroma.Lexer {
	if cached, ok := renderer.code_lexers[lang]; ok {
		return cached
	}
	lexer := lexers.Get(lang)
	if lexer == nil {
		lexer = lexers.Fallback
	}
	coalesced := chroma.Coalesce(lexer)
	renderer.code_lexers[lang] = coalesced
	return coalesced
}

// codeRow renders one row of a fenced code block, served from the per-line
// memo when this language, code and width have been drawn before.
//
// This is what makes a streaming code block cheap. The live block's key is its
// whole text, so every token misses the block cache and re-renders the fence;
// but a token only ever appends to the last line, so every row above it is the
// same code and reuses its highlighted line. Tokenising one line is what costs
// - walking the iterator was ~214 us against ~13 us to start it, because each
// token re-runs the lexer's regex state machine - so skipping the unchanged
// rows is where the win is.
func (renderer *MarkdownRenderer) codeRow(
	lang string,
	lexer chroma.Lexer,
	raw string,
	width int,
) string {
	code := truncatePlain(strings.ReplaceAll(raw, "\t", "    "), max(1, width-2))
	key := codeRowKey{lang: lang, code: code, width: width}
	if cached, ok := renderer.code_rows[key]; ok {
		return cached
	}
	highlighted := highlightCode(
		lexer,
		renderer.style,
		code,
		&renderer.palette.Surface,
		renderer.palette.Text,
	)
	pad := max(0, width-2-visibleWidth(code))
	line := " " + highlighted +
		fgBgText(renderer.palette.Text, renderer.palette.Surface, strings.Repeat(" ", pad))
	if len(renderer.code_rows) >= code_rows_max {
		clear(renderer.code_rows)
	}
	renderer.code_rows[key] = line
	return line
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
