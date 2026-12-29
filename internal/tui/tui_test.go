package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/verify"
)

func TestSparkAnimSmoothCrystalCycle(t *testing.T) {
	anim := NewSparkAnim(42, "#78a9ff")
	seen_center := map[rune]bool{}
	for step := range 36 {
		out := anim.Render(time.Duration(step) * 50 * time.Millisecond)
		if visibleWidth(out) < anim_width {
			t.Fatalf("frame %d rendered too narrow: %q", step, out)
		}
		glyph, _ := anim.cell(anim_center_col)
		seen_center[glyph] = true
		anim.Advance()
	}
	if !seen_center['✦'] || !seen_center['◆'] || !seen_center['◇'] {
		t.Fatalf("expected smooth crystal glyph progression, saw %+v", seen_center)
	}
}

func TestAppLayoutStabilityMultilineCursorAndModals(t *testing.T) {
	eng := engine.New(engine.Options{
		ProviderName: "openai",
		ModelName:    "luna",
		WorkDir:      t.TempDir(),
		ModelSwitcher: func(_ string, _ string) (provider.Client, error) {
			return &provider.FakeClient{}, nil
		},
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(120, 30)
	app.SetModalInfo(ModalInfo{
		ProfileName:  "work",
		Orchestrator: "google/gemini-neon",
		Subagent:     "openai/luna",
		Models: []ModelOption{
			{Provider: "google", Model: "gemini-neon"},
			{Provider: "openai", Model: "sol"},
		},
	})

	screen_a, frame_a := app.RenderFrame()
	screen_b, frame_b := app.RenderFrame()
	if len(strings.Split(screen_a, "\r\n")) != 30 || len(strings.Split(screen_b, "\r\n")) != 30 {
		t.Fatalf("expected 30 rendered rows")
	}
	if frame_a.Rects[0].Width != 120 || frame_b.Rects[0].Width != 120 {
		t.Fatalf("chat width drifted between frames: %+v vs %+v", frame_a.Rects, frame_b.Rects)
	}

	// Ctrl+J inserts a newline and expands composer height; cursor tracks row/col and focus.
	app.composer.InsertString("line1")
	app.HandleKey(KeyEvent{Name: "ctrl+j"})
	app.composer.InsertString("line2")
	_, frame_multi := app.RenderFrame()
	if app.composer.Value() != "line1\nline2" {
		t.Fatalf("expected multiline value, got %q", app.composer.Value())
	}
	row, col, visible := app.CursorPosition()
	if !visible || row <= 1 || col <= 3 {
		t.Fatalf("expected visible cursor in multiline composer, got row=%d col=%d vis=%v",
			row, col, visible)
	}
	app.HandleKey(KeyEvent{Name: "focus_out"})
	if _, _, vis_out := app.CursorPosition(); vis_out {
		t.Fatal("expected cursor hidden when unfocused")
	}
	app.HandleKey(KeyEvent{Name: "focus_in"})

	// Alt+M opens model modal; Down + Enter switches session model cleanly.
	app.HandleKey(KeyEvent{Name: "alt+m"})
	_, frame_modal := app.RenderFrame()
	if eng.Snapshot().ActiveModal != ModalModels {
		t.Fatalf("expected models modal open, got %q", eng.Snapshot().ActiveModal)
	}
	app.HandleKey(KeyEvent{Name: "down"})
	app.HandleKey(KeyEvent{Name: "enter"})
	if snap := eng.Snapshot(); snap.Session.Model != "sol" || snap.ActiveModal != "" {
		t.Fatalf("expected model switched to sol and modal closed, got %+v", snap)
	}
	if eng.Snapshot().Layout == nil || eng.Snapshot().Layout.Sequence != frame_modal.Sequence {
		t.Fatalf("engine snapshot missing latest layout frame: %+v (multi=%d)",
			eng.Snapshot().Layout, frame_multi.Sequence)
	}
}

func TestAppThinkingMarginToolSummaryDiffAndStatusStats(t *testing.T) {
	fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{{
			Events: []provider.Event{
				{Kind: provider.EventThinkingDelta, Text: "considering edge cases"},
				{Kind: provider.EventTextDelta, Text: "Here is `code` and **bold**."},
				{Kind: provider.EventUsage, Usage: &provider.Usage{
					InputTokens: 1200, OutputTokens: 300, TotalTokens: 1500, CostUSD: 0.012,
				}},
			},
		}},
	}
	eng := engine.New(engine.Options{
		ProviderName: "openai",
		ModelName:    "luna",
		Client:       fake,
	})
	if err := eng.SendPrompt(context.Background(), "explain"); err != nil {
		t.Fatal(err)
	}

	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)
	screen, _ := app.RenderFrame()

	// Thinking stays in history, real token stats appear in status bar.
	// The context readout is the provider's prompt-side count (1200) plus the
	// local estimate of entries appended after that request (~10 for the reply),
	// not prompt+completion — thinking text is never replayed to the provider.
	if !strings.Contains(screen, "considering edge cases") {
		t.Fatal("expected thinking block retained in history")
	}
	if !strings.Contains(screen, "1.2k / 256.0k") {
		t.Fatalf("expected real token stats in status bar, screen=%q", screen)
	}

	// Diff rendering uses green/red background escape codes.
	diff := "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old := 1\n+new := 2"
	diff_lines := RenderDiffLines(diff, 60, app.palette)
	joined := strings.Join(diff_lines, "\n")
	if !strings.Contains(joined, bgSeq(app.palette.DiffAddBg)) ||
		!strings.Contains(joined, bgSeq(app.palette.DiffRemoveBg)) {
		t.Fatal("expected green and red diff background sequences")
	}
}

// TestDiffLexerFollowsTheFilePath: the language comes from the diff's own
// `+++ b/<path>` row, so a preview rendered through the transcript path must
// still be highlighted. The header row is consumed for that, not drawn.
func TestDiffLexerFollowsTheFilePath(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	diff := "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old := 1\n+new := \"hello\""
	plain := StripANSI(strings.Join(app.diffPreviewLines(diff, 70, 20, false), "\n"))
	if strings.Contains(plain, "+++ b/main.go") || strings.Contains(plain, "--- a/main.go") {
		t.Fatalf("file header rows must not be drawn: %q", plain)
	}
	// A Go string literal is painted in a colour of its own; flat fallback
	// highlighting would leave the whole row in one colour.
	joined := strings.Join(app.diffPreviewLines(diff, 70, 20, false), "\n")
	tokens := strings.Split(joined, "\x1b[38;2;")
	if len(tokens) < 4 {
		t.Fatalf("expected per-token colours in the highlighted diff, got %q", joined)
	}
}

// TestDiffBackgroundsAreTintsOfTheSurface: the add and remove backgrounds are
// derived from the surface rather than pinned, so they carry the palette's hue
// instead of sitting on it as muddy near-blacks.
func TestDiffBackgroundsAreTintsOfTheSurface(t *testing.T) {
	palette := PaletteFor("#78a9ff")
	if palette.DiffAddBg == palette.Surface || palette.DiffRemoveBg == palette.Surface {
		t.Fatal("diff backgrounds must differ from the surface")
	}
	if palette.DiffAddBg == palette.DiffRemoveBg {
		t.Fatal("add and remove backgrounds must differ from each other")
	}
	// Green channel wins on an add, red channel on a remove.
	if palette.DiffAddBg.g <= palette.DiffAddBg.r {
		t.Fatalf("add background should lean green: %+v", palette.DiffAddBg)
	}
	if palette.DiffRemoveBg.r <= palette.DiffRemoveBg.g {
		t.Fatalf("remove background should lean red: %+v", palette.DiffRemoveBg)
	}
}

// TestDiffHunksAreSeparated: a second hunk is preceded by a blank row, so a
// multi-hunk diff does not read as one block.
func TestDiffHunksAreSeparated(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	diff := "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n+a\n@@ -9 +9 @@\n+b"
	rows := RenderDiffLines(diff, 60, app.palette)
	blanks := 0
	for _, row := range rows {
		if strings.TrimSpace(StripANSI(row)) == "" {
			blanks++
		}
	}
	if blanks != 1 {
		t.Fatalf("expected exactly one blank row between the two hunks, got %d in %q",
			blanks, rows)
	}
	if len(rows) != 5 {
		t.Fatalf("expected 5 rows (2 hunk headers, 1 blank, 2 code lines), got %d", len(rows))
	}
}

