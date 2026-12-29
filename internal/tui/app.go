package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"hex/internal/engine"
	"hex/internal/verify"
)

const (
	thinking_box_rows_max        int = 8
	tool_preview_rows_max        int = 8
	tool_summary_cols_max        int = 72
	nested_tools_max_collapsed   int = 10
	nested_diff_preview_rows_max int = 4
	subagent_report_rows_max     int = 8
	// tool_output_rows_max bounds an expanded tool result on screen. Stored
	// content is already bounded by the spill marker, but wrapped preview lines
	// of a full result would still push the rest of the transcript out of view.
	tool_output_rows_max int = 16
	// tool_expand_prefix marks a clickable row's expansion key as a tool result
	// rather than a subagent block, so one map can hold both.
	tool_expand_prefix      string  = "tool:"
	composer_input_rows_max int     = 6
	status_bar_rows_height  int     = 1
	status_tokens_unit      float64 = 1000.0
	// handoff_summary replaces the model-directed opening line of a handoff
	// entry: the transcript addresses the user, not the agent.
	handoff_summary = "Block complete, over budget — handed off, awaiting review."
	// handoff_chip is the handoff box's header label, symbol spaced off the
	// word so the glyph never crowds it.
	handoff_chip = "⏹  handoff "
)

const queued_prompt_notice = "queued - will fold into the running turn (Ctrl+C cancels both)"

type KeyAction string

const (
	ActionNone    KeyAction = "none"
	ActionQuit    KeyAction = "quit"
	ActionSuspend KeyAction = "suspend"
	ActionSubmit  KeyAction = "submit"
	ActionCancel  KeyAction = "cancel"
)

type MouseEvent struct {
	Kind string // "press", "drag", "release", "wheel_up", "wheel_down"
	Col  int    // 0-based column
	Row  int    // 0-based row
}

type KeyEvent struct {
	Name  string
	Rune  rune
	Mouse *MouseEvent
}

type App struct {
	engine *engine.Engine
	// self is the app's own accessor, published through SetModalInfo so the
	// runtime can push a refreshed model list without holding a reference
	// the TUI does not know about.
	self           *App
	palette        Palette
	markdown       *MarkdownRenderer
	anim           *SparkAnim
	tool_anim      *SparkAnim
	composer       Composer
	history        *InputHistory
	kill_buffer    string
	width          int
	height         int
	scroll_lines   int
	frame_seq      uint64
	turn_started   time.Time
	git_branch     string
	home_dir       string
	notice         string
	copy_fn        CopyFunc
	files_cache    []string
	picker_idx     int
	last_plain     []string
	dragging       bool
	drag_start_col int
	drag_start_row int
	focused        bool
	cursor_row     int
	cursor_col     int
	modal_mu       sync.RWMutex
	modal_info     ModalInfo
	modal_idx      int
	// modal_filter is the model picker's fuzzy query. It is a Composer rather
	// than a string so the modal gets the same readline bindings the prompt has:
	// Ctrl+A/Ctrl+E, Ctrl+W, Ctrl+U/K, word motion, and a cursor the query is
	// edited at instead of always appended to.
	modal_filter      Composer
	modal_kill_buffer string
	profile_wizard    profileWizardState
	// usage_mu guards usage_state, the allowance list the usage modal shows.
	// It is fetched in the background when the modal opens, so the render path
	// can run while a read is landing.
	usage_mu          sync.RWMutex
	usage_state       usageModalState
	redraw_ch         chan struct{}
	frame_recording   bool
	subagent_expanded map[string]bool
	// expansion_rev counts writes to subagent_expanded. Expansion is app state
	// rather than engine state, so the transcript revision cannot see a click;
	// a bump here is what tells the row cache its memoised join is stale.
	expansion_rev uint64
	// transcript_cache holds rendered rows per transcript entry so a frame
	// re-renders only the block that changed instead of the whole transcript.
	transcript_cache entryRowCache
	// plain_cache memoises the unstyled copy of the screen rows.
	plain_cache plainRowCache
	// subagent_spans maps rendered chat rows to subagent blocks so a click can
	// expand them. todo_span is the status bar's clickable todo indicator.
	subagent_spans []subagentRowSpan
	todo_span      todoRowSpan
	// ctrl_c_warn overlays the status bar after a Ctrl+C that had nothing to
	// clear, and clears itself on the next key press.
	ctrl_c_warn string
}

// todoRowSpan marks the clickable todo indicator on the status bar row. An
// empty span (visible false) means no indicator was drawn this frame.
type todoRowSpan struct {
	visible   bool
	row       int
	start_col int
	end_col   int
}

// ctrl_c_quit_warning is shown when Ctrl+C has no draft, modal, or turn left
// to unwind, so the user learns the real quit binding instead of guessing.
const ctrl_c_quit_warning = "! Ctrl+C has nothing to clear - press Ctrl+Q to quit"

type subagentRowSpan struct {
	Key      string
	StartRow int
	EndRow   int
}

func NewApp(eng *engine.Engine, accent string) *App {
	palette := PaletteFor(accent)
	home_dir, _ := os.UserHomeDir()
	work_dir := eng.Snapshot().Session.WorkDir
	return &App{
		engine:            eng,
		palette:           palette,
		markdown:          NewMarkdownRenderer(palette),
		anim:              NewSparkAnim(uint64(time.Now().UnixNano()), accent),
		tool_anim:         NewSparkAnim(uint64(time.Now().UnixNano())^0x5deece66d, accent),
		history:           NewInputHistory(""),
		kill_buffer:       "",
		width:             100,
		height:            32,
		git_branch:        detectGitBranch(work_dir),
		home_dir:          home_dir,
		copy_fn:           CopyToClipboard,
		files_cache:       ScanWorkspaceFiles(work_dir),
		focused:           true,
		redraw_ch:         make(chan struct{}, 4),
		subagent_expanded: make(map[string]bool),
	}
}

func (app *App) notifyRedraw() {
	if app.redraw_ch == nil {
		return
	}
	select {
	case app.redraw_ch <- struct{}{}:
	default:
	}
}

func (app *App) SetCopyFunc(fn CopyFunc) {
	if fn != nil {
		app.copy_fn = fn
	}
}

// SetHistoryPath points prompt history at a persisted file, loading any
// existing entries from it.
func (app *App) SetHistoryPath(path string) {
	app.history = NewInputHistory(path)
}

// InputHistory exposes the composer's prompt history for inspection and tests.
func (app *App) InputHistory() *InputHistory {
	return app.history
}

func (app *App) SetFocused(focused bool) {
	app.focused = focused
}

// CursorPosition returns the 1-based terminal (row, col) for the active
// composer cursor and reports whether the cursor should be visible.
func (app *App) CursorPosition() (int, int, bool) {
	visible := app.focused && app.engine.ActiveModal() == ""
	return max(1, app.cursor_row), max(1, app.cursor_col), visible
}

func (app *App) copyText(text string) error {
	if app.copy_fn == nil {
		return CopyToClipboard(text)
	}
	return app.copy_fn(text)
}

func (app *App) SetSize(width int, height int) {
	app.width = max(20, width)
	app.height = max(10, height)
}

