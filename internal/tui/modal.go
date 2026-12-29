package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"hex/internal/engine"
	"hex/internal/usage"
)

const (
	ModalModels   = "models"
	ModalSettings = "settings"
	ModalTasks    = "tasks"
	ModalUsage    = "usage"
	ModalHelp     = "help"
	ModalProfiles = "profiles"
	ModalSessions = "sessions"
)

type ModelOption struct {
	Provider string
	Model    string
}

type ProfileOption struct {
	Name         string
	Orchestrator string
	Subagent     string
	IsDefault    bool
	Models       []ModelOption
}

type ProviderStatus struct {
	Name    string
	BaseURL string
	Auth    string
	Allowed bool
}

type ModalInfo struct {
	ProfileName  string
	Orchestrator string
	Subagent     string
	Models       []ModelOption
	Providers    []ProviderStatus
	Profiles     []ProfileOption
	// Sessions is filled on open from the session store rather than at
	// startup, so a session started in another terminal is in the list.
	Sessions []SessionOption
	// SaveProfileModels persists a profile's orchestrator/subagent picks.
	SaveProfileModels func(
		profile_name string,
		orchestrator ModelOption,
		subagent ModelOption,
	) error
	// FetchUsage reads every provider's remaining allowance. It is a func
	// rather than a field because the read is a network call per provider:
	// the modal opens on a loading line and the result lands when it returns,
	// instead of the startup metadata blocking on it or a copy going stale.
	FetchUsage func() ([]usage.Account, error)
	// RefreshModalInfo rebuilds modal metadata after a profile edit.
	RefreshModalInfo func() ModalInfo
	// SetModalModels publishes a new model list to an app that is already
	// running. A background catalog refresh finishes long after the modal
	// metadata was first built, and a sign-in done mid-session has none at
	// all, so the runtime needs a way back into the running picker.
	SetModalModels func(models []ModelOption) bool
}

// SetNotice shows a transient message in the app's notice line.
func (app *App) SetNotice(message string) {
	app.notice = message
	app.notifyRedraw()
}

func (app *App) SetModalInfo(info ModalInfo) {
	app.modal_mu.Lock()
	if info.SetModalModels == nil {
		info.SetModalModels = app.SetModalModels
	}
	app.modal_info = info
	app.modal_mu.Unlock()
}

func (app *App) UpdateModalModels(models []ModelOption) {
	app.modal_mu.Lock()
	app.modal_info.Models = models
	app.modal_mu.Unlock()
	app.notifyRedraw()
}

// SetModalModels replaces the model list and says whether anything changed.
// The model picker polls this while it is on screen, so an unchanged catalog
// must not trigger a redraw: the frame would otherwise be rebuilt on every
// tick of an idle modal.
func (app *App) SetModalModels(models []ModelOption) bool {
	app.modal_mu.Lock()
	changed := !slices.Equal(app.modal_info.Models, models)
	if changed {
		app.modal_info.Models = models
	}
	app.modal_mu.Unlock()
	if changed {
		app.notifyRedraw()
	}
	return changed
}

func (app *App) UpdateModalProfiles(profiles []ProfileOption) {
	app.modal_mu.Lock()
	app.modal_info.Profiles = profiles
	app.modal_mu.Unlock()
	app.notifyRedraw()
}

func (app *App) getModalInfo() ModalInfo {
	app.modal_mu.RLock()
	defer app.modal_mu.RUnlock()
	return app.modal_info
}

// visibleModelOptions applies the model picker's fuzzy filter to the profile's
// selectable models.
func (app *App) visibleModelOptions() []ModelOption {
	return FilterModelOptions(app.getModalInfo().Models, app.modal_filter.Value())
}

func (app *App) openModal(name string) {
	app.modal_idx = 0
	app.modal_filter.Reset()
	app.resetProfileWizard()
	_, _ = app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "open_modal",
		Modal:  name,
	})
	// Only the model picker re-reads on open: the profile wizard starts from
	// the roles it was showing, and refreshing under it would move them.
	if name == ModalModels {
		app.refreshModalModels()
	}
	if name == ModalSessions {
		app.refreshSessions()
	}
	if name == ModalUsage {
		app.refreshUsage()
	}
}