func TestComposerKeybindingsAndSuspend(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")

	for _, r := range "hello" {
		app.HandleKey(KeyEvent{Rune: r})
	}
	app.HandleKey(KeyEvent{Name: "ctrl+a"})
	app.HandleKey(KeyEvent{Rune: 'X'})
	app.HandleKey(KeyEvent{Name: "ctrl+e"})
	app.HandleKey(KeyEvent{Rune: '!'})
	if app.composer.Value() != "Xhello!" {
		t.Fatalf("expected 'Xhello!', got %q", app.composer.Value())
	}
	if action := app.HandleKey(KeyEvent{Name: "ctrl+z"}); action != ActionSuspend {
		t.Fatalf("expected ActionSuspend for ctrl+z, got %v", action)
	}
}

func TestScreenDifferAndCompactToolTranscript(t *testing.T) {
	differ := &screenDiffer{}
	rows := []string{"row-1", "row-2", "row-3"}
	first := differ.BuildPatch(rows, 3, 5, true, true)
	if !strings.Contains(first, ansi_sync_start) || !strings.Contains(first, ansi_sync_end) {
		t.Fatalf("expected DEC synchronized update markers in first patch: %q", first)
	}
	if noop := differ.BuildPatch(rows, 3, 5, true, false); noop != "" {
		t.Fatalf("expected empty patch for identical frame, got %q", noop)
	}
	rows[1] = "row-2-updated"
	patch := differ.BuildPatch(rows, 3, 5, true, false)
	if !strings.Contains(patch, "\x1b[2;1Hrow-2-updated") || strings.Contains(patch, "row-1") {
		t.Fatalf("expected only dirty row 2 rewritten, got %q", patch)
	}

	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	snap := engine.StateSnapshot{
		Session: engine.Session{
			Entries: []engine.Entry{
				{Kind: engine.EntryUser, Content: "inspect"},
				{Kind: engine.EntryAssistant},
				{Kind: engine.EntryTool, Summary: "read a.go"},
				{Kind: engine.EntryTool, Summary: "read b.go"},
			},
		},
	}
	lines := app.renderTranscriptLines(snap, 80)
	// Expect: "> inspect", "", "✓ read a.go", "✓ read b.go" (single-spaced tools, no empty spacer).
	if len(lines) != 4 {
		t.Fatalf("expected 4 compact transcript lines, got %d: %q", len(lines), lines)
	}
}

func TestComposerSoftWrapRowsAndCursor(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(40, 20)
	app.composer.InsertString("hello world this is a long prompt that must wrap")
	width := app.composerTextWidth()
	rows := app.composer.VisualRows(width)
	if len(rows) < 2 {
		t.Fatalf("expected soft-wrapped rows, got %+v", rows)
	}
	for _, row := range rows {
		if row.end-row.start > width {
			t.Fatalf("row exceeds text width %d: %+v", width, row)
		}
	}

	screen, _ := app.RenderFrame()
	plain := strings.Split(StripANSI(screen), "\r\n")
	if !strings.Contains(strings.Join(plain, "\n"), "must wrap") {
		t.Fatal("expected wrapped composer text fully visible")
	}
	row, col, visible := app.CursorPosition()
	if !visible || col < 1 || col > 40 {
		t.Fatalf("cursor out of bounds: row=%d col=%d vis=%v", row, col, visible)
	}

	app.composer.MoveLineEnd()
	app.HandleKey(KeyEvent{Name: "up"})
	if app.composer.Cursor() >= len(app.composer.Runes()) {
		t.Fatalf("up should move cursor to the previous wrapped row, cursor=%d",
			app.composer.Cursor())
	}
}

func TestInputHistoryNavigationDraftAndPersistence(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 30)
	app.history.Add("first prompt")
	app.history.Add("second prompt")

	app.composer.InsertString("draft in progress")
	app.HandleKey(KeyEvent{Name: "up"})
	if app.composer.Value() != "second prompt" {
		t.Fatalf("up should recall newest prompt, got %q", app.composer.Value())
	}
	app.HandleKey(KeyEvent{Name: "ctrl+p"})
	if app.composer.Value() != "first prompt" {
		t.Fatalf("ctrl+p should recall older prompt, got %q", app.composer.Value())
	}
	app.HandleKey(KeyEvent{Name: "ctrl+n"})
	app.HandleKey(KeyEvent{Name: "down"})
	if app.composer.Value() != "draft in progress" {
		t.Fatalf("down past newest should restore draft, got %q", app.composer.Value())
	}

	path := filepath.Join(t.TempDir(), "history.txt")
	app.SetHistoryPath(path)
	app.history.Add("repeat me")
	app.history.Add("repeat me")
	app.history.Add("multi\nline prompt")
	if len(app.history.Entries()) != 2 {
		t.Fatalf("expected consecutive duplicate dropped, got %+v", app.history.Entries())
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 history file, got %o", info.Mode().Perm())
	}
	reloaded := NewInputHistory(path)
	reloaded.Reset()
	entry, ok := reloaded.Previous("")
	if !ok || entry != "multi\nline prompt" {
		t.Fatalf("expected multi-line prompt round-trip, got %q ok=%v", entry, ok)
	}
}

func TestComposerKillYankAndWordMotion(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.composer.InsertString("git commit -m message")
	app.HandleKey(KeyEvent{Name: "ctrl+w"})
	if app.composer.Value() != "git commit -m " {
		t.Fatalf("ctrl+w should kill last word, got %q", app.composer.Value())
	}
	app.HandleKey(KeyEvent{Name: "ctrl+y"})
	if app.composer.Value() != "git commit -m message" {
		t.Fatalf("ctrl+y should yank killed word back, got %q", app.composer.Value())
	}

	app.composer.Reset()
	app.composer.InsertString("alpha beta")
	app.HandleKey(KeyEvent{Name: "ctrl+a"})
	app.HandleKey(KeyEvent{Name: "alt+d"})
	if app.composer.Value() != " beta" {
		t.Fatalf("alt+d should kill forward word, got %q", app.composer.Value())
	}
	app.HandleKey(KeyEvent{Name: "alt+f"})
	if app.composer.Cursor() != 5 {
		t.Fatalf("alt+f should land after next word, got cursor %d", app.composer.Cursor())
	}
	app.HandleKey(KeyEvent{Name: "alt+b"})
	if app.composer.Cursor() != 1 {
		t.Fatalf("alt+b should return to word start, got cursor %d", app.composer.Cursor())
	}

	app.composer.Reset()
	// Kill bindings stop at newlines instead of eating following lines.
	app.composer.Reset()
	app.composer.InsertString("first line\nsecond line")
	app.composer.MoveLineStart()
	app.composer.MoveLeft()
	app.HandleKey(KeyEvent{Name: "alt+backspace"})
	if app.composer.Value() != "first \nsecond line" {
		t.Fatalf("alt+backspace should kill previous word, got %q", app.composer.Value())
	}
	app.HandleKey(KeyEvent{Name: "ctrl+k"})
	if app.composer.Value() != "first \nsecond line" {
		t.Fatalf("ctrl+k before newline should keep newline, got %q", app.composer.Value())
	}
	app.HandleKey(KeyEvent{Name: "ctrl+u"})
	if app.composer.Value() != "\nsecond line" {
		t.Fatalf("ctrl+u should clear to line start only, got %q", app.composer.Value())
	}
	app.composer.MoveLineEnd()
	app.composer.MoveRight()
	app.composer.MoveLineEnd()
	app.composer.InsertString(" tail")
	app.composer.MoveLineEnd()
	app.HandleKey(KeyEvent{Name: "ctrl+w"})
	if app.composer.Value() != "\nsecond line " {
		t.Fatalf("ctrl+w should kill trailing word, got %q", app.composer.Value())
	}
}

