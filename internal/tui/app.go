package tui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"hex/internal/engine"
)

const (
	thinking_box_rows_max  int     = 8
	tool_preview_rows_max  int     = 8
	tool_summary_cols_max  int     = 72
	sidebar_width_default  int     = 28
	sidebar_min_total_cols int     = 80
	composer_rows_height   int     = 2
	status_bar_rows_height int     = 1
	status_tokens_unit     float64 = 1000.0
)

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
	engine         *engine.Engine
	palette        Palette
	markdown       *MarkdownRenderer
	anim           *SparkAnim
	composer       Composer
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
}

func NewApp(eng *engine.Engine, accent string) *App {
	palette := PaletteFor(accent)
	home_dir, _ := os.UserHomeDir()
	work_dir := eng.Snapshot().Session.WorkDir
	return &App{
		engine:      eng,
		palette:     palette,
		markdown:    NewMarkdownRenderer(palette),
		anim:        NewSparkAnim(uint64(time.Now().UnixNano()), accent),
		width:       100,
		height:      32,
		git_branch:  detectGitBranch(work_dir),
		home_dir:    home_dir,
		copy_fn:     CopyToClipboard,
		files_cache: ScanWorkspaceFiles(work_dir),
	}
}

func (app *App) SetCopyFunc(fn CopyFunc) {
	if fn != nil {
		app.copy_fn = fn
	}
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
	case "ctrl+c", "ctrl+q":
		return ActionQuit
	case "ctrl+z":
		return ActionSuspend
	case "esc":
		app.notice = ""
		app.engine.Cancel()
		return ActionCancel
	case "ctrl+o":
		_, _ = app.engine.DispatchCommand(context.Background(), engine.Command{
			Action: "toggle_sidebar",
		})
	case "ctrl+a":
		app.composer.MoveLineStart()
	case "ctrl+e":
		app.composer.MoveLineEnd()
	case "ctrl+u":
		app.composer.ClearLine()
	case "left":
		app.composer.MoveLeft()
	case "right":
		app.composer.MoveRight()
	case "up":
		if app.picker_idx > 0 {
			app.picker_idx--
		}
	case "down":
		app.picker_idx++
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
	case "alt+enter":
		app.composer.Insert('\n')
	case "enter":
		return app.submitComposer()
	default:
		if key.Rune != 0 {
			app.composer.Insert(key.Rune)
			app.picker_idx = 0
		}
	}
	return ActionNone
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
	app.composer.Reset()
	app.picker_idx = 0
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
	show_sidebar  bool
	sidebar_width int
	chat_width    int
	chat_inner    int
	chat_height   int
	popup_height  int
	status_height int
	frame         engine.LayoutFrame
}