// refreshModalModels rebuilds the modal metadata from live state. The catalog
// refresh runs in the background, so the copy taken at startup goes stale as
// soon as a provider answers - and a sign-in done mid-session gets no copy at
// all. Re-reading on open, and on tick while the picker is showing, is what
// makes those models appear without a restart.
func (app *App) refreshModalModels() {
	info := app.getModalInfo()
	if info.RefreshModalInfo == nil {
		return
	}
	fresh := info.RefreshModalInfo()
	// Only the data is refreshed. The callbacks are the modal's wiring back
	// into the runtime; a refresh that returned bare metadata must not
	// unwire a working modal.
	fresh.SaveProfileModels = info.SaveProfileModels
	fresh.RefreshModalInfo = info.RefreshModalInfo
	fresh.SetModalModels = info.SetModalModels
	app.SetModalInfo(fresh)
	app.notifyRedraw()
}

func (app *App) closeModal() {
	app.modal_idx = 0
	app.modal_filter.Reset()
	app.resetProfileWizard()
	_, _ = app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "close_modal",
	})
}

// toggleTasksModal shows the todo list modal, or hides it when it is the modal
// already on screen, so one key both opens and dismisses the list.
func (app *App) toggleTasksModal() {
	if app.engine.ActiveModal() == ModalTasks {
		app.closeModal()
		return
	}
	app.openModal(ModalTasks)
}

// cycleProfile moves the session onto the next configured profile. The notice
// names the profile and the model it landed on, because that pair is the whole
// point of cycling: a profile is a shorthand for "this model, on this account".
// Ctrl+O is the binding; Ctrl+T is already the tasks modal.
func (app *App) cycleProfile() {
	_, err := app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "cycle_profile",
		Step:   1,
	})
	if err != nil {
		app.notice = "profile cycle failed: " + err.Error()
		return
	}
	snap := app.engine.Snapshot()
	app.notice = fmt.Sprintf(
		"profile %s · %s/%s (Ctrl+O cycles)",
		snap.Session.Profile, snap.Session.Provider, snap.Session.Model,
	)
	if info := app.getModalInfo(); info.RefreshModalInfo != nil {
		app.SetModalInfo(info.RefreshModalInfo())
	}
}

func (app *App) handleModalKey(active string, key KeyEvent) bool {
	if active == "" {
		return false
	}
	// The model picker's query is a text field, so its readline bindings are
	// claimed before the list navigation below: Ctrl+K kills to the end of the
	// query in a field, and only moves the selection in a plain list.
	if modalHasFilter(active) && app.handleModalFilterEditKey(key.Name) {
		return true
	}
	switch key.Name {
	case "esc":
		if active == ModalProfiles && app.profileWizardBack() {
			return true
		}
		app.closeModal()
	case "ctrl+t":
		app.toggleTasksModal()
	case "up", "ctrl+p", "ctrl+k":
		if app.modal_idx > 0 {
			app.modal_idx--
		}
	case "down", "ctrl+n", "ctrl+j":
		app.modal_idx++
	case "enter":
		app.activateModalItem(active)
	default:
		if key.Rune == ' ' && active == ModalTasks {
			app.activateModalItem(active)
			return true
		}
		if modalHasFilter(active) && key.Rune >= 32 {
			app.modal_filter.Insert(key.Rune)
			app.modal_idx = 0
		}
	}
	return true
}

// modalHasFilter reports whether a modal's list is narrowed by the fuzzy query,
// so the pickers and the session list share one set of readline bindings.
func modalHasFilter(active string) bool {
	return active == ModalModels || active == ModalSessions
}