func TestTerminalParserReadlineKeys(t *testing.T) {
	events := parseInputBytes([]byte{
		0x02, 0x06, 0x0b, 0x0e, 0x10, 0x14, 0x17, 0x18, 0x19,
		0x1b, 'b', 0x1b, 'f', 0x1b, 'd', 0x1b, 0x7f,
	})
	want := []string{
		"ctrl+b", "ctrl+f", "ctrl+k", "ctrl+n", "ctrl+p", "ctrl+t", "ctrl+w", "ctrl+x", "ctrl+y",
		"alt+b", "alt+f", "alt+d", "alt+backspace",
	}
	if len(events) != len(want) {
		t.Fatalf("expected %d events, got %+v", len(want), events)
	}
	for idx, name := range want {
		if events[idx].Name != name {
			t.Fatalf("event %d: expected %q, got %q", idx, name, events[idx].Name)
		}
	}
}

func TestSubagentTreeRenderCollapseExpandAndDiffStats(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(120, 40)

	children := make([]engine.Entry, 0, 12)
	for idx := 1; idx <= 11; idx++ {
		children = append(children, engine.Entry{
			Kind: engine.EntryTool, ToolCallID: "read" + string(rune('a'+idx)),
			ToolName: "read", Summary: "read file.go",
		})
	}
	children = append(children, engine.Entry{
		Kind: engine.EntryTool, ToolCallID: "edit1", ToolName: "edit",
		Summary: "edit internal/tui/app.go",
		Diff:    "--- a/app.go\n+++ b/app.go\n@@ -1 +1 @@\n-old\n+new",
	})

	collapsed, key := app.renderSubagentBlock(
		"sub1", "review", "write", "fix bugs", "", "all fixed", children, false, false, 100, 0,
	)
	joined := strings.Join(collapsed, "\n")
	plain := StripANSI(joined)
	if !strings.Contains(plain, "Create Subagent → review (write)") {
		t.Fatalf("missing subagent header: %q", joined)
	}
	if !strings.Contains(plain, "│  Task: fix bugs") {
		t.Fatalf("missing task line: %q", joined)
	}
	if !strings.Contains(plain, "… 2 earlier tool calls") {
		t.Fatalf("expected collapsed cap hint, got %q", joined)
	}
	if !strings.Contains(plain, "├─ ") || !strings.Contains(plain, "└─ ") {
		t.Fatalf("expected tree branch prefixes, got %q", joined)
	}
	if !strings.Contains(plain, "(+1 -1)") {
		t.Fatalf("expected diff stats on edit child row, got %q", joined)
	}
	if key != "sub1" {
		t.Fatalf("expected subagent key sub1, got %q", key)
	}

	app.setExpanded(key, true)
	expanded, _ := app.renderSubagentBlock(
		"sub1", "review", "write", "fix bugs", "", "all fixed", children, false, false, 100, 0,
	)
	joined_expanded := strings.Join(expanded, "\n")
	plain_expanded := StripANSI(joined_expanded)
	if strings.Contains(plain_expanded, "earlier tool calls") {
		t.Fatalf("expanded view should show all children: %q", joined_expanded)
	}
	if !strings.Contains(plain_expanded, "+new") {
		t.Fatalf("expanded view should include nested diff preview: %q", joined_expanded)
	}

	// Clicking a row inside a subagent span toggles its expanded state.
	app.setExpanded(key, false)
	app.subagent_spans = []subagentRowSpan{{Key: key, StartRow: 2, EndRow: 5}}
	app.HandleMouse(MouseEvent{Kind: "press", Col: 4, Row: 3})
	app.HandleMouse(MouseEvent{Kind: "release", Col: 4, Row: 3})
	if !app.isExpanded(key) {
		t.Fatal("expected single left click to expand subagent block")
	}
}

// TestStatusBarContextWarnColor: the token readout is dim under the warn
// threshold and yellow past it, so an agent nearing the ceiling is visible
// without the ceiling itself having been hit.
func TestStatusBarContextWarnColor(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(100, 28)
	warn_seq := fgSeq(app.palette.Warning)
	for _, tc := range []struct {
		name       string
		tokens     uint64
		want_warns bool
	}{{
		name: "under", tokens: engine.ContextWarnTokens, want_warns: false,
	}, {
		name: "over", tokens: engine.ContextWarnTokens + 1, want_warns: true,
	}} {
		snap := engine.StateSnapshot{Session: engine.Session{Usage: engine.SessionUsage{
			ContextTokens: tc.tokens, ContextWindow: 256_000,
		}}}
		bar := app.renderStatusBar(snap)
		plain := StripANSI(bar)
		if !strings.Contains(plain, " / 256.0k") {
			t.Fatalf("%s: missing readout, bar=%q", tc.name, plain)
		}
		if got := strings.Contains(bar, warn_seq); got != tc.want_warns {
			t.Fatalf("%s: warn colour present=%v want=%v bar=%q",
				tc.name, got, tc.want_warns, plain)
		}
	}
}

// TestSubagentTitleShowsContextUsage: the delegated block names its own context
// usage in brackets at the end, dim below the warn threshold and yellow above it.
func TestSubagentTitleShowsContextUsage(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	warn_seq := fgSeq(app.palette.Warning)
	// want is the whole plain header, so a subagent that has not reported usage
	// yet is shown with no bracketed suffix at all rather than a misleading zero.
	base := "✓ Create Subagent → review (read)"
	for _, tc := range []struct {
		name       string
		tokens     uint64
		want       string
		want_warns bool
	}{{
		name: "no usage yet", tokens: 0, want: base, want_warns: false,
	}, {
		name: "under", tokens: 40_000, want: base + " [40.0k]", want_warns: false,
	}, {
		name: "over", tokens: engine.ContextWarnTokens + 1,
		want: base + " [128.0k]", want_warns: true,
	}, {
		name: "well over", tokens: 200_000, want: base + " [200.0k]", want_warns: true,
	}} {
		lines, _ := app.renderSubagentBlock(
			"sub1", "review", "read", "task", "", "report", nil, false, false, 100, tc.tokens,
		)
		header := lines[0]
		plain := StripANSI(header)
		if plain != tc.want {
			t.Fatalf("%s: header %q want %q", tc.name, plain, tc.want)
		}
		if got := strings.Contains(header, warn_seq); got != tc.want_warns {
			t.Fatalf("%s: warn colour present=%v want=%v header=%q",
				tc.name, got, tc.want_warns, plain)
		}
	}
}

func TestParseInputChunkBuffersSplitSGRMouse(t *testing.T) {
	full := []byte("\x1b[<64;10;20M\x1b[<65;1;1M\x1b[<64;5;6M")
	split := len(full) - 3
	events, pending := parseInputChunk(full[:split])
	if len(events) != 2 || len(pending) == 0 {
		t.Fatalf("expected 2 complete events and pending bytes, got %d events pending=%q",
			len(events), pending)
	}
	events2, pending2 := parseInputChunk(append(pending, full[split:]...))
	if len(events2) != 1 || len(pending2) != 0 {
		t.Fatalf("expected completed wheel event, got %d events pending=%q",
			len(events2), pending2)
	}
	if events2[0].Mouse == nil || events2[0].Mouse.Kind != "wheel_up" {
		t.Fatalf("expected wheel_up, got %+v", events2[0].Mouse)
	}
	for _, ev := range append(events, events2...) {
		if ev.Rune != 0 || ev.Name != "" {
			t.Fatalf("mouse sequence leaked literal key event: %+v", ev)
		}
	}

	prefix_events, prefix_pending := parseInputChunk([]byte("\x1b[<64;"))
	if len(prefix_events) != 0 || string(prefix_pending) != "\x1b[<64;" {
		t.Fatalf("expected incomplete CSI prefix buffered, got events=%+v pending=%q",
			prefix_events, prefix_pending)
	}
}