func (app *App) Tick() {
	app.anim.Advance()
	app.tool_anim.Advance()
	// The picker stays open across a catalog refresh, so it re-reads the
	// model list on tick rather than only on open. SetModalModels is a no-op
	// when nothing changed, which is the common case.
	if app.engine.ActiveModal() == ModalModels {
		app.refreshModalModels()
	}
}

func (app *App) HandleMouse(ev MouseEvent) {
	switch ev.Kind {
	case "wheel_up":
		app.scroll_lines += 3
	case "wheel_down":
		app.scroll_lines = max(0, app.scroll_lines-3)
	case "press":
		app.dragging = true
		app.drag_start_col = ev.Col
		app.drag_start_row = ev.Row
	case "release":
		if !app.dragging {
			return
		}
		app.dragging = false
		if ev.Col == app.drag_start_col && ev.Row == app.drag_start_row {
			if app.todo_span.visible && ev.Row == app.todo_span.row &&
				ev.Col >= app.todo_span.start_col && ev.Col <= app.todo_span.end_col {
				app.openModal(ModalTasks)
				return
			}
			app.toggleAtRow(ev.Row)
			return
		}
		selected := ExtractSelection(
			app.last_plain,
			app.drag_start_col,
			app.drag_start_row,
			ev.Col,
			ev.Row,
		)
		if selected == "" {
			return
		}
		if err := app.copyText(selected); err != nil {
			app.notice = "copy failed: " + err.Error()
			return
		}
		app.notice = fmt.Sprintf("copied selection (%d chars)", len(selected))
	}
}

func (app *App) HandleKey(key KeyEvent) KeyAction {
	if key.Mouse != nil {
		app.HandleMouse(*key.Mouse)
		return ActionNone
	}
	switch key.Name {
	case "focus_in":
		app.focused = true
		return ActionNone
	case "focus_out":
		app.focused = false
		return ActionNone
	case "ctrl+q":
		return ActionQuit
	case "ctrl+c":
		return app.handleInterrupt()
	case "ctrl+z":
		return ActionSuspend
	}
	// Pressing any key means the user is back at the keyboard, so retire the
	// Ctrl+C hint before the key is dispatched.
	app.ctrl_c_warn = ""
	if active := app.engine.ActiveModal(); active != "" {
		app.handleModalKey(active, key)
		return ActionNone
	}
	return app.handleComposerKey(key)
}

// handleInterrupt implements Ctrl+C as an unwind: it dismisses the innermost
// thing the user can see, and only falls back to a quit hint when there is
// nothing left to dismiss.
func (app *App) handleInterrupt() KeyAction {
	if active := app.engine.ActiveModal(); active != "" {
		if active == ModalProfiles && app.profileWizardBack() {
			app.ctrl_c_warn = ""
			return ActionNone
		}
		app.closeModal()
		app.ctrl_c_warn = ""
		return ActionNone
	}
	if app.engine.Streaming() {
		app.notice = ""
		app.engine.Cancel()
		app.ctrl_c_warn = ""
		return ActionCancel
	}
	if items, _ := app.activeSuggestions(); app.composer.Value() != "" || len(items) > 0 {
		app.composer.Reset()
		app.picker_idx = 0
		app.notice = ""
		app.ctrl_c_warn = ""
		return ActionNone
	}
	app.ctrl_c_warn = ctrl_c_quit_warning
	app.notice = ""
	return ActionNone
}

// handleComposerKey dispatches printable keys into the composer.
func (app *App) handleComposerKey(key KeyEvent) KeyAction {
	if action, handled := app.handleComposerNamedKey(key.Name); handled {
		return action
	}
	if key.Rune != 0 {
		app.composer.Insert(key.Rune)
		app.picker_idx = 0
	}
	return ActionNone
}

// handleComposerNamedKey dispatches non-printable keys and reports whether the
// key was consumed so the caller can fall back to inserting a rune.
func (app *App) handleComposerNamedKey(name string) (KeyAction, bool) {
	switch name {
	case "esc":
		app.notice = ""
		app.engine.Cancel()
		return ActionCancel, true
	case "enter":
		return app.submitComposer(), true
	case "ctrl+d":
		if app.composer.Value() == "" {
			return ActionQuit, true
		}
		app.composer.Delete()
		return ActionNone, true
	case "ctrl+l":
		app.notice = ""
		return ActionNone, true
	case "alt+m":
		app.openModal(ModalModels)
		return ActionNone, true
	case "alt+c":
		app.startProfileWizard()
		return ActionNone, true
	case "alt+s":
		app.openModal(ModalSettings)
		return ActionNone, true
	case "alt+u":
		app.openModal(ModalUsage)
		return ActionNone, true
	case "ctrl+/", "alt+h":
		app.openModal(ModalHelp)
		return ActionNone, true
	case "ctrl+t":
		app.toggleTasksModal()
		return ActionNone, true
	case "ctrl+o":
		app.cycleProfile()
		return ActionNone, true
	case "ctrl+x":
		app.toggleAllDetails()
		return ActionNone, true
	}
	if action, handled := app.handleComposerEditKey(name); handled {
		return action, true
	}
	return ActionNone, false
}

// handleComposerEditKey handles cursor movement, kills, and panel scrolling.
func (app *App) handleComposerEditKey(name string) (KeyAction, bool) {
	switch name {
	case "ctrl+a":
		app.composer.MoveLineStart()
	case "ctrl+e":
		app.composer.MoveLineEnd()
	case "ctrl+b":
		app.composer.MoveLeft()
	case "ctrl+f":
		app.composer.MoveRight()
	case "alt+b":
		app.composer.MoveWordLeft()
	case "alt+f":
		app.composer.MoveWordRight()
	case "left":
		app.composer.MoveLeft()
	case "right":
		app.composer.MoveRight()
	case "up":
		app.moveUp()
	case "down":
		app.moveDown()
	case "ctrl+p":
		app.historyPrevious()
	case "ctrl+n":
		app.historyNext()
	case "tab":
		app.applyCompletion()
	case "backspace":
		app.composer.Backspace()
		app.picker_idx = 0
	case "delete":
		app.composer.Delete()
	case "pgup", "wheel_up":
		app.scroll_lines += 5
	case "pgdown", "wheel_down":
		app.scroll_lines = max(0, app.scroll_lines-5)
	case "ctrl+j", "alt+enter":
		app.composer.Insert('\n')
		app.picker_idx = 0
	default:
		return app.handleComposerKillKey(name)
	}
	return ActionNone, true
}

// handleComposerKillKey runs the readline kill/yank bindings against the kill
// buffer so the main edit switch stays short.
func (app *App) handleComposerKillKey(name string) (KeyAction, bool) {
	switch name {
	case "ctrl+u":
		app.kill_buffer = app.composer.KillToLineStart()
	case "ctrl+k":
		app.kill_buffer = app.composer.KillToLineEnd()
	case "ctrl+w":
		app.kill_buffer = app.composer.KillWordBackward()
	case "alt+backspace":
		app.kill_buffer = app.composer.KillWordBackwardWord()
	case "alt+d":
		app.kill_buffer = app.composer.KillWordForward()
	case "ctrl+y":
		app.yankKillBuffer()
	default:
		return ActionNone, false
	}
	return ActionNone, true
}

func (app *App) yankKillBuffer() {
	if app.kill_buffer == "" {
		return
	}
	app.composer.InsertString(app.kill_buffer)
	app.picker_idx = 0
}