// handleModalFilterEditKey runs the prompt's readline bindings against the model
// picker's query, reporting whether the key was one of them. The query is a
// one-line field, so the bindings that move by line or by visual row are left
// out: the modal has no second row to reach, and up/down already move the
// selection.
func (app *App) handleModalFilterEditKey(name string) bool {
	before := app.modal_filter.Value()
	switch name {
	case "backspace":
		app.modal_filter.Backspace()
	case "delete":
		app.modal_filter.Delete()
	case "ctrl+a":
		app.modal_filter.MoveLineStart()
	case "ctrl+e":
		app.modal_filter.MoveLineEnd()
	case "ctrl+b", "left":
		app.modal_filter.MoveLeft()
	case "ctrl+f", "right":
		app.modal_filter.MoveRight()
	case "alt+b":
		app.modal_filter.MoveWordLeft()
	case "alt+f":
		app.modal_filter.MoveWordRight()
	case "ctrl+u":
		app.modal_kill_buffer = app.modal_filter.KillToLineStart()
	case "ctrl+k":
		app.modal_kill_buffer = app.modal_filter.KillToLineEnd()
	case "ctrl+w":
		app.modal_kill_buffer = app.modal_filter.KillWordBackward()
	case "alt+backspace":
		app.modal_kill_buffer = app.modal_filter.KillWordBackwardWord()
	case "alt+d":
		app.modal_kill_buffer = app.modal_filter.KillWordForward()
	case "ctrl+y":
		app.modal_filter.InsertString(app.modal_kill_buffer)
	default:
		return false
	}
	// A query that did not change leaves the visible list as it was, so it must
	// leave the selection there too: Ctrl+K at the end of the query, or a
	// motion key, would otherwise throw away where the user had scrolled to.
	if app.modal_filter.Value() != before {
		app.modal_idx = 0
	}
	return true
}

func (app *App) activateModalItem(active string) {
	switch active {
	case ModalModels:
		opts := app.visibleModelOptions()
		if len(opts) == 0 {
			app.closeModal()
			return
		}
		chosen := opts[min(app.modal_idx, len(opts)-1)]
		if err := app.engine.SwitchModel(chosen.Provider, chosen.Model); err != nil {
			app.notice = "model switch failed: " + err.Error()
		} else {
			app.notice = fmt.Sprintf("session model set to %s/%s", chosen.Provider, chosen.Model)
		}
		app.closeModal()
	case ModalProfiles:
		app.activateProfileWizardStep()
	case ModalTasks:
		todos := app.engine.Snapshot().Session.Todos
		if len(todos) == 0 {
			app.closeModal()
			return
		}
		target := todos[min(app.modal_idx, len(todos)-1)]
		_ = app.engine.ToggleTodo(target.ID)
	case ModalSessions:
		visible := app.visibleSessionOptions()
		if len(visible) == 0 {
			app.closeModal()
			return
		}
		chosen := visible[min(app.modal_idx, len(visible)-1)]
		app.loadSession(chosen.ID)
	case ModalSettings, ModalHelp, ModalUsage:
		app.closeModal()
	}
}

func (app *App) renderModalOverlay(
	screen []string,
	snap engine.StateSnapshot,
) ([]string, *engine.LayoutRect) {
	if snap.ActiveModal == "" || len(screen) < 6 {
		return screen, nil
	}
	title, body, selected_row := app.modalContent(snap)
	box_w := min(max(36, app.width-8), 72)
	inner_w := box_w - 4
	max_body := max(3, len(screen)-6)
	if len(body) > max_body {
		start := 0
		if selected_row >= max_body {
			start = selected_row - max_body + 1
		}
		end := min(len(body), start+max_body)
		body = body[start:end]
	}

	box_lines := make([]string, 0, len(body)+4)
	border_top := "┌" + strings.Repeat("─", box_w-2) + "┐"
	border_bot := "└" + strings.Repeat("─", box_w-2) + "┘"
	box_lines = append(box_lines, fgBgText(app.palette.Accent, app.palette.Surface, border_top))

	head := padColumns(truncatePlain(title, inner_w), inner_w)
	box_lines = append(
		box_lines,
		fgBgText(app.palette.AccentBright, app.palette.Surface, "│ "+head+" │"),
	)
	for _, line := range body {
		padded := padColumns(truncatePlain(line, inner_w), inner_w)
		box_lines = append(
			box_lines,
			fgBgText(app.palette.Text, app.palette.Surface, "│ "+padded+" │"),
		)
	}
	hint := padColumns(truncatePlain(app.modalHint(snap.ActiveModal), inner_w), inner_w)
	box_lines = append(
		box_lines,
		fgBgText(app.palette.Muted, app.palette.Surface, "│ "+hint+" │"),
	)
	box_lines = append(box_lines, fgBgText(app.palette.Accent, app.palette.Surface, border_bot))

	start_row := max(0, (len(screen)-len(box_lines))/2)
	start_col := max(0, (app.width-box_w)/2)
	spliceModalBox(screen, box_lines, start_row, start_col, box_w, app.width)
	rect := &engine.LayoutRect{
		Name:   "modal",
		X:      uint32(start_col),
		Y:      uint32(start_row),
		Width:  uint32(box_w),
		Height: uint32(len(box_lines)),
	}
	return screen, rect
}