func TestProfileWizardFlowAndEscBack(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	models := []ModelOption{
		{Provider: "google", Model: "gemini-neon"},
		{Provider: "openai", Model: "sol"},
		{Provider: "openai", Model: "luna"},
	}
	var saved_profile string
	var saved_orch, saved_sub ModelOption
	app.SetModalInfo(ModalInfo{
		Profiles: []ProfileOption{{
			Name:         "work",
			Orchestrator: "google/gemini-neon",
			Subagent:     "openai/luna",
			IsDefault:    true,
			Models:       models,
		}},
		SaveProfileModels: func(
			profile_name string,
			orchestrator ModelOption,
			subagent ModelOption,
		) error {
			saved_profile = profile_name
			saved_orch = orchestrator
			saved_sub = subagent
			return nil
		},
		RefreshModalInfo: func() ModalInfo {
			return ModalInfo{
				Profiles: []ProfileOption{{
					Name:         "work",
					Orchestrator: "openai/sol",
					Subagent:     "openai/sol",
					Models:       models,
				}},
			}
		},
	})

	app.HandleKey(KeyEvent{Name: "alt+c"})
	if eng.Snapshot().ActiveModal != ModalProfiles {
		t.Fatalf("expected profiles modal, got %q", eng.Snapshot().ActiveModal)
	}
	app.HandleKey(KeyEvent{Name: "enter"})
	if app.profile_wizard.step != profile_step_orchestrator {
		t.Fatalf("expected orchestrator step, got %d", app.profile_wizard.step)
	}
	app.HandleKey(KeyEvent{Name: "down"})
	app.HandleKey(KeyEvent{Name: "enter"})
	if app.profile_wizard.step != profile_step_subagent {
		t.Fatalf("expected subagent step, got %d", app.profile_wizard.step)
	}
	// Esc backs up one step at a time before closing.
	app.HandleKey(KeyEvent{Name: "esc"})
	if app.profile_wizard.step != profile_step_orchestrator ||
		eng.Snapshot().ActiveModal != ModalProfiles {
		t.Fatal("expected esc to return to orchestrator step")
	}
	app.HandleKey(KeyEvent{Name: "enter"})
	app.HandleKey(KeyEvent{Name: "up"})
	app.HandleKey(KeyEvent{Name: "enter"})
	if saved_profile != "work" || saved_orch != models[0] || saved_sub != models[1] {
		t.Fatalf("unexpected saved profile: %q %+v %+v",
			saved_profile, saved_orch, saved_sub)
	}
	if eng.Snapshot().ActiveModal != "" {
		t.Fatalf("expected modal closed after save, got %q", eng.Snapshot().ActiveModal)
	}
	if got := app.getModalInfo().Profiles[0].Orchestrator; got != "openai/sol" {
		t.Fatalf("expected refreshed modal info, got %q", got)
	}
	if app.notice == "" {
		t.Fatal("expected confirmation notice after saving profile")
	}
}

func TestCtrlCClearsClosesAndWarnsInsteadOfQuitting(t *testing.T) {
	eng := engine.New(engine.Options{
		ProviderName: "openai",
		ModelName:    "luna",
		WorkDir:      t.TempDir(),
		ModelSwitcher: func(_ string, _ string) (provider.Client, error) {
			return &provider.FakeClient{}, nil
		},
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 24)
	app.SetModalInfo(ModalInfo{
		Models: []ModelOption{{Provider: "openai", Model: "sol"}},
	})

	// Draft text: first Ctrl+C clears the composer and never quits.
	app.composer.InsertString("/models")
	if action := app.HandleKey(KeyEvent{Name: "ctrl+c"}); action != ActionNone {
		t.Fatalf("expected ctrl+c to clear the draft, got action %q", action)
	}
	if app.composer.Value() != "" || app.ctrl_c_warn != "" {
		t.Fatalf("expected cleared composer without warning, got %q warn=%q",
			app.composer.Value(), app.ctrl_c_warn)
	}

	// Suggestion popup with an empty composer is also dismissed.
	app.composer.InsertString("/ta")
	if items, _ := app.activeSuggestions(); len(items) == 0 {
		t.Fatal("expected slash suggestions for /ta")
	}
	app.HandleKey(KeyEvent{Name: "ctrl+c"})
	if app.composer.Value() != "" || app.ctrl_c_warn != "" {
		t.Fatalf("expected suggestion dismissal first, got %q warn=%q",
			app.composer.Value(), app.ctrl_c_warn)
	}

	// Modal: Ctrl+C closes it instead of quitting.
	app.HandleKey(KeyEvent{Name: "alt+m"})
	if eng.Snapshot().ActiveModal != ModalModels {
		t.Fatalf("expected models modal, got %q", eng.Snapshot().ActiveModal)
	}
	if action := app.HandleKey(KeyEvent{Name: "ctrl+c"}); action != ActionNone {
		t.Fatalf("expected ctrl+c to close the modal, got action %q", action)
	}
	if eng.Snapshot().ActiveModal != "" {
		t.Fatalf("expected modal closed, got %q", eng.Snapshot().ActiveModal)
	}

	// Nothing left to unwind: warn on the status bar and keep the app alive.
	if action := app.HandleKey(KeyEvent{Name: "ctrl+c"}); action != ActionNone {
		t.Fatalf("expected ctrl+c to warn instead of quitting, got action %q", action)
	}
	if app.ctrl_c_warn == "" {
		t.Fatal("expected a quit hint after ctrl+c with nothing to clear")
	}
	screen, _ := app.RenderFrame()
	if !strings.Contains(screen, "Ctrl+Q to quit") {
		t.Fatalf("expected warning overlay in status bar, screen=%q", screen)
	}
	last_row := strings.Split(screen, "\r\n")[23]
	if !strings.Contains(last_row, "Ctrl+Q to quit") {
		t.Fatalf("expected warning on status bar row, got %q", last_row)
	}

	// Any subsequent key clears the hint.
	app.HandleKey(KeyEvent{Name: "ctrl+l"})
	if app.ctrl_c_warn != "" {
		t.Fatalf("expected hint cleared by next key, got %q", app.ctrl_c_warn)
	}

	// Ctrl+Q is the quit binding.
	if action := app.HandleKey(KeyEvent{Name: "ctrl+q"}); action != ActionQuit {
		t.Fatalf("expected ctrl+q to quit, got %q", action)
	}
}

// gatedClient blocks its first Stream call until gate is closed so a test can
// hold a turn in flight while a prompt is queued behind it.
type gatedClient struct {
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
	calls   int
	mu      sync.Mutex
}

func (c *gatedClient) ListModels(_ context.Context) ([]string, error) {
	return []string{"luna"}, nil
}

func (c *gatedClient) Stream(
	ctx context.Context,
	req provider.Request,
	on_event func(provider.Event),
) (provider.Result, error) {
	c.mu.Lock()
	c.calls++
	call := c.calls
	c.mu.Unlock()
	if call == 1 {
		c.once.Do(func() { close(c.entered) })
		select {
		case <-c.gate:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	_ = req
	_ = on_event
	return provider.Result{Content: "ok"}, nil
}

func TestSubmitWhileStreamingQueuesAndRenders(t *testing.T) {
	client := &gatedClient{entered: make(chan struct{}), gate: make(chan struct{})}
	eng := engine.New(engine.Options{
		ProviderName: "fake",
		ModelName:    "luna",
		Client:       client,
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(90, 26)

	done := make(chan error, 1)
	go func() { done <- eng.SendPrompt(context.Background(), "start a turn") }()
	<-client.entered

	app.turn_started = time.Now().Add(-5 * time.Second)
	started := app.turn_started
	app.composer.InsertString("steer it mid-turn")
	if action := app.HandleKey(KeyEvent{Name: "enter"}); action != ActionSubmit {
		t.Fatalf("expected ActionSubmit, got %v", action)
	}
	if !app.turn_started.Equal(started) {
		t.Fatal("submitting mid-turn should not reset the turn clock")
	}
	if !strings.Contains(app.notice, "queued") {
		t.Fatalf("expected queued notice, got %q", app.notice)
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(eng.Snapshot().QueuedPrompts) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("expected queued prompt in snapshot, got %+v", eng.Snapshot().QueuedPrompts)
		}
		time.Sleep(5 * time.Millisecond)
	}

	lines := app.renderTranscriptLines(eng.Snapshot(), 80)
	joined := StripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(joined, "queued") || !strings.Contains(joined, "steer it mid-turn") {
		t.Fatalf("expected queued prompt rendered, got %q", joined)
	}

	close(client.gate)
	if err := <-done; err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	if snap := eng.Snapshot(); len(snap.QueuedPrompts) != 0 || snap.Streaming {
		t.Fatalf("expected queue drained and turn finished, got %+v", snap)
	}
	screen, _ := app.RenderFrame()
	if strings.Contains(screen, "will fold into") {
		t.Fatal("queue notice survived after the queue drained")
	}
}

func TestUserHistoryPreservesNewlines(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	entry := engine.Entry{Kind: engine.EntryUser, Content: "first\n\nsecond"}
	rows := app.renderEntry(entry, 80)
	if got := StripANSI(strings.Join(rows, "|")); got != "> first|  |  second" {
		t.Fatalf("unexpected history rows: %q", got)
	}
}

func TestTranscriptSpacingBetweenEntriesAndActiveTools(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	eng.StartSubagent("s1", "review", "read", "inspect")
	app := NewApp(eng, "#78a9ff")

	snap := engine.StateSnapshot{
		Session: engine.Session{
			Entries: []engine.Entry{
				{Kind: engine.EntryUser, Content: "inspect"},
				{Kind: engine.EntryTool, Summary: "read a.go"},
			},
		},
		ActiveTools: []engine.ToolActivity{{
			ID: "t1", Name: "grep", Summary: "grep needle", Status: engine.ToolRunning,
		}},
	}
	lines, _ := app.renderTranscriptLinesWithMeta(snap, 80)
	joined := StripANSI(strings.Join(lines, "\n"))
	// A running tool follows a finished tool entry: both are EntryTool, so no
	// blank spacer row belongs between them.
	if strings.Contains(joined, "read a.go\n\n") {
		t.Fatalf("expected consecutive tool rows single-spaced, got %q", joined)
	}
	if !strings.Contains(joined, "grep needle") {
		t.Fatalf("expected active tool rendered, got %q", joined)
	}
}

func TestStatusBarTodoIndicatorOpensTasksModalOnClick(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "openai", ModelName: "luna"})
	eng.SetTodos([]engine.TodoItem{
		{ID: "1", Content: "write tests", Status: "completed"},
		{ID: "2", Content: "ship it", Status: "in_progress"},
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)
	screen, _ := app.RenderFrame()
	if !strings.Contains(StripANSI(screen), "◐ 1/2 todos") {
		t.Fatalf("expected todo indicator in status bar, screen=%q", screen)
	}
	span := app.todo_span
	app.HandleMouse(MouseEvent{Kind: "press", Col: span.start_col, Row: span.row})
	app.HandleMouse(MouseEvent{Kind: "release", Col: span.start_col, Row: span.row})
	if got := eng.Snapshot().ActiveModal; got != ModalTasks {
		t.Fatalf("expected click on todo indicator to open tasks modal, got %q", got)
	}
}

func TestTodoIndicatorTextStates(t *testing.T) {
	pending := []engine.TodoItem{{Status: "pending"}}
	partial := []engine.TodoItem{{Status: "completed"}, {Status: "in_progress"}}
	done := []engine.TodoItem{{Status: "completed"}, {Status: "completed"}}
	for _, tc := range []struct {
		todos []engine.TodoItem
		want  string
	}{{nil, ""}, {pending, "○ 0/1 todos"}, {done, "● 2/2 todos"}, {partial, "◐ 1/2 todos"}} {
		if got := todoIndicatorText(tc.todos); got != tc.want {
			t.Fatalf("got %q want %q", got, tc.want)
		}
	}
}

func TestCtrlTTogglesTasksModal(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "openai", ModelName: "luna"})
	eng.SetTodos([]engine.TodoItem{{ID: "1", Content: "ship it", Status: "pending"}})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)
	app.HandleKey(KeyEvent{Name: "ctrl+t"})
	if got := eng.Snapshot().ActiveModal; got != ModalTasks {
		t.Fatalf("expected Ctrl+T to open tasks modal, got %q", got)
	}
	screen, _ := app.RenderFrame()
	if !strings.Contains(StripANSI(screen), "Session Tasks") {
		t.Fatalf("expected tasks modal rendered, screen=%q", screen)
	}
	app.HandleKey(KeyEvent{Name: "ctrl+t"})
	if got := eng.Snapshot().ActiveModal; got != "" {
		t.Fatalf("expected Ctrl+T to close tasks modal, got %q", got)
	}
}