// composerTextWidth mirrors the renderer's usable text width so soft wraps in
// the composer match what is drawn on screen.
func (app *App) composerTextWidth() int {
	chat_inner := max(8, app.width-2*chat_margin_cols)
	return max(4, chat_inner-2)
}

// moveUp prefers the active suggestion picker, then the previous wrapped
// composer row, then prompt history.
func (app *App) moveUp() {
	if items, _ := app.activeSuggestions(); len(items) > 0 {
		if app.picker_idx > 0 {
			app.picker_idx--
		}
		return
	}
	if app.composer.MoveVisualUp(app.composerTextWidth()) {
		return
	}
	app.historyPrevious()
}

// moveDown mirrors moveUp for newer prompts, restoring the draft at the end.
func (app *App) moveDown() {
	if items, _ := app.activeSuggestions(); len(items) > 0 {
		app.picker_idx++
		return
	}
	if app.composer.MoveVisualDown(app.composerTextWidth()) {
		return
	}
	app.historyNext()
}

func (app *App) historyPrevious() {
	entry, ok := app.history.Previous(app.composer.Value())
	if !ok {
		return
	}
	app.setComposerValue(entry)
}

func (app *App) historyNext() {
	entry, ok := app.history.Next()
	if !ok {
		return
	}
	app.setComposerValue(entry)
}

func (app *App) setComposerValue(value string) {
	app.composer.Reset()
	app.composer.InsertString(value)
	app.picker_idx = 0
}

func (app *App) submitComposer() KeyAction {
	prompt := strings.TrimSpace(app.composer.Value())
	if prompt == "" {
		return ActionNone
	}
	if strings.HasPrefix(prompt, "/") {
		app.composer.Reset()
		app.picker_idx = 0
		app.notice = app.executeSlashCommand(prompt)
		return ActionNone
	}
	app.history.Add(prompt)
	app.composer.Reset()
	app.picker_idx = 0
	// Submitting while a turn is running queues the prompt to steer that
	// turn: keep the animation and elapsed clock of the turn already going.
	if app.engine.QueuePrompt(prompt) {
		app.notice = queued_prompt_notice
		return ActionSubmit
	}
	app.notice = ""
	app.scroll_lines = 0
	app.turn_started = time.Now()
	app.anim.Reset()
	go func() {
		_ = app.engine.SendPrompt(context.Background(), prompt)
	}()
	return ActionSubmit
}

func (app *App) activeSuggestions() ([]string, string) {
	if query, _, ok := ActiveAtQuery(app.composer.Runes(), app.composer.Cursor()); ok {
		return FilterFiles(app.files_cache, query, mention_popup_max), "mention"
	}
	specs := FilterSlashCommands(app.composer.Value())
	if len(specs) == 0 {
		return nil, ""
	}
	items := make([]string, len(specs))
	for idx, spec := range specs {
		items[idx] = fmt.Sprintf("%-10s %s", spec.Name, spec.Description)
	}
	return items, "slash"
}

func (app *App) applyCompletion() {
	if query, start, ok := ActiveAtQuery(app.composer.Runes(), app.composer.Cursor()); ok {
		matches := FilterFiles(app.files_cache, query, mention_popup_max)
		if len(matches) == 0 {
			return
		}
		idx := min(app.picker_idx, len(matches)-1)
		app.composer.ReplaceRange(start, app.composer.Cursor(), "@"+matches[idx]+" ")
		app.picker_idx = 0
		return
	}
	specs := FilterSlashCommands(app.composer.Value())
	if len(specs) == 0 {
		return
	}
	idx := min(app.picker_idx, len(specs)-1)
	app.composer.Reset()
	app.composer.InsertString(specs[idx].Name + " ")
	app.picker_idx = 0
}

type frameGeometry struct {
	chat_width    int
	chat_inner    int
	chat_height   int
	anim_height   int
	popup_height  int
	composer_rows int
	composer_y    int
	status_height int
	frame         engine.LayoutFrame
}

func (app *App) computeGeometry(
	snap engine.StateSnapshot,
	popup_rows int,
	input_rows int,
) frameGeometry {
	app.frame_seq++
	chat_width := app.width
	chat_inner := max(8, chat_width-2*chat_margin_cols)
	anim_height := 0
	if snap.Streaming {
		// Always leave 1 blank gap row above the animation line.
		anim_height = 2
	}
	composer_height := 1 + input_rows
	reserved := status_bar_rows_height + composer_height + anim_height + popup_rows
	chat_height := max(3, app.height-reserved)
	composer_y := chat_height + anim_height + popup_rows

	rects := []engine.LayoutRect{
		{Name: "chat", X: 0, Y: 0, Width: uint32(chat_width), Height: uint32(chat_height)},
		{
			Name: "composer", X: 0, Y: uint32(composer_y),
			Width: uint32(chat_width), Height: uint32(composer_height),
		},
		{
			Name: "status_bar", X: 0, Y: uint32(app.height - status_bar_rows_height),
			Width: uint32(app.width), Height: uint32(status_bar_rows_height),
		},
	}
	if popup_rows > 0 {
		rects = append(rects, engine.LayoutRect{
			Name: "popup", X: uint32(chat_margin_cols), Y: uint32(chat_height + anim_height),
			Width: uint32(chat_inner), Height: uint32(popup_rows),
		})
	}
	if anim_height > 0 {
		rects = append(rects, engine.LayoutRect{
			Name: "animation", X: uint32(chat_margin_cols), Y: uint32(chat_height + 1),
			Width: uint32(chat_inner), Height: 1,
		})
	}
	return frameGeometry{
		chat_width:    chat_width,
		chat_inner:    chat_inner,
		chat_height:   chat_height,
		anim_height:   anim_height,
		popup_height:  popup_rows,
		composer_rows: input_rows,
		composer_y:    composer_y,
		status_height: status_bar_rows_height,
		frame: engine.LayoutFrame{
			Sequence: app.frame_seq,
			Width:    uint32(app.width),
			Height:   uint32(app.height),
			Rects:    rects,
		},
	}
}

func (app *App) RenderFrame() (string, engine.LayoutFrame) {
	rows, frame := app.RenderRows()
	return strings.Join(rows, "\r\n"), frame
}

func (app *App) RenderRows() ([]string, engine.LayoutFrame) {
	snap := app.engine.Snapshot()
	if app.notice == queued_prompt_notice && len(snap.QueuedPrompts) == 0 {
		app.notice = ""
	}
	suggestions, popup_kind := app.activeSuggestions()
	popup_rows := len(suggestions)
	if popup_rows == 0 && app.notice != "" {
		popup_rows = 1
	}
	visual_rows := app.composer.VisualRows(app.composerTextWidth())
	input_rows := min(max(1, len(visual_rows)), composer_input_rows_max)
	geom := app.computeGeometry(snap, popup_rows, input_rows)

	chat_lines := app.renderChatViewport(snap, geom.chat_width, geom.chat_inner, geom.chat_height)
	anim_lines := app.renderAnimLines(snap, geom.chat_width, geom.chat_inner)
	popup_lines := app.renderPopupLines(suggestions, popup_kind, geom.chat_width, geom.chat_inner)
	comp_lines := app.renderComposerLines(geom)

	body_rows := app.height - geom.status_height
	screen := make([]string, 0, app.height)
	screen = append(screen, chat_lines...)
	screen = append(screen, anim_lines...)
	screen = append(screen, popup_lines...)
	screen = append(screen, comp_lines...)
	for len(screen) < body_rows {
		screen = append(screen, strings.Repeat(" ", geom.chat_width))
	}
	screen = screen[:body_rows]
	screen = append(screen, app.renderStatusBar(snap))

	screen, modal_rect := app.renderModalOverlay(screen, snap)
	if modal_rect != nil {
		geom.frame.Rects = append(geom.frame.Rects, *modal_rect)
	}
	app.engine.SetLayoutFrame(geom.frame)

	plain := app.plain_cache.plainFor(screen)
	app.last_plain = plain
	return screen, geom.frame
}