func (app *App) modalContent(snap engine.StateSnapshot) (string, []string, int) {
	info := app.getModalInfo()
	switch snap.ActiveModal {
	case ModalModels:
		return app.modelModalContent(snap)
	case ModalTasks:
		return app.taskModalContent(snap)
	case ModalUsage:
		return app.usageModalContent(snap)
	case ModalSessions:
		return app.sessionModalContent()
	case ModalProfiles:
		return app.profileModalContent()
	case ModalHelp:
		title, lines := helpModalContent()
		return title, lines, 0
	default:
		title, lines := settingsModalContent(snap, info)
		return title, lines, 0
	}
}

// modelModalContent lists the session's selectable models and marks the active
// one, so the model picker row highlighting has a single owner.
func (app *App) modelModalContent(snap engine.StateSnapshot) (string, []string, int) {
	opts := app.visibleModelOptions()
	if len(opts) == 0 {
		if filter := app.modal_filter.Value(); filter != "" {
			return "Switch Session Model", []string{
				fmt.Sprintf("No models match %q.", filter),
			}, 0
		}
		return "Switch Session Model", []string{
			"Loading models... (or use /model <provider/model>)",
		}, 0
	}
	sel := min(app.modal_idx, len(opts)-1)
	app.modal_idx = sel
	lines := make([]string, len(opts))
	for idx, opt := range opts {
		prefix := "  "
		if idx == sel {
			prefix = "› "
		}
		active_tag := ""
		if opt.Provider == snap.Session.Provider && opt.Model == snap.Session.Model {
			active_tag = " (active)"
		}
		lines[idx] = fmt.Sprintf("%s%s/%s%s", prefix, opt.Provider, opt.Model, active_tag)
	}
	title := fmt.Sprintf("Switch Session Model (%d available)", len(opts))
	if filter := app.modal_filter.Value(); filter != "" {
		// The query is a field now, not a string appended to: the caret is
		// drawn where the next rune lands so Ctrl+A/Ctrl+E have something to
		// show for themselves.
		title = fmt.Sprintf(
			"Switch Session Model filter:\"%s\"", filterWithCaret(app.modal_filter),
		)
	}
	return title, lines, sel
}

// taskModalContent lists the session's todos with a status box per row.
func (app *App) taskModalContent(snap engine.StateSnapshot) (string, []string, int) {
	if len(snap.Session.Todos) == 0 {
		return "Session Tasks", []string{"No tasks in this session yet."}, 0
	}
	sel := min(app.modal_idx, len(snap.Session.Todos)-1)
	app.modal_idx = sel
	lines := make([]string, len(snap.Session.Todos))
	for idx, todo := range snap.Session.Todos {
		prefix := "  "
		if idx == sel {
			prefix = "› "
		}
		lines[idx] = fmt.Sprintf("%s%s %s", prefix, todoStatusBox(todo.Status), todo.Content)
	}
	return "Session Tasks", lines, sel
}

// todoStatusBox renders a todo's status as a one-glyph checkbox.
func todoStatusBox(status string) string {
	switch status {
	case "done", "completed":
		return "[✓]"
	case "in_progress":
		return "[●]"
	case "cancelled":
		return "[–]"
	default:
		return "[ ]"
	}
}