func (app *App) computeGeometry(snap engine.StateSnapshot, popup_rows int) frameGeometry {
	app.frame_seq++
	show_sidebar := snap.SidebarOpen && app.width >= sidebar_min_total_cols
	sidebar_width := 0
	if show_sidebar {
		sidebar_width = sidebar_width_default
	}
	chat_width := app.width - sidebar_width
	chat_inner := max(8, chat_width-2*chat_margin_cols)
	anim_height := 0
	if snap.Streaming {
		// Always leave 1 blank gap row above the animation line.
		anim_height = 2
	}
	reserved := status_bar_rows_height + composer_rows_height + anim_height + popup_rows
	chat_height := max(3, app.height-reserved)

	rects := []engine.LayoutRect{
		{Name: "chat", X: 0, Y: 0, Width: uint32(chat_width), Height: uint32(chat_height)},
		{
			Name: "composer", X: 0, Y: uint32(chat_height + anim_height + popup_rows),
			Width: uint32(chat_width), Height: uint32(composer_rows_height),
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
	if show_sidebar {
		rects = append(rects, engine.LayoutRect{
			Name: "sidebar", X: uint32(chat_width), Y: 0,
			Width: uint32(sidebar_width), Height: uint32(app.height - status_bar_rows_height),
		})
	}
	return frameGeometry{
		show_sidebar:  show_sidebar,
		sidebar_width: sidebar_width,
		chat_width:    chat_width,
		chat_inner:    chat_inner,
		chat_height:   chat_height,
		popup_height:  popup_rows,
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
	snap := app.engine.Snapshot()
	suggestions, popup_kind := app.activeSuggestions()
	popup_rows := len(suggestions)
	if popup_rows == 0 && app.notice != "" {
		popup_rows = 1
	}
	geom := app.computeGeometry(snap, popup_rows)
	app.engine.SetLayoutFrame(geom.frame)

	chat_lines := app.renderChatViewport(snap, geom.chat_width, geom.chat_inner, geom.chat_height)
	anim_lines := app.renderAnimLines(snap, geom.chat_width, geom.chat_inner)
	popup_lines := app.renderPopupLines(suggestions, popup_kind, geom.chat_width, geom.chat_inner)
	comp_lines := app.renderComposerLines(geom.chat_width, geom.chat_inner)

	body_rows := app.height - geom.status_height
	left_pane := make([]string, 0, body_rows)
	left_pane = append(left_pane, chat_lines...)
	left_pane = append(left_pane, anim_lines...)
	left_pane = append(left_pane, popup_lines...)
	left_pane = append(left_pane, comp_lines...)
	for len(left_pane) < body_rows {
		left_pane = append(left_pane, strings.Repeat(" ", geom.chat_width))
	}

	screen := make([]string, 0, app.height)
	if geom.show_sidebar {
		side_lines := app.renderSidebar(snap, geom.sidebar_width, body_rows)
		for row := range body_rows {
			screen = append(screen, left_pane[row]+side_lines[row])
		}
	} else {
		screen = append(screen, left_pane[:body_rows]...)
	}
	screen = append(screen, app.renderStatusBar(snap))

	plain := make([]string, len(screen))
	for idx, row := range screen {
		plain[idx] = StripANSI(row)
	}
	app.last_plain = plain
	return strings.Join(screen, "\r\n"), geom.frame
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
		pad := max(0, chat_inner-len([]rune(trimmed)))
		rows[idx] = fitVisible(
			margin+fgBgText(fg, app.palette.Surface, trimmed+strings.Repeat(" ", pad))+margin,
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
	content := app.renderTranscriptLines(snap, chat_inner)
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
	for _, line := range visible {
		rows = append(rows, fitVisible(margin+line+margin, chat_width))
	}
	for len(rows) < chat_height {
		rows = append(rows, strings.Repeat(" ", chat_width))
	}
	return rows
}

func (app *App) renderTranscriptLines(snap engine.StateSnapshot, inner_width int) []string {
	var lines []string
	for _, entry := range snap.Session.Entries {
		lines = append(lines, app.renderEntry(entry, inner_width)...)
		lines = append(lines, "")
	}
	if snap.LiveThinking != "" {
		lines = append(lines, app.renderSurfaceBox(
			"thinking",
			snap.LiveThinking,
			inner_width,
			thinking_box_rows_max,
		)...)
	}
	for _, tool := range snap.ActiveTools {
		lines = append(lines, app.renderActiveTool(tool, inner_width)...)
	}
	if snap.LiveContent != "" {
		lines = append(lines, app.markdown.Render(snap.LiveContent, inner_width)...)
	}
	if snap.LastError != "" {
		lines = append(lines, fgText(app.palette.Failure, "error: "+snap.LastError))
	}
	return lines
}

func (app *App) renderEntry(entry engine.Entry, inner_width int) []string {
	switch entry.Kind {
	case engine.EntryUser:
		header := boldFgText(app.palette.AccentBright, "> ")
		body := wrapPlain(entry.Content, max(8, inner_width-2))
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
				"thought",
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
		icon := fgText(app.palette.Success, "✓")
		if entry.IsError {
			icon = fgText(app.palette.Failure, "✗")
		}
		summary := truncatePlain(entry.Summary, min(inner_width-3, tool_summary_cols_max))
		return []string{icon + " " + fgText(app.palette.Muted, summary)}
	case engine.EntryVerify:
		return app.renderSurfaceBox("verify", entry.Content, inner_width, thinking_box_rows_max)
	default:
		return nil
	}
}

func (app *App) renderActiveTool(tool engine.ToolActivity, inner_width int) []string {
	var icon string
	switch tool.Status {
	case engine.ToolDone:
		icon = fgText(app.palette.Success, "✓")
	case engine.ToolFailed:
		icon = fgText(app.palette.Failure, "✗")
	default:
		icon = fgText(app.palette.ToolPulseColor(app.frame_seq), "●")
	}
	summary := truncatePlain(tool.Summary, min(inner_width-3, tool_summary_cols_max))
	lines := []string{icon + " " + fgText(app.palette.Text, summary)}
	if tool.Status == engine.ToolRunning {
		if tool.Diff != "" {
			diff_lines := RenderDiffLines(tool.Diff, max(8, inner_width-2), app.palette)
			if len(diff_lines) > tool_preview_rows_max {
				diff_lines = diff_lines[len(diff_lines)-tool_preview_rows_max:]
			}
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

// renderSurfaceBox adds a 1-column non-gray margin on left and right sides
// so thinking and preview boxes sit cleanly inset from terminal edges.
func (app *App) renderSurfaceBox(
	label string,
	text string,
	inner_width int,
	max_rows int,
) []string {
	box_width := max(8, inner_width-2)
	raw_lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	var wrapped []string
	for _, raw := range raw_lines {
		wrapped = append(wrapped, wrapPlain(raw, max(4, box_width-2))...)
	}
	if len(wrapped) > max_rows {
		wrapped = wrapped[len(wrapped)-max_rows:]
	}
	rows := make([]string, 0, len(wrapped)+1)
	header := truncatePlain(" "+label+" ", box_width)
	header_pad := max(0, box_width-len([]rune(header)))
	rows = append(rows, " "+fgBgText(
		app.palette.AccentDim,
		app.palette.Surface,
		header+strings.Repeat(" ", header_pad),
	)+" ")
	for _, line := range wrapped {
		padded := " " + truncatePlain(line, max(4, box_width-2))
		pad := max(0, box_width-len([]rune(padded)))
		rows = append(rows, " "+fgBgText(
			app.palette.Muted,
			app.palette.Surface,
			padded+strings.Repeat(" ", pad),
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
	margin := strings.Repeat(" ", chat_margin_cols)
	anim_line := fitVisible(app.anim.Render(elapsed), chat_inner)
	return []string{
		strings.Repeat(" ", chat_width),
		fitVisible(margin+anim_line+margin, chat_width),
	}
}

func (app *App) renderComposerLines(chat_width int, chat_inner int) []string {
	margin := strings.Repeat(" ", chat_margin_cols)
	divider := fgText(app.palette.AccentDim, strings.Repeat("─", chat_inner))
	prompt := boldFgText(app.palette.Accent, "› ")
	value := app.composer.Value()
	if value == "" {
		value = fgText(app.palette.Dim, "Ask Hex... (Enter send, Ctrl+O sidebar, Ctrl+C quit)")
	} else {
		value = fgText(app.palette.Text, truncatePlain(value, max(4, chat_inner-2)))
	}
	return []string{
		fitVisible(margin+divider+margin, chat_width),
		fitVisible(margin+prompt+value+margin, chat_width),
	}
}

func (app *App) renderSidebar(snap engine.StateSnapshot, width int, height int) []string {
	pad := strings.Repeat(" ", sidebar_pad_cols)
	inner := max(4, width-sidebar_pad_cols-1)
	border := fgText(app.palette.AccentDim, "│")

	items := []string{
		boldFgText(app.palette.AccentBright, "HEX"),
		fgText(app.palette.Dim, strings.Repeat("─", inner)),
		fgText(app.palette.Muted, "Session"),
		fgText(app.palette.Text, truncatePlain(snap.Session.Title, inner)),
		"",
		fgText(app.palette.Muted, "Model"),
		fgText(app.palette.Accent, truncatePlain(snap.Session.Model, inner)),
	}
	if snap.Session.Profile != "" {
		items = append(items,
			"",
			fgText(app.palette.Muted, "Profile"),
			fgText(app.palette.Text, truncatePlain(snap.Session.Profile, inner)),
		)
	}
	if len(snap.Session.Todos) > 0 {
		items = append(items, "", fgText(app.palette.Muted, "Tasks"))
		for _, todo := range snap.Session.Todos {
			marker := fgText(app.palette.Dim, "[ ] ")
			switch todo.Status {
			case "done", "completed":
				marker = fgText(app.palette.Success, "[✓] ")
			case "in_progress":
				marker = fgText(app.palette.AccentBright, "[●] ")
			}
			line := marker + fgText(app.palette.Text, truncatePlain(todo.Content, max(4, inner-4)))
			items = append(items, line)
		}
	}
	rows := make([]string, height)
	for row := range height {
		text := ""
		if row < len(items) {
			text = items[row]
		}
		rows[row] = border + pad + fitVisible(text, inner)
	}
	return rows
}

func (app *App) renderStatusBar(snap engine.StateSnapshot) string {
	inner := max(8, app.width-2*chat_margin_cols)
	left := app.statusLeft(snap)
	right := fmt.Sprintf("(%s) %s", snap.Session.Provider, snap.Session.Model)
	if snap.Session.Provider == "" {
		right = snap.Session.Model
	}
	right_len := len([]rune(right))
	avail_left := inner - right_len - 2

	margin := strings.Repeat(" ", chat_margin_cols)
	if avail_left <= 0 {
		trimmed := fgText(app.palette.Dim, truncatePlain(right, inner))
		return fitVisible(margin+trimmed+margin, app.width)
	}
	left_fit := truncatePlain(left, avail_left)
	gap := max(1, inner-len([]rune(left_fit))-right_len)
	bar := fgText(app.palette.Dim, left_fit) +
		strings.Repeat(" ", gap) +
		fgText(app.palette.Accent, right)
	return fitVisible(margin+bar+margin, app.width)
}

func (app *App) statusLeft(snap engine.StateSnapshot) string {
	cwd := formatCwd(snap.Session.WorkDir, app.home_dir)
	if app.git_branch != "" {
		if cwd == "" {
			cwd = "(" + app.git_branch + ")"
		} else {
			cwd += " (" + app.git_branch + ")"
		}
	}
	stats := fmt.Sprintf(
		"%s / %s $%.3f",
		formatTokens(snap.Session.Usage.ContextTokens),
		formatTokens(snap.Session.Usage.ContextWindow),
		snap.Session.Usage.CostUSD,
	)
	if cwd == "" {
		return stats
	}
	return cwd + "  " + stats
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