func (app *App) renderPopupLines(
	suggestions []string,
	kind string,
	chat_width int,
	chat_inner int,
) []string {
	margin := strings.Repeat(" ", chat_margin_cols)
	if len(suggestions) == 0 {
		if app.notice == "" {
			return nil
		}
		msg := fgText(app.palette.AccentBright, truncatePlain(app.notice, chat_inner))
		return []string{fitVisible(margin+msg+margin, chat_width)}
	}
	selected := min(app.picker_idx, len(suggestions)-1)
	item_prefix := ""
	if kind == "mention" {
		item_prefix = "@"
	}
	rows := make([]string, len(suggestions))
	for idx, item := range suggestions {
		prefix := "  "
		fg := app.palette.Muted
		if idx == selected {
			prefix = "› "
			fg = app.palette.AccentBright
		}
		label := prefix + item_prefix + item
		trimmed := truncatePlain(label, chat_inner)
		rows[idx] = fitVisible(
			margin+fgBgText(fg, app.palette.Surface, padColumns(trimmed, chat_inner))+margin,
			chat_width,
		)
	}
	return rows
}

func (app *App) renderChatViewport(
	snap engine.StateSnapshot,
	chat_width int,
	chat_inner int,
	chat_height int,
) []string {
	content, keys := app.renderTranscriptLinesWithMeta(snap, chat_inner)
	total := len(content)
	max_scroll := max(0, total-chat_height)
	if app.scroll_lines > max_scroll {
		app.scroll_lines = max_scroll
	}
	end := total - app.scroll_lines
	start := max(0, end-chat_height)
	visible := content[start:end]

	margin := strings.Repeat(" ", chat_margin_cols)
	rows := make([]string, 0, chat_height)
	var spans []subagentRowSpan
	for idx, line := range visible {
		rows = append(rows, fitVisible(margin+line+margin, chat_width))
		key := keys[start+idx]
		if key == "" {
			continue
		}
		if len(spans) > 0 && spans[len(spans)-1].Key == key &&
			spans[len(spans)-1].EndRow == idx-1 {
			spans[len(spans)-1].EndRow = idx
		} else {
			spans = append(spans, subagentRowSpan{Key: key, StartRow: idx, EndRow: idx})
		}
	}
	app.subagent_spans = spans
	for len(rows) < chat_height {
		rows = append(rows, strings.Repeat(" ", chat_width))
	}
	return rows
}

func (app *App) renderTranscriptLines(snap engine.StateSnapshot, inner_width int) []string {
	lines, _ := app.renderTranscriptLinesWithMeta(snap, inner_width)
	return lines
}

func (app *App) renderTranscriptLinesWithMeta(
	snap engine.StateSnapshot,
	inner_width int,
) ([]string, []string) {
	lines, keys, prev_kind := app.appendEntryLines(
		snap.Session.Entries, inner_width, snap.TranscriptRev,
	)
	appendLines := func(rendered []string, key string) {
		lines = append(lines, rendered...)
		for range rendered {
			keys = append(keys, key)
		}
	}
	if snap.LiveThinking != "" {
		if len(lines) > 0 {
			lines = append(lines, "")
			keys = append(keys, "")
		}
		appendLines(app.renderSurfaceBox(
			"",
			snap.LiveThinking,
			inner_width,
			thinking_box_rows_max,
		), "")
		prev_kind = ""
	}
	for _, tool := range snap.ActiveTools {
		if len(lines) > 0 && prev_kind != engine.EntryTool {
			lines = append(lines, "")
			keys = append(keys, "")
		}
		rendered, key := app.renderActiveToolWithKey(tool, inner_width)
		appendLines(rendered, key)
		prev_kind = engine.EntryTool
	}
	if snap.LiveContent != "" {
		if len(lines) > 0 {
			lines = append(lines, "")
			keys = append(keys, "")
		}
		appendLines(app.markdown.RenderLive(snap.LiveContent, inner_width), "")
	}
	for _, queued := range snap.QueuedPrompts {
		if len(lines) > 0 {
			lines = append(lines, "")
			keys = append(keys, "")
		}
		appendLines(app.renderQueuedPrompt(queued, inner_width), "")
	}
	if snap.LastError != "" {
		if len(lines) > 0 {
			lines = append(lines, "")
			keys = append(keys, "")
		}
		appendLines([]string{fgText(app.palette.Failure, "error: "+snap.LastError)}, "")
	}
	return lines, keys
}

// appendEntryLines renders transcript entries, keeping consecutive tool entries
// single-spaced while separating other blocks with one blank row. It returns
// the kind of the last entry that actually rendered so the sections appended
// after the transcript keep the same spacing rule.
//
// The join of the per-entry rows is memoised in the cache, so a frame where no
// entry changed does not rebuild it: see entryRowCache.transcriptRows. rev is
// the engine's transcript revision, which lets that check be a comparison of
// scalars instead of one of every entry.
func (app *App) appendEntryLines(
	entries []engine.Entry,
	inner_width int,
	rev uint64,
) ([]string, []string, engine.EntryKind) {
	app.transcript_cache.truncate(len(entries))
	app.transcript_cache.reserve(len(entries))
	return app.transcript_cache.transcriptRows(app, entries, inner_width, rev)
}

// renderToolEntry draws a finished tool call: one summary row, its diff
// preview, and - when the row is expanded - what the tool actually returned.
// The result is shown through the same surface box as the live echo of a
// running command, so expanding a row does not change its shape.
func (app *App) renderToolEntry(entry engine.Entry, inner_width int) []string {
	icon := fgText(app.palette.Success, "✓")
	if entry.IsError {
		icon = fgText(app.palette.Failure, "✗")
	}
	stats := app.renderDiffStats(entry.Diff)
	summary_cols := min(inner_width-3, tool_summary_cols_max) - visibleWidth(stats)
	summary := truncatePlain(entry.Summary, max(1, summary_cols))
	out := []string{icon + " " + fgText(app.palette.Muted, summary) + stats}
	if entry.Diff != "" {
		diff_lines := app.diffPreviewLines(
			entry.Diff, max(8, inner_width-2), tool_preview_rows_max, false,
		)
		for _, dl := range diff_lines {
			out = append(out, " "+dl)
		}
	}
	if !app.isExpanded(entryExpandKey(entry)) || strings.TrimSpace(entry.Content) == "" {
		return out
	}
	return append(out, app.renderSurfaceBox(
		"",
		engine.SanitizeToolOutput(entry.Content),
		inner_width,
		tool_output_rows_max,
	)...)
}