func helpModalContent() (string, []string) {
	return "Keybindings & Slash Commands", []string{
		"Enter             Send prompt (queues if a turn is running)",
		"Ctrl+J / Alt+Ent  Insert newline in composer",
		"Alt+M             Switch session model (type to fuzzy-filter)",
		"Alt+C             Edit a profile's orchestrator and subagent models",
		"Alt+S             Settings & provider auth status",
		"Alt+U             Account allowances & session usage",
		"Ctrl+T            Show/hide session tasks modal",
		"Ctrl+O            Cycle to the next configured profile",
		"Ctrl+X            Expand/collapse subagent & tool output details",
		"Left click        Toggle row details (drag copies text)",
		"Ctrl+/ / Alt+H    Show this keybindings help",
		"Tab / Up / Down   Autocomplete / commands & @ files",
		"Up / Down / C-P/N Cycle prompt history (or move wrapped lines)",
		"Ctrl+A / Ctrl+E   Start / end of line",
		"Ctrl+U / Ctrl+K   Kill to line start / line end",
		"Ctrl+W (Alt+BS)   Kill previous word (readline word)",
		"Alt+B / Alt+F     Move back / forward one word",
		"Alt+D             Kill word forward",
		"Ctrl+Y            Yank last killed text",
		"Ctrl+L / Ctrl+D   Redraw / delete char (quit when empty)",
		"PgUp / PgDn       Scroll chat (or mouse wheel)",
		"Mouse drag        Highlight & copy plain text",
		"Esc               Cancel active turn / close modal",
		"Ctrl+Z            Suspend to shell",
		"Ctrl+C            Clear input / close modal / cancel turn",
		"Ctrl+Q            Quit",
		"",
		"Slash: /models /profiles /settings /tasks /usage /sessions /load",
		"       /skill /copy /new /verify",
	}
}

func settingsModalContent(snap engine.StateSnapshot, info ModalInfo) (string, []string) {
	lines := []string{
		fmt.Sprintf("Profile:      %s", snap.Session.Profile),
		fmt.Sprintf("Orchestrator: %s", info.Orchestrator),
		fmt.Sprintf("Subagent:     %s", info.Subagent),
		fmt.Sprintf("Active:       %s/%s", snap.Session.Provider, snap.Session.Model),
		"",
		"Providers:",
	}
	for _, prov := range info.Providers {
		host_note := ""
		if !prov.Allowed {
			host_note = " (host restricted)"
		}
		lines = append(
			lines,
			fmt.Sprintf("  %-10s %-12s %s%s", prov.Name, prov.Auth, prov.BaseURL, host_note),
		)
	}
	lines = append(lines, "", "Sign in: hex auth login hyper|openai | hex auth set <prov>")
	return "Hex Settings & Providers", lines
}

// filterWithCaret renders the model picker's query with a caret at the cursor,
// so a query being edited in the middle reads that way.
func filterWithCaret(filter Composer) string {
	runes := filter.Runes()
	cursor := min(filter.Cursor(), len(runes))
	return string(runes[:cursor]) + "▏" + string(runes[cursor:])
}

// spliceModalBox draws the modal's rows over the screen without blanking what
// the box does not cover: each row keeps its own run left of the box and its
// own run right of it, so the transcript stays visible either side of a picker
// instead of being replaced by a mostly-empty row. Rows the box does not reach
// are left alone.
func spliceModalBox(
	screen []string,
	box_lines []string,
	start_row int,
	start_col int,
	box_w int,
	width int,
) {
	for offset, line := range box_lines {
		row := start_row + offset
		if row >= len(screen) {
			continue
		}
		screen[row] = spliceModalRow(screen[row], line, start_col, box_w, width)
	}
}

// spliceModalRow puts one box row over one screen row: the row's own text left
// of the box, the box, then the row's own text right of it. A box that reaches
// the screen's right edge has no right-hand run to keep.
func spliceModalRow(under string, line string, start_col int, box_w int, width int) string {
	box := fitVisible(line, box_w)
	left := columnsSlice(under, 0, start_col)
	if right_cols := width - start_col - box_w; right_cols > 0 {
		return left + box + columnsSlice(under, start_col+box_w, width)
	}
	return left + box
}