func TestClearStartsNewSessionLikeNew(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "openai", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)
	before := eng.Snapshot().Session.ID
	app.composer.InsertString("/clear")
	app.HandleKey(KeyEvent{Name: "enter"})
	after := eng.Snapshot().Session.ID
	if after == before || after == "" {
		t.Fatalf("expected /clear to start a new session, before=%q after=%q", before, after)
	}
	if !strings.Contains(app.notice, "started new session") {
		t.Fatalf("expected notice about the new session, got %q", app.notice)
	}
	if items := FilterSlashCommands("/cl"); len(items) == 0 ||
		items[0].Name != "/clear" {
		t.Fatalf("expected /clear in slash completion, got %+v", items)
	}
}

func TestModelModalFuzzyFilterAndSelection(t *testing.T) {
	eng := engine.New(engine.Options{
		ProviderName: "google",
		ModelName:    "gemini-neon",
		ModelSwitcher: func(_ string, _ string) (provider.Client, error) {
			return &provider.FakeClient{}, nil
		},
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 30)
	app.SetModalInfo(ModalInfo{Models: []ModelOption{
		{Provider: "google", Model: "gemini-neon"},
		{Provider: "openai", Model: "sol"},
		{Provider: "openai", Model: "sonnet"},
	}})
	app.HandleKey(KeyEvent{Name: "alt+m"})
	for _, r := range "sonnet" {
		app.HandleKey(KeyEvent{Rune: r})
	}
	screen, _ := app.RenderFrame()
	plain := StripANSI(screen)
	// The query is drawn with a caret where the next rune lands, so the
	// readline motions have something to show for themselves.
	if !strings.Contains(plain, "filter:\"sonnet▏\"") {
		t.Fatalf("expected filter query and caret in modal title, screen=%q", plain)
	}
	if strings.Contains(plain, "google/gemini-neon") {
		t.Fatalf("expected non-matching model hidden, screen=%q", plain)
	}
	app.HandleKey(KeyEvent{Name: "enter"})
	if snap := eng.Snapshot(); snap.Session.Model != "sonnet" || snap.ActiveModal != "" {
		t.Fatalf("expected fuzzy pick to switch to sonnet, got %+v", snap.Session)
	}
}

func TestFilterModelOptionsRanksPrefixThenSubstringThenSubsequence(t *testing.T) {
	opts := []ModelOption{
		{Provider: "google", Model: "gemini-neon"},
		{Provider: "openai", Model: "sol"},
		{Provider: "openai", Model: "sonnet"},
		{Provider: "anthropic", Model: "claude-sonnet"},
	}
	got := FilterModelOptions(opts, "son")
	want := []string{"openai/sonnet", "anthropic/claude-sonnet"}
	for idx, name := range want {
		if idx >= len(got) || got[idx].Provider+"/"+got[idx].Model != name {
			t.Fatalf("rank %d: want %q, got %+v", idx, name, got)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d matches, got %+v", len(want), got)
	}
	if got := FilterModelOptions(opts, "gmn"); len(got) != 1 ||
		got[0].Model != "gemini-neon" {
		t.Fatalf("expected subsequence match on gemini-neon, got %+v", got)
	}
	if len(FilterModelOptions(opts, "")) != len(opts) {
		t.Fatal("expected empty query to keep every option")
	}
}

// TestHandoffEntryAndStatusBadge: an over-budget block reads as a completed
// handoff, not a defect — the transcript labels it and the status bar carries a
// badge while the last verify report is handoff-only.
func TestHandoffEntryAndStatusBadge(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "openai", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)

	snap := engine.StateSnapshot{
		Session: engine.Session{Entries: []engine.Entry{{
			Kind: engine.EntryVerify,
			Content: "The reviewable block is over budget and otherwise clean.\n" +
				"- .:1:1: diff-additions-max: added 412 non-blank lines (max 300)\n" +
				"Stop here: hand off the block in your reply with the verify count.",
			Handoff:       true,
			AddedLines:    412,
			AddedLinesMax: 300,
		}}},
		LastVerify: &verify.Report{
			AddedNonBlankLines: 412,
			Diagnostics: []verify.Diagnostic{{
				Path: ".", Rule: verify.RuleDiffAdditionsMax,
				Message: "added 412 non-blank lines (max 300)",
			}},
		},
	}
	joined := StripANSI(strings.Join(app.renderTranscriptLines(snap, 80), "\n"))
	if !strings.Contains(joined, "handoff") {
		t.Fatalf("expected handoff label in transcript, got %q", joined)
	}
	if badge := handoffBadgeText(snap.LastVerify); !strings.Contains(badge, "412") {
		t.Fatalf("expected badge with the added-line count, got %q", badge)
	}
	if badge := handoffBadgeText(&verify.Report{
		Diagnostics: []verify.Diagnostic{{Path: "a.go", Rule: "line-length-max"}},
	}); badge != "" {
		t.Fatalf("expected no badge for a normal verify report, got %q", badge)
	}
	if badge := handoffBadgeText(nil); badge != "" {
		t.Fatalf("expected no badge without a report, got %q", badge)
	}
}

// TestHandoffBoxLayout pins the handoff box's shape: a header row carrying the
// chip and the count against the budget, a blank row under it, a quiet body
// whose diagnostics survive, and none of the instruction sentence the engine
// wrote for the model.
func TestHandoffBoxLayout(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(100, 28)
	entry := engine.Entry{
		Kind:    engine.EntryVerify,
		Handoff: true,
		Content: "The reviewable block is over budget and otherwise clean.\n" +
			"- .:1:1: diff-additions-max: added 412 non-blank lines (max 300)\n" +
			"Stop here: hand off the block in your reply with the verify count.",
		AddedLines:    412,
		AddedLinesMax: 300,
	}
	rows := app.renderVerifyEntry(entry, 80)
	if len(rows) < 4 {
		t.Fatalf("expected header, summary, blank row and body, got %d rows", len(rows))
	}
	header := StripANSI(rows[0])
	if !strings.Contains(header, "⏹") || !strings.Contains(header, "412 of 300 lines") {
		t.Fatalf("header must carry the chip and the count, got %q", header)
	}
	if !strings.Contains(header, "─") {
		t.Fatalf("expected a rule in the header row, got %q", header)
	}
	if strings.TrimSpace(StripANSI(rows[2])) != "" {
		t.Fatalf("expected a blank row after the header block, got %q", StripANSI(rows[2]))
	}
	body := StripANSI(strings.Join(rows, "\n"))
	if strings.Contains(body, "Stop here") {
		t.Fatalf("the agent-directed instruction must not be shown: %q", body)
	}
	if !strings.Contains(body, "diff-additions-max") {
		t.Fatalf("expected the diagnostic to survive, got %q", body)
	}
	if rows[len(rows)-1] == "" {
		t.Fatal("expected the body to be padded to the box width")
	}
}

func TestStatusBarWarnsAfterContextCompaction(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(80, 28)
	snap := engine.StateSnapshot{Session: engine.Session{Model: "luna"}}
	const warning = "Context compacted"
	if bar := StripANSI(app.renderStatusBar(snap)); strings.Contains(bar, warning) {
		t.Fatalf("unexpected compaction warning: %q", bar)
	}
	snap.Session.ReplayStart = 3
	if bar := StripANSI(app.renderStatusBar(snap)); !strings.Contains(bar, warning) {
		t.Fatalf("missing compaction warning: %q", bar)
	}
}

// TestStatusBarShowsHandoffBadge: the badge only appears when the engine's
// last verify report is handoff-only, so it reads as live session state.
func TestStatusBarShowsHandoffBadge(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "openai", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)
	snap := engine.StateSnapshot{Session: engine.Session{Model: "luna"}}
	if bar := StripANSI(app.renderStatusBar(snap)); strings.Contains(bar, "⏹") {
		t.Fatalf("expected no handoff badge before a handoff, got %q", bar)
	}
	snap.LastVerify = &verify.Report{
		AddedNonBlankLines: 412,
		Diagnostics: []verify.Diagnostic{{
			Path: ".", Rule: verify.RuleDiffAdditionsMax,
			Message: "added 412 non-blank lines (max 300)",
		}},
	}
	if bar := StripANSI(app.renderStatusBar(snap)); !strings.Contains(bar, "⏹ 412 lines") {
		t.Fatalf("expected handoff badge in status bar, got %q", bar)
	}
}