// entryExpandKey names a clickable transcript block in the shared expansion
// map. A subagent and a tool entry scope their keys differently so a click on
// one never toggles the other.
func entryExpandKey(entry engine.Entry) string {
	if entry.Kind == engine.EntrySubagent {
		return subagentKey(entry.ToolCallID, entry.Summary)
	}
	if entry.ToolCallID != "" {
		return tool_expand_prefix + entry.ToolCallID
	}
	return tool_expand_prefix + entry.Summary
}

func (app *App) renderEntry(entry engine.Entry, inner_width int) []string {
	switch entry.Kind {
	case engine.EntryUser:
		header := boldFgText(app.palette.AccentBright, "> ")
		var body []string
		for line := range strings.SplitSeq(entry.Content, "\n") {
			body = append(body, wrapPlain(strings.TrimSuffix(line, "\r"), max(8, inner_width-2))...)
		}
		out := make([]string, len(body))
		for idx, line := range body {
			if idx == 0 {
				out[idx] = header + fgText(app.palette.Text, line)
			} else {
				out[idx] = "  " + fgText(app.palette.Text, line)
			}
		}
		return out
	case engine.EntryAssistant:
		var out []string
		// Retain thinking blocks in history so layout never jumps on completion.
		if entry.Thinking != "" {
			out = append(out, app.renderSurfaceBox(
				"",
				entry.Thinking,
				inner_width,
				thinking_box_rows_max,
			)...)
			out = append(out, "")
		}
		if entry.Content != "" {
			out = append(out, app.markdown.Render(entry.Content, inner_width)...)
		}
		return out
	case engine.EntryTool:
		return app.renderToolEntry(entry, inner_width)
	case engine.EntrySubagent:
		lines, _ := app.renderSubagentBlock(
			entry.ToolCallID, entry.Label, entry.Access, entry.Task, entry.Summary,
			entry.Content, entry.Children, entry.Running, entry.IsError, inner_width,
			entry.ContextTokens,
		)
		return lines
	case engine.EntryVerify:
		return app.renderVerifyEntry(entry, inner_width)
	default:
		return nil
	}
}

func (app *App) renderActiveToolWithKey(
	tool engine.ToolActivity,
	inner_width int,
) ([]string, string) {
	if tool.Name == "delegate_subagent" || tool.Label != "" {
		return app.renderSubagentBlock(
			tool.ID, tool.Label, tool.Access, tool.Task, tool.Summary,
			"", tool.Children, tool.Status == engine.ToolRunning,
			tool.Status == engine.ToolFailed, inner_width, tool.ContextTokens,
		)
	}
	return app.renderActiveTool(tool, inner_width), ""
}

// renderQueuedPrompt shows a prompt waiting behind the running turn so the
// user can see what will be folded in next, dimmed and prefixed to mark it
// as not yet part of the conversation.
func (app *App) renderQueuedPrompt(prompt string, inner_width int) []string {
	header := fgText(app.palette.AccentDim, "↳ queued")
	body := wrapPlain(prompt, max(8, inner_width-2))
	out := make([]string, 0, len(body)+1)
	out = append(out, header)
	for _, line := range body {
		out = append(out, "  "+fgText(app.palette.Dim, line))
	}
	return out
}

func (app *App) renderActiveTool(tool engine.ToolActivity, inner_width int) []string {
	var icon string
	switch tool.Status {
	case engine.ToolDone:
		icon = fgText(app.palette.Success, "✓")
	case engine.ToolFailed:
		icon = fgText(app.palette.Failure, "✗")
	default:
		glyph, color := app.tool_anim.ToolGlyph()
		icon = fgText(color, string(glyph))
	}
	summary := truncatePlain(tool.Summary, min(inner_width-3, tool_summary_cols_max))
	lines := []string{icon + " " + fgText(app.palette.Text, summary)}
	if tool.Status == engine.ToolRunning {
		if tool.Diff != "" {
			// A running tool previews the tail: the rows it just wrote.
			diff_lines := app.diffPreviewLines(
				tool.Diff, max(8, inner_width-2), tool_preview_rows_max, true,
			)
			for _, dl := range diff_lines {
				lines = append(lines, " "+dl)
			}
		} else if tool.Preview != "" {
			lines = append(lines, app.renderSurfaceBox(
				tool.Name,
				tool.Preview,
				inner_width,
				tool_preview_rows_max,
			)...)
		}
	}
	return lines
}

func subagentKey(call_id string, summary string) string {
	if call_id != "" {
		return call_id
	}
	return summary
}

// isExpanded reports whether a clickable transcript block is showing its
// details. Subagent blocks key on their call id directly, tool results on
// their prefixed key, and both live in one map because a click only ever has a
// rendered row to go on.
func (app *App) isExpanded(key string) bool {
	return app.subagent_expanded[key]
}

func (app *App) toggleAtRow(row int) {
	for _, span := range app.subagent_spans {
		if row >= span.StartRow && row <= span.EndRow {
			app.setExpanded(span.Key, !app.subagent_expanded[span.Key])
			return
		}
	}
}

// setExpanded is the only writer of an expansion state. It bumps expansion_rev
// so the row cache knows the memoised join no longer matches: expansion is app
// state, so no engine revision can see it move.
func (app *App) setExpanded(key string, expanded bool) {
	app.subagent_expanded[key] = expanded
	app.expansion_rev++
}

// toggleAllDetails expands or collapses every block that has details to show:
// subagents (child tool calls and diffs) and finished tool results (their
// output). One key press covers both so the user does not have to click each
// row of a long turn.
func (app *App) toggleAllDetails() {
	app.toggleDetails(expandableKeys(app.engine.Snapshot()))
}

// expandableKeys names every transcript block that can be opened, in document
// order, so a toggle-all covers exactly what a click could reach.
func expandableKeys(snap engine.StateSnapshot) []string {
	var keys []string
	for _, entry := range snap.Session.Entries {
		if entry.Kind == engine.EntrySubagent ||
			(entry.Kind == engine.EntryTool && strings.TrimSpace(entry.Content) != "") {
			keys = append(keys, entryExpandKey(entry))
		}
	}
	for _, tool := range snap.ActiveTools {
		if tool.Name == "delegate_subagent" || tool.Label != "" {
			keys = append(keys, subagentKey(tool.ID, tool.Summary))
		}
	}
	return keys
}

// toggleDetails opens every key when any of them is closed, and closes them all
// otherwise, so one press never leaves a half-expanded view behind.
func (app *App) toggleDetails(keys []string) {
	if len(keys) == 0 {
		return
	}
	expand_all := false
	for _, key := range keys {
		if !app.subagent_expanded[key] {
			expand_all = true
			break
		}
	}
	for _, key := range keys {
		app.setExpanded(key, expand_all)
	}
}

// diffPreviewLines renders a bounded diff preview. The header rows are left in
// the input rather than stripped here: RenderDiffLines reads the path off
// `+++ b/<path>` to pick the chroma lexer, and does not draw the header, so
// stripping them at this layer silently turned every diff monochrome.
//
// The bound is applied inside the renderer rather than by slicing its output.
// A collapsed row shows a handful of rows of a diff that is routinely hundreds
// long, so slicing rendered the rest for nothing: that was 87% of the time a
// frame took on a long session. keep_tail selects the most recently written
// rows instead of the diff's opening ones.
func (app *App) diffPreviewLines(
	diff string,
	width int,
	max_rows int,
	keep_tail bool,
) []string {
	return RenderDiffPreview(diff, width, app.palette, max_rows, keep_tail)
}

func (app *App) renderDiffStats(diff string) string {
	if diff == "" {
		return ""
	}
	added, removed := 0, 0
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		case strings.HasPrefix(line, "+"):
			added++
		case strings.HasPrefix(line, "-"):
			removed++
		}
	}
	if added == 0 && removed == 0 {
		return ""
	}
	return fmt.Sprintf(" (%s %s)",
		fgText(app.palette.DiffAdd, fmt.Sprintf("+%d", added)),
		fgText(app.palette.DiffRemove, fmt.Sprintf("-%d", removed)))
}

func (app *App) subagentIcon(running bool, is_error bool) string {
	switch {
	case running:
		glyph, color := app.tool_anim.ToolGlyph()
		return fgText(color, string(glyph))
	case is_error:
		return fgText(app.palette.Failure, "✗")
	default:
		return fgText(app.palette.Success, "✓")
	}
}

// contextWarnColor returns the colour a context readout should use: yellow
// once usage passes engine.ContextWarnTokens, fallback otherwise.
func (app *App) contextWarnColor(over bool, fallback rgbColor) rgbColor {
	if over {
		return app.palette.Warning
	}
	return fallback
}

// subagentUsageSuffix renders the bracketed context-usage tail of a subagent
// title, or "" when no usage has been reported yet. It turns yellow past the
// warn threshold, matching the status bar.
func (app *App) subagentUsageSuffix(tokens uint64) string {
	if tokens == 0 {
		return ""
	}
	color := app.contextWarnColor(tokens > engine.ContextWarnTokens, app.palette.Dim)
	return fgText(color, " ["+formatTokens(tokens)+"]")
}

func (app *App) subagentTitle(label string, access string, summary string) string {
	label = strings.TrimSpace(label)
	access = strings.TrimSpace(access)
	if label == "" {
		if summary != "" && summary != "delegate_subagent" {
			return summary
		}
		return "Subagent"
	}
	if access == "" {
		return "Create Subagent → " + label
	}
	return fmt.Sprintf("Create Subagent → %s (%s)", label, access)
}

// subagentTitleLine builds the block header: the plain title plus its bracketed
// context usage, which sits outside the bold so the yellow warn state reads as
// a state marker rather than as part of the name.
func (app *App) subagentTitleLine(
	title string,
	context_tokens uint64,
) string {
	return boldFgText(app.palette.AccentBright, title) +
		app.subagentUsageSuffix(context_tokens)
}

func (app *App) renderSubagentBlock(
	call_id string,
	label string,
	access string,
	task string,
	summary string,
	report string,
	children []engine.Entry,
	running bool,
	is_error bool,
	inner_width int,
	context_tokens uint64,
) ([]string, string) {
	key := subagentKey(call_id, summary)
	icon := app.subagentIcon(running, is_error)
	title := app.subagentTitle(label, access, summary)
	lines := []string{icon + " " + app.subagentTitleLine(title, context_tokens)}
	if task != "" {
		lines = append(lines, fgText(app.palette.Dim, "│  ")+
			boldFgText(app.palette.Muted, "Task: ")+
			fgText(app.palette.Text, truncatePlain(task, max(8, inner_width-8))))
	}
	expanded := app.isExpanded(key)
	has_report := !running && strings.TrimSpace(report) != ""
	child_lines := app.renderSubagentChildren(children, expanded, has_report, inner_width)
	lines = append(lines, child_lines...)
	if has_report {
		lines = append(lines, app.renderSubagentReport(report, is_error, inner_width)...)
	}
	return lines, key
}

func (app *App) renderSubagentChildren(
	children []engine.Entry,
	expanded bool,
	has_report bool,
	inner_width int,
) []string {
	if len(children) == 0 {
		return nil
	}
	var lines []string
	hidden := 0
	if len(children) > nested_tools_max_collapsed && !expanded {
		hidden = len(children) - nested_tools_max_collapsed
		children = children[len(children)-nested_tools_max_collapsed:]
	}
	if hidden > 0 {
		lines = append(lines, fgText(app.palette.Dim,
			fmt.Sprintf("├─ … %d earlier tool calls", hidden)))
	}
	for idx, child := range children {
		last := idx == len(children)-1 && !has_report
		branch := "├─ "
		cont := "│  "
		if last {
			branch = "└─ "
			cont = "   "
		}
		summary := truncatePlain(child.Summary, max(8, inner_width-6))
		row := fgText(app.palette.Dim, branch) + app.childStatusIcon(child) + " " +
			fgText(app.palette.Text, summary) + app.renderDiffStats(child.Diff)
		lines = append(lines, row)
		if expanded && child.Diff != "" {
			diff_lines := app.diffPreviewLines(
				child.Diff,
				max(8, inner_width-5),
				nested_diff_preview_rows_max,
				false,
			)
			for _, dl := range diff_lines {
				lines = append(lines, fgText(app.palette.Dim, cont)+dl)
			}
		}
	}
	return lines
}

func (app *App) childStatusIcon(child engine.Entry) string {
	if child.Running {
		glyph, color := app.tool_anim.ToolGlyph()
		return fgText(color, string(glyph))
	}
	if child.IsError {
		return fgText(app.palette.Failure, "✗")
	}
	return fgText(app.palette.Success, "✓")
}

func (app *App) renderSubagentReport(report string, is_error bool, inner_width int) []string {
	icon := fgText(app.palette.Success, "✓")
	if is_error {
		icon = fgText(app.palette.Failure, "✗")
	}
	lines := []string{
		fgText(app.palette.Dim, "└─ ") + icon + " " +
			boldFgText(app.palette.Muted, "Subagent report:"),
	}
	body := app.markdown.Render(report, max(8, inner_width-3))
	if len(body) > subagent_report_rows_max {
		body = body[:subagent_report_rows_max]
	}
	for _, line := range body {
		lines = append(lines, fgText(app.palette.Dim, "   ")+line)
	}
	return lines
}

// renderSurfaceBox adds a 1-column non-gray margin on left and right sides
// so thinking and preview boxes sit cleanly inset from terminal edges.
func (app *App) renderSurfaceBox(
	label string,
	text string,
	inner_width int,
	max_rows int,
) []string {
	return app.renderSurfaceBoxStyled(
		label,
		text,
		inner_width,
		max_rows,
		app.palette.Muted,
		app.palette.AccentDim,
	)
}

// boxRows clips wrapped rows to max_rows, keeping the newest rows and naming
// what was dropped. A silent clip reads as a complete result: a long failure
// that ends a screenful too late would look like it said nothing. The hint
// takes a row from the budget so a clipped box never grows past max_rows.
func boxRows(wrapped []string, max_rows int, hint string) []string {
	if len(wrapped) <= max_rows || max_rows < 2 {
		return wrapped
	}
	keep := max_rows - 1
	cut := len(wrapped) - keep
	return append([]string{
		fmt.Sprintf("… %d more %s above", cut, hint),
	}, wrapped[cut:]...)
}