// TestAnimationLabelDescribesTheLiveState guards the spinner's honesty: the
// animation row is drawn for the whole turn, so it may only name the work the
// turn is doing at that moment and says nothing when it names nothing.
func TestAnimationLabelDescribesTheLiveState(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(80, 28)
	cases := []struct {
		name  string
		snap  engine.StateSnapshot
		label string
	}{
		{
			name:  "reasoning",
			snap:  engine.StateSnapshot{Streaming: true, LiveThinking: "weighing options"},
			label: anim_label_thinking,
		},
		{
			name: "tool round",
			snap: engine.StateSnapshot{
				Streaming:   true,
				ActiveTools: []engine.ToolActivity{{ID: "1", Name: "bash"}},
			},
			label: anim_label_running,
		},
		{
			name:  "answer text",
			snap:  engine.StateSnapshot{Streaming: true, LiveContent: "Here is the answer."},
			label: "",
		},
		{
			name:  "awaiting first token",
			snap:  engine.StateSnapshot{Streaming: true},
			label: "",
		},
	}
	for _, test_case := range cases {
		lines := app.renderAnimLines(test_case.snap, 80, 76)
		if len(lines) == 0 {
			t.Fatalf("%s: expected an animation row while streaming", test_case.name)
		}
		row := StripANSI(lines[len(lines)-1])
		if test_case.label == "" {
			// Only the elapsed timer may follow the glyphs.
			if strings.Contains(row, anim_label_thinking) ||
				strings.Contains(row, anim_label_running) {
				t.Fatalf("%s: unnamed state rendered a label: %q", test_case.name, row)
			}
			continue
		}
		if !strings.Contains(row, test_case.label) {
			t.Fatalf("%s: expected label %q, got %q", test_case.name, test_case.label, row)
		}
	}
	if lines := app.renderAnimLines(engine.StateSnapshot{}, 80, 76); len(lines) != 0 {
		t.Fatalf("expected no animation row outside a turn, got %v", lines)
	}
}

// TestRunningToolRowCarriesAnimatedCrystal: a running tool row leads with the
// spinner's centre crystal so it animates like the turn spinner instead of
// sitting on a static dot, and a finished row keeps the check/cross.
func TestRunningToolRowCarriesAnimatedCrystal(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(80, 28)
	running := engine.ToolActivity{
		ID: "t1", Name: "bash", Summary: "bash make test", Status: engine.ToolRunning,
	}
	seen := map[rune]bool{}
	for range 36 {
		row := StripANSI(app.renderActiveTool(running, 76)[0])
		glyph := []rune(strings.TrimSpace(row))[0]
		seen[glyph] = true
		app.Tick()
	}
	if !seen['✦'] || !seen['◆'] || !seen['◇'] {
		t.Fatalf("expected the running tool to cycle crystal glyphs, saw %+v", seen)
	}
	if seen['●'] {
		t.Fatal("expected the running tool row to drop the static pulse dot")
	}
	done := running
	done.Status = engine.ToolDone
	if row := StripANSI(app.renderActiveTool(done, 76)[0]); !strings.HasPrefix(row, "✓") {
		t.Fatalf("expected a finished tool row to lead with the check, got %q", row)
	}
}

// TestRunningToolRowShowsLiveOutputBox: while a tool streams output the row
// carries a box with the newest lines, and finishing the tool drops the box
// because the result itself becomes a transcript entry.
func TestRunningToolRowShowsLiveOutputBox(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(80, 28)
	running := engine.ToolActivity{
		ID: "t1", Name: "bash", Summary: "bash make test",
		Preview: "go build ./...\nok  hex/internal/engine\n", Status: engine.ToolRunning,
	}
	lines := app.renderActiveTool(running, 76)
	joined := StripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(joined, "go build ./...") ||
		!strings.Contains(joined, "ok  hex/internal/engine") {
		t.Fatalf("expected live output under the running tool row, got %q", joined)
	}
	for _, row := range lines {
		if got := visibleWidth(row); got > 76 {
			t.Fatalf("live output row overflowed the chat width: %d cols in %q", got, row)
		}
	}
	done := running
	done.Status = engine.ToolDone
	finished := StripANSI(strings.Join(app.renderActiveTool(done, 76), "\n"))
	if finished != "✓ bash make test" {
		t.Fatalf("expected the finished row to drop the live box, got %q", finished)
	}
}

// TestActiveToolPreviewSurvivesWideAndLongLines: real command output is wider
// than the chat column and full of wide glyphs, so the live box must clip every
// row to the budget it was given instead of letting a row overshoot.
func TestActiveToolPreviewSurvivesWideAndLongLines(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	app.SetSize(80, 28)
	tool := engine.ToolActivity{
		ID: "t1", Name: "bash", Summary: "bash make test", Status: engine.ToolRunning,
		Preview: strings.Repeat("🦀", 200) + "\n" + strings.Repeat("x", 500) + "\n",
	}
	for _, row := range app.renderActiveTool(tool, 76) {
		if got := visibleWidth(row); got > 76 {
			t.Fatalf("live box row ran to %d columns: %q", got, StripANSI(row))
		}
	}
}

// TestToolEntryOutputExpandsOnClick: a finished tool row shows only its summary
// and diff, so a failed command's output stays hidden until the user opens it.
// Clicking the row reveals the sanitized result and clicking again closes it.
func TestToolEntryOutputExpandsOnClick(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	entry := engine.Entry{
		Kind:       engine.EntryTool,
		ToolCallID: "c1",
		Summary:    "bash go test ./...",
		Content:    "--- FAIL: TestThing\n\x1b[31mboom\x1b[0m\n",
		IsError:    true,
	}
	if rows := app.renderEntry(entry, 80); len(rows) != 1 {
		t.Fatalf("expected a collapsed row to be one line, got %q", rows)
	}
	click_row := func(row int) {
		app.HandleMouse(MouseEvent{Kind: "press", Col: 2, Row: row})
		app.HandleMouse(MouseEvent{Kind: "release", Col: 2, Row: row})
	}
	key := entryExpandKey(entry)
	app.subagent_spans = []subagentRowSpan{{Key: key, StartRow: 0, EndRow: 1}}
	click_row(0)

	joined := StripANSI(strings.Join(app.renderEntry(entry, 80), "\n"))
	if !strings.Contains(joined, "--- FAIL: TestThing") || !strings.Contains(joined, "boom") {
		t.Fatalf("expected the tool output under the row, got %q", joined)
	}
	if strings.Contains(joined, "\x1b") {
		t.Fatalf("output escapes reached the frame: %q", joined)
	}
	click_row(0)
	if rows := app.renderEntry(entry, 80); len(rows) != 1 {
		t.Fatalf("expected a second click to collapse the row, got %q", rows)
	}
}

// TestToolEntryOutputStaysHiddenWhenEmpty: most tool results are one short line
// the summary already conveys, so an empty or blank result gets no row key and
// cannot be expanded into an empty box.
func TestToolEntryOutputStaysHiddenWhenEmpty(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	entry := engine.Entry{Kind: engine.EntryTool, ToolCallID: "c1", Summary: "read a.go"}
	app.setExpanded(entryExpandKey(entry), true)
	if rows := app.renderEntry(entry, 80); len(rows) != 1 {
		t.Fatalf("expected no box for a blank result, got %q", rows)
	}
	snap := engine.StateSnapshot{Session: engine.Session{Entries: []engine.Entry{entry}}}
	if _, keys := app.renderTranscriptLinesWithMeta(snap, 80); len(keys) != 1 || keys[0] != "" {
		t.Fatalf("expected no clickable key for a blank result, got %q", keys)
	}
}