// renderSurfaceBoxStyled is renderSurfaceBox with explicit body and header
// colours so a box can carry a state (a handoff, say) instead of reading as
// neutral chrome.
func (app *App) renderSurfaceBoxStyled(
	label string,
	text string,
	inner_width int,
	max_rows int,
	body rgbColor,
	header_fg rgbColor,
) []string {
	box_width := max(8, inner_width-2)
	raw_lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var wrapped []string
	for _, raw := range raw_lines {
		wrapped = append(wrapped, wrapPlain(raw, max(4, box_width-2))...)
	}
	wrapped = boxRows(wrapped, max_rows, "lines")
	rows := make([]string, 0, len(wrapped)+1)
	if label != "" {
		header := padColumns(truncatePlain(" "+label+" ", box_width), box_width)
		rows = append(rows, " "+fgBgText(
			header_fg,
			app.palette.Surface,
			header,
		)+" ")
	}
	for _, line := range wrapped {
		padded := padColumns(" "+truncatePlain(line, max(4, box_width-2)), box_width)
		rows = append(rows, " "+fgBgText(
			body,
			app.palette.Surface,
			padded,
		)+" ")
	}
	return rows
}

func (app *App) renderAnimLines(
	snap engine.StateSnapshot,
	chat_width int,
	chat_inner int,
) []string {
	if !snap.Streaming {
		return nil
	}
	elapsed := time.Since(app.turn_started)
	if app.turn_started.IsZero() {
		elapsed = 0
	}
	app.anim.SetLabel(animLabelFor(snap))
	margin := strings.Repeat(" ", chat_margin_cols)
	anim_line := fitVisible(app.anim.Render(elapsed), chat_inner)
	return []string{
		strings.Repeat(" ", chat_width),
		fitVisible(margin+anim_line+margin, chat_width),
	}
}

// animLabelFor names what the turn is doing right now, or "" when the spinner
// alone says it: the spinner is on screen for the whole turn, including while
// the answer streams or the provider has not sent anything yet, and calling
// every one of those moments "Thinking" tells the user something untrue.
func animLabelFor(snap engine.StateSnapshot) string {
	if len(snap.ActiveTools) > 0 {
		return anim_label_running
	}
	if snap.LiveThinking != "" && snap.LiveContent == "" {
		return anim_label_thinking
	}
	return ""
}

func (app *App) renderComposerLines(geom frameGeometry) []string {
	margin := strings.Repeat(" ", chat_margin_cols)
	divider := fgText(app.palette.AccentDim, strings.Repeat("─", geom.chat_inner))
	out := make([]string, 0, 1+geom.composer_rows)
	out = append(out, fitVisible(margin+divider+margin, geom.chat_width))

	max_text_cols := max(4, geom.chat_inner-2)
	if app.composer.Value() == "" {
		placeholder := fgText(app.palette.Dim, truncatePlain("Ask Hex...", max_text_cols))
		prefix := boldFgText(app.palette.Accent, "› ")
		out = append(out, fitVisible(margin+prefix+placeholder+margin, geom.chat_width))
		app.cursor_row = geom.composer_y + 2
		app.cursor_col = chat_margin_cols + 3
		return out
	}

	rows := app.composer.VisualRows(max_text_cols)
	cur_row, cur_col := app.composer.VisualCursor(rows)
	start_row := 0
	if cur_row >= geom.composer_rows {
		start_row = cur_row - geom.composer_rows + 1
	}
	runes := app.composer.Runes()
	for row := range geom.composer_rows {
		row_idx := start_row + row
		prefix := "  "
		if row_idx == 0 {
			prefix = boldFgText(app.palette.Accent, "› ")
		}
		text := ""
		if row_idx < len(rows) {
			text = fgText(app.palette.Text, string(runes[rows[row_idx].start:rows[row_idx].end]))
		}
		out = append(out, fitVisible(margin+prefix+text+margin, geom.chat_width))
	}

	visible_row := max(0, min(cur_row-start_row, geom.composer_rows-1))
	app.cursor_row = geom.composer_y + 2 + visible_row
	app.cursor_col = chat_margin_cols + 3 + min(cur_col, max_text_cols)
	return out
}

func (app *App) renderStatusBar(snap engine.StateSnapshot) string {
	app.todo_span = todoRowSpan{}
	if app.ctrl_c_warn != "" {
		return app.renderCtrlCWarningBar()
	}
	inner := max(8, app.width-2*chat_margin_cols)
	margin := strings.Repeat(" ", chat_margin_cols)
	right := fmt.Sprintf("(%s) %s", snap.Session.Provider, snap.Session.Model)
	if snap.Session.Provider == "" {
		right = snap.Session.Model
	}
	right_len := visibleWidth(right)
	avail_left := inner - right_len - 2
	if avail_left <= 0 {
		trimmed := fgText(app.palette.Dim, truncatePlain(right, inner))
		return fitVisible(margin+trimmed+margin, app.width)
	}
	indicator := todoIndicatorText(snap.Session.Todos)
	indicator_cols := visibleWidth(indicator)
	// The todo indicator leads the row so its click target stays put while the
	// readout shrinks, and yields when no readout would survive.
	show_indicator := indicator_cols > 0 && avail_left > indicator_cols+2
	prefix := ""
	left_cols := avail_left
	if show_indicator {
		prefix = fgText(app.palette.Accent, indicator) + "  "
		left_cols -= indicator_cols + 2
		app.todo_span = todoRowSpan{
			visible:   true,
			row:       app.height - status_bar_rows_height,
			start_col: chat_margin_cols,
			end_col:   chat_margin_cols + indicator_cols - 1,
		}
	}
	const compaction_warning = "Context compacted"
	if snap.Session.ReplayStart > 0 && left_cols > visibleWidth(compaction_warning)+2 {
		prefix += fgText(app.palette.Accent, compaction_warning) + "  "
		left_cols -= visibleWidth(compaction_warning) + 2
	}
	if badge := handoffBadgeText(snap.LastVerify); badge != "" &&
		left_cols > visibleWidth(badge)+3 {
		prefix += fgText(app.palette.Success, badge) + "  "
		left_cols -= visibleWidth(badge) + 2
	}
	left_fit := app.statusLeftLine(snap, left_cols)
	gap := max(1, inner-visibleWidth(prefix)-visibleWidth(left_fit)-right_len)
	bar := prefix +
		left_fit +
		strings.Repeat(" ", gap) +
		fgText(app.palette.Accent, right)
	return fitVisible(margin+bar+margin, app.width)
}

// todoIndicatorText renders the status bar's todo summary, or "" when the
// session has no tasks.
func todoIndicatorText(todos []engine.TodoItem) string {
	if len(todos) == 0 {
		return ""
	}
	completed := uint32(0)
	in_progress := false
	for _, todo := range todos {
		switch todo.Status {
		case "completed", "done":
			completed++
		case "in_progress":
			in_progress = true
		}
	}
	marker := "○"
	if in_progress {
		marker = "◐"
	}
	if completed == uint32(len(todos)) {
		marker = "●"
	}
	return fmt.Sprintf("%s %d/%d todos", marker, completed, uint32(len(todos)))
}

// handoffBadgeText renders the status-bar badge for a completed over-budget
// block: the last post-turn verify came back with only the budget diagnostic,
// so the block was handed off and the turn stopped awaiting review.
func handoffBadgeText(report *verify.Report) string {
	if report == nil || !report.HandoffOnly() {
		return ""
	}
	return fmt.Sprintf("⏹ %d lines", report.AddedNonBlankLines)
}

// renderVerifyEntry styles a handoff entry differently from a normal verify
// entry. A handoff closes a completed block, so it gets its own header row
// (chip, dim rule, and the added-line count against the budget), a blank row
// separating that header from the body, and a quiet body in the normal text
// colour: the block is over budget, not broken, and green everywhere read as
// neither. The instruction sentence addressed to the agent is not shown — the
// entry's content still carries it to the model.
func (app *App) renderVerifyEntry(entry engine.Entry, inner_width int) []string {
	if entry.Handoff {
		return app.renderHandoffBox(entry, inner_width)
	}
	return app.renderSurfaceBox("verify", entry.Content, inner_width, thinking_box_rows_max)
}

// renderHandoffBox draws the handoff box: a header row with the chip, a faint
// rule and the count, one blank row, then the summary and diagnostics. The
// rule is dim rather than accent so it separates the row without competing
// with the chip; the blank row keeps the body off the header even when the
// body wraps to the row budget.
func (app *App) renderHandoffBox(entry engine.Entry, inner_width int) []string {
	box_width := max(8, inner_width-2)
	rows := []string{app.handoffHeaderRow(entry, box_width)}
	rows = append(rows, app.handoffBodyRows(entry.Content, box_width)...)
	padded := make([]string, 0, len(rows))
	for _, row := range rows {
		padded = append(padded, " "+fgBgText(
			app.palette.Text,
			app.palette.Surface,
			padColumns(row, box_width),
		)+" ")
	}
	return padded
}

// handoffHeaderRow builds the styled header: the bold chip, a dim rule filling
// the gap, and the muted "412 of 300 lines" count on the right. When the box is
// too narrow for both the chip and the rule, the count is dropped rather than
// clipped so the chip always reads whole.
func (app *App) handoffHeaderRow(entry engine.Entry, box_width int) string {
	chip := boldFgText(app.palette.AccentBright, handoff_chip)
	count := ""
	if entry.AddedLinesMax > 0 {
		count = fmt.Sprintf("%d of %d lines", entry.AddedLines, entry.AddedLinesMax)
	}
	count_cols := visibleWidth(count)
	if count_cols > 0 {
		count_cols += 1
	}
	rule_cols := box_width - visibleWidth(handoff_chip) - count_cols - 1
	if rule_cols < 1 {
		return chip
	}
	header := chip + fgText(app.palette.Dim, strings.Repeat("─", rule_cols))
	if count != "" {
		header += fgText(app.palette.Muted, " "+count+" ")
	}
	return header
}

// handoffBodyRows renders the handoff box's body: the user-facing summary, a
// blank row, then the diagnostics with the agent-directed instruction sentence
// stripped. Rows are clipped to the box's row budget the same way every other
// surface box is, so a wide body cannot push the transcript off screen.
func (app *App) handoffBodyRows(content string, box_width int) []string {
	inner_cols := max(4, box_width-2)
	summary := wrapPlain(handoff_summary, inner_cols)
	rows := make([]string, 0, 2+len(summary))
	for _, raw := range summary {
		rows = append(rows, fgText(app.palette.Dim, " "+raw))
	}
	// The summary and the gap under it are what make the box read as a handoff
	// rather than a wall of diagnostics, so a long body is clipped below them
	// instead of eating them.
	head := append(rows, "")
	tail := make([]string, 0, 4)
	for _, raw := range wrapPlain(stripHandoffInstruction(content), inner_cols) {
		tail = append(tail, fgText(app.palette.Text, " "+raw))
	}
	return append(head, boxRows(tail, thinking_box_rows_max-len(head), "lines")...)
}

// stripHandoffInstruction drops the sentence the engine appends for the agent
// ("Stop here: hand off …") so the transcript shows the finding, not the
// instruction the model was given.
func stripHandoffInstruction(content string) string {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "The reviewable block is over budget"):
			continue
		case strings.HasPrefix(line, "Stop here:"):
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// renderCtrlCWarningBar takes over the status bar row so the quit hint reads as
// a transient warning instead of competing with the cwd/token readout.
func (app *App) renderCtrlCWarningBar() string {
	inner := max(8, app.width-2*chat_margin_cols)
	text := padColumns(truncatePlain(app.ctrl_c_warn, inner), inner)
	row := fgBgText(
		app.palette.Text,
		app.palette.Failure,
		text,
	)
	margin := strings.Repeat(" ", chat_margin_cols)
	return fitVisible(margin+row+margin, app.width)
}

// statusLeftText splits the status bar's left readout into its cwd prefix and
// its context readout, plus whether the readout is past the warn threshold.
// Returning segments rather than one string lets the token count carry its own
// colour without a second pass over ANSI escape codes.
func statusLeftText(snap engine.StateSnapshot, home_dir string, git_branch string) (
	cwd string, stats string, warn bool,
) {
	cwd = formatCwd(snap.Session.WorkDir, home_dir)
	if git_branch != "" {
		if cwd == "" {
			cwd = "(" + git_branch + ")"
		} else {
			cwd += " (" + git_branch + ")"
		}
	}
	stats = fmt.Sprintf(
		"%s / %s",
		formatTokens(snap.Session.Usage.ContextTokens),
		formatTokens(snap.Session.Usage.ContextWindow),
	)
	return cwd, stats, snap.Session.Usage.ContextTokens > engine.ContextWarnTokens
}

// statusLeftLine renders the left readout clipped to cols terminal columns: the
// cwd in dim and the context readout in dim or, past the warn threshold, in
// yellow. The token count gets the budget first — a clipped cwd still says where
// the session is, while a clipped readout could hide that it is over.
func (app *App) statusLeftLine(snap engine.StateSnapshot, cols int) string {
	cwd, stats, warn := statusLeftText(snap, app.home_dir, app.git_branch)
	sep := "  "
	if cwd == "" {
		sep = ""
	}
	if cols <= visibleWidth(stats)+visibleWidth(sep) {
		cwd, sep = "", ""
	} else if cols < visibleWidth(cwd)+visibleWidth(sep)+visibleWidth(stats) {
		cwd = truncatePlain(cwd, cols-visibleWidth(sep)-visibleWidth(stats))
	}
	if cols < visibleWidth(stats) {
		stats = truncatePlain(stats, cols)
	}
	return fgText(app.palette.Dim, cwd) +
		fgText(app.palette.Dim, sep) +
		fgText(app.contextWarnColor(warn, app.palette.Dim), stats)
}

func formatTokens(count uint64) string {
	if count == 0 {
		return "0"
	}
	if count < 1000 {
		return fmt.Sprintf("%d", count)
	}
	return fmt.Sprintf("%.1fk", float64(count)/status_tokens_unit)
}

func formatCwd(cwd string, home string) string {
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return ""
	}
	if home != "" {
		if rel, err := filepath.Rel(home, trimmed); err == nil &&
			!strings.HasPrefix(rel, "..") {
			if rel == "." {
				return "~"
			}
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return trimmed
}

func detectGitBranch(work_dir string) string {
	if strings.TrimSpace(work_dir) == "" {
		return ""
	}
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = work_dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