// TestToggleAllDetailsCoversToolOutput: Ctrl+X is the keyboard route to the
// same expansion, so one press must open both subagent blocks and tool results,
// and the next press must close them all again.
func TestToggleAllDetailsCoversToolOutput(t *testing.T) {
	app := NewApp(engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"}), "#78a9ff")
	snap := engine.StateSnapshot{
		Session: engine.Session{Entries: []engine.Entry{
			{Kind: engine.EntryTool, ToolCallID: "c1", Summary: "bash make", Content: "boom"},
			{Kind: engine.EntryTool, ToolCallID: "c2", Summary: "read a.go"},
			{Kind: engine.EntrySubagent, ToolCallID: "s1", Summary: "subagent review (read)"},
		}},
	}
	keys := expandableKeys(snap)
	want := []string{"tool:c1", "s1"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Fatalf("expected %v expandable, got %v", want, keys)
	}
	app.toggleDetails(keys)
	if !app.isExpanded("tool:c1") || !app.isExpanded("s1") {
		t.Fatal("expected the first press to open every key")
	}
	app.toggleDetails(keys)
	if app.isExpanded("tool:c1") || app.isExpanded("s1") {
		t.Fatal("expected the second press to close every key")
	}
}

// TestExpandedToolOutputNamesClippedRows: an expanded result longer than the
// box budget keeps its newest rows and says how many it dropped, so a clipped
// failure never reads as a complete one.
func TestExpandedToolOutputNamesClippedRows(t *testing.T) {
	app := NewApp(engine.New(engine.Options{}), "#78a9ff")
	var content strings.Builder
	for idx := 1; idx <= 60; idx++ {
		fmt.Fprintf(&content, "line %d\n", idx)
	}
	entry := engine.Entry{
		Kind: engine.EntryTool, ToolCallID: "c1", Summary: "bash make test",
		Content: content.String(), IsError: true,
	}
	app.setExpanded(entryExpandKey(entry), true)
	rows := app.renderEntry(entry, 80)
	joined := StripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(joined, "line 60") {
		t.Fatalf("expected the newest output kept, got %q", joined)
	}
	if !strings.Contains(joined, "more lines above") {
		t.Fatalf("expected the clip named, got %q", joined)
	}
	// One summary row plus the box, which stays inside its own budget.
	if len(rows) > 1+tool_output_rows_max+2 {
		t.Fatalf("box grew past its row budget: %d rows", len(rows))
	}
}

// The model picker's query is a text field, so the prompt's readline bindings
// work there too: Ctrl+A/Ctrl+E, word motion, and the kills. Without them a
// mistyped query could only be backspaced from the end.
func TestModelModalFilterReadlineBindings(t *testing.T) {
	eng := engine.New(engine.Options{
		ProviderName: "google",
		ModelName:    "gemini-neon",
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 30)
	app.SetModalInfo(ModalInfo{Models: []ModelOption{
		{Provider: "openai", Model: "sonnet"},
	}})
	app.HandleKey(KeyEvent{Name: "alt+m"})
	typeText := func(text string) {
		for _, r := range text {
			app.HandleKey(KeyEvent{Rune: r})
		}
	}
	typeText("openai sonnet")
	if got := app.modal_filter.Value(); got != "openai sonnet" {
		t.Fatalf("expected the typed query, got %q", got)
	}
	// Ctrl+W kills back to the previous whitespace boundary.
	app.HandleKey(KeyEvent{Name: "ctrl+w"})
	if got := app.modal_filter.Value(); got != "openai " {
		t.Fatalf("ctrl+w must kill the last word, got %q", got)
	}
	// Ctrl+A moves to the start, so typing lands before what is there.
	app.HandleKey(KeyEvent{Name: "ctrl+a"})
	typeText("x")
	if got := app.modal_filter.Value(); got != "xopenai " {
		t.Fatalf("ctrl+a must move to the line start, got %q", got)
	}
	// Ctrl+E moves to the end again.
	app.HandleKey(KeyEvent{Name: "ctrl+e"})
	typeText("y")
	if got := app.modal_filter.Value(); got != "xopenai y" {
		t.Fatalf("ctrl+e must move to the line end, got %q", got)
	}
	// Ctrl+U kills from the cursor to the start of the query.
	app.HandleKey(KeyEvent{Name: "ctrl+u"})
	if got := app.modal_filter.Value(); got != "" {
		t.Fatalf("ctrl+u must kill to the line start, got %q", got)
	}
	// Ctrl+Y yanks the kill buffer back.
	app.HandleKey(KeyEvent{Name: "ctrl+y"})
	if got := app.modal_filter.Value(); got != "xopenai y" {
		t.Fatalf("ctrl+y must yank the killed text back, got %q", got)
	}
}

// Ctrl+K in the picker's field kills to the end of the query rather than moving
// the selection: it is a text field first. The selection keeps Ctrl+P/Ctrl+N.
func TestModelModalCtrlKEditsTheQueryNotTheSelection(t *testing.T) {
	eng := engine.New(engine.Options{
		ProviderName: "openai",
		ModelName:    "sol",
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 30)
	app.SetModalInfo(ModalInfo{Models: []ModelOption{
		{Provider: "openai", Model: "alpha-one"},
		{Provider: "openai", Model: "alpha-two"},
	}})
	app.HandleKey(KeyEvent{Name: "alt+m"})
	for _, r := range "alpha" {
		app.HandleKey(KeyEvent{Rune: r})
	}
	app.HandleKey(KeyEvent{Name: "down"})
	if app.modal_idx != 1 {
		t.Fatalf("expected the selection on row 2, got %d", app.modal_idx)
	}
	// Ctrl+K kills from the cursor to the end of the query: at the end of a
	// query it is a no-op, and crucially it does not move the selection up.
	app.HandleKey(KeyEvent{Name: "ctrl+k"})
	if got := app.modal_filter.Value(); got != "alpha" {
		t.Fatalf("ctrl+k at the end of the query must not edit it, got %q", got)
	}
	if app.modal_idx != 1 {
		t.Fatalf("ctrl+k must not move the selection, got %d", app.modal_idx)
	}
	// From the start of the query it clears what follows, which is the kill a
	// readline user expects.
	app.HandleKey(KeyEvent{Name: "ctrl+a"})
	app.HandleKey(KeyEvent{Name: "ctrl+k"})
	if got := app.modal_filter.Value(); got != "" {
		t.Fatalf("ctrl+k from the start must clear the query, got %q", got)
	}
	// Typing after a kill puts the selection back on the first match.
	for _, r := range "two" {
		app.HandleKey(KeyEvent{Rune: r})
	}
	if app.modal_idx != 0 {
		t.Fatalf("a new query must reset the selection, got %d", app.modal_idx)
	}
}

// A catalog refresh finishes after the app was built, so the picker has to
// pick the new list up without a restart. Opening it re-reads modal metadata.
func TestModelPickerPicksUpRefreshedCatalogOnOpen(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	models := []ModelOption{{Provider: "fake", Model: "luna"}}
	app.SetModalInfo(ModalInfo{
		Models: models,
		RefreshModalInfo: func() ModalInfo {
			return ModalInfo{Models: []ModelOption{
				{Provider: "fake", Model: "luna"},
				{Provider: "openai", Model: "sol"},
			}}
		},
	})

	app.HandleKey(KeyEvent{Name: "alt+m"})
	if eng.Snapshot().ActiveModal != ModalModels {
		t.Fatalf("expected models modal, got %q", eng.Snapshot().ActiveModal)
	}
	got := app.visibleModelOptions()
	if len(got) != 2 || got[1].Provider != "openai" {
		t.Fatalf("expected the refreshed catalog in the picker, got %+v", got)
	}
}

// The picker can be on screen when the refresh lands, so a tick must pull the
// new list in as well.
func TestModelPickerPicksUpRefreshedCatalogOnTick(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	refreshed := false
	app.SetModalInfo(ModalInfo{
		Models: []ModelOption{{Provider: "fake", Model: "luna"}},
		RefreshModalInfo: func() ModalInfo {
			if !refreshed {
				return ModalInfo{Models: []ModelOption{{Provider: "fake", Model: "luna"}}}
			}
			return ModalInfo{Models: []ModelOption{
				{Provider: "fake", Model: "luna"},
				{Provider: "openai", Model: "sol"},
			}}
		},
	})

	app.HandleKey(KeyEvent{Name: "alt+m"})
	refreshed = true
	app.Tick()
	if got := app.visibleModelOptions(); len(got) != 2 {
		t.Fatalf("expected the tick to pick up the refreshed catalog, got %+v", got)
	}
}

// Refreshing must never unwire the modal: the callbacks are the only path back
// into the runtime, and a refresh that returns bare metadata must keep them.
func TestRefreshModalModelsKeepsRuntimeWiring(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	saved := false
	app.SetModalInfo(ModalInfo{
		RefreshModalInfo: func() ModalInfo {
			return ModalInfo{Models: []ModelOption{{Provider: "fake", Model: "luna"}}}
		},
		SaveProfileModels: func(string, ModelOption, ModelOption) error {
			saved = true
			return nil
		},
	})

	app.refreshModalModels()
	info := app.getModalInfo()
	if info.SaveProfileModels == nil {
		t.Fatal("refresh dropped SaveProfileModels")
	}
	if info.RefreshModalInfo == nil {
		t.Fatal("refresh dropped RefreshModalInfo")
	}
	if info.SetModalModels == nil {
		t.Fatal("refresh dropped SetModalModels")
	}
	if err := info.SaveProfileModels("work", ModelOption{}, ModelOption{}); err != nil || !saved {
		t.Fatalf("saved callback no longer works: saved=%v err=%v", saved, err)
	}
}

// An idle picker must not force a redraw on every tick.
func TestSetModalModelsOnlyRedrawsOnChange(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	models := []ModelOption{{Provider: "fake", Model: "luna"}}
	app.SetModalInfo(ModalInfo{Models: models})

	if app.SetModalModels(models) {
		t.Fatal("expected an unchanged model list to report no change")
	}
	next := append(models, ModelOption{Provider: "openai", Model: "sol"})
	if !app.SetModalModels(next) {
		t.Fatal("expected a changed model list to report a change")
	}
}

// TestCtrlOCyclesProfile: Ctrl+O asks the engine to cycle the profile and
// reports the profile and model it landed on, since that pair is what the user
// is actually switching between.
func TestCtrlOCyclesProfile(t *testing.T) {
	eng := engine.New(engine.Options{
		ProfileName:  "personal",
		ProviderName: "hyper",
		ModelName:    "prism-flash",
		ModelSwitcher: func(string, string) (provider.Client, error) {
			return &provider.FakeClient{}, nil
		},
		ProfileSwitcher: func(string, int) (engine.ResolvedProfileChoice, error) {
			return engine.ResolvedProfileChoice{
				Name: "work", Provider: "openai", Model: "luna",
			}, nil
		},
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)

	app.HandleKey(KeyEvent{Name: "ctrl+o"})
	if got := eng.Snapshot().Session.Profile; got != "work" {
		t.Fatalf("expected ctrl+o to cycle the profile, got %q", got)
	}
	if !strings.Contains(app.notice, "work") || !strings.Contains(app.notice, "openai/luna") {
		t.Fatalf("expected the notice to name the profile and model, got %q", app.notice)
	}
}

// A cycle with nowhere to go is reported instead of being swallowed.
func TestCtrlOCycleFailureNoticesTheError(t *testing.T) {
	eng := engine.New(engine.Options{ProfileName: "personal"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)
	app.HandleKey(KeyEvent{Name: "ctrl+o"})
	if !strings.Contains(app.notice, "profile cycle failed") {
		t.Fatalf("expected a failure notice, got %q", app.notice)
	}
}
