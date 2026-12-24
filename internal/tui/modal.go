package tui

import (
	"context"
	"fmt"
	"strings"

	"hex/internal/engine"
)

const (
	ModalModels   = "models"
	ModalSettings = "settings"
	ModalTasks    = "tasks"
	ModalHelp     = "help"
)

type ModelOption struct {
	Provider string
	Model    string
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
}

func (app *App) SetModalInfo(info ModalInfo) {
	app.modal_info = info
}

func (app *App) openModal(name string) {
	app.modal_idx = 0
	_, _ = app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "open_modal",
		Modal:  name,
	})
}

func (app *App) closeModal() {
	app.modal_idx = 0
	_, _ = app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "close_modal",
	})
}

func (app *App) handleModalKey(active string, key KeyEvent) bool {
	if active == "" {
		return false
	}
	switch key.Name {
	case "esc":
		app.closeModal()
	case "up":
		if app.modal_idx > 0 {
			app.modal_idx--
		}
	case "down":
		app.modal_idx++
	case "enter":
		app.activateModalItem(active)
	default:
		if key.Rune == ' ' && active == ModalTasks {
			app.activateModalItem(active)
		}
	}
	return true
}

func (app *App) activateModalItem(active string) {
	switch active {
	case ModalModels:
		opts := app.modal_info.Models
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
	case ModalTasks:
		todos := app.engine.Snapshot().Session.Todos
		if len(todos) == 0 {
			app.closeModal()
			return
		}
		target := todos[min(app.modal_idx, len(todos)-1)]
		_ = app.engine.ToggleTodo(target.ID)
	case ModalSettings, ModalHelp:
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
	title, body := app.modalContent(snap)
	box_w := min(max(36, app.width-8), 72)
	inner_w := box_w - 4
	max_body := max(3, len(screen)-6)
	if len(body) > max_body {
		body = body[:max_body]
	}

	box_lines := make([]string, 0, len(body)+4)
	border_top := "┌" + strings.Repeat("─", box_w-2) + "┐"
	border_bot := "└" + strings.Repeat("─", box_w-2) + "┘"
	box_lines = append(box_lines, fgBgText(app.palette.Accent, app.palette.Surface, border_top))

	head := truncatePlain(title, inner_w)
	head_pad := strings.Repeat(" ", max(0, inner_w-len([]rune(head))))
	box_lines = append(
		box_lines,
		fgBgText(app.palette.AccentBright, app.palette.Surface, "│ "+head+head_pad+" │"),
	)
	for _, line := range body {
		trimmed := truncatePlain(line, inner_w)
		pad := strings.Repeat(" ", max(0, inner_w-len([]rune(trimmed))))
		box_lines = append(
			box_lines,
			fgBgText(app.palette.Text, app.palette.Surface, "│ "+trimmed+pad+" │"),
		)
	}
	hint := truncatePlain("Up/Down select · Enter confirm · Esc close", inner_w)
	hint_pad := strings.Repeat(" ", max(0, inner_w-len([]rune(hint))))
	box_lines = append(
		box_lines,
		fgBgText(app.palette.Muted, app.palette.Surface, "│ "+hint+hint_pad+" │"),
	)
	box_lines = append(box_lines, fgBgText(app.palette.Accent, app.palette.Surface, border_bot))

	start_row := max(0, (len(screen)-len(box_lines))/2)
	start_col := max(0, (app.width-box_w)/2)
	left_pad := strings.Repeat(" ", start_col)
	for offset, line := range box_lines {
		row := start_row + offset
		if row < len(screen) {
			screen[row] = fitVisible(left_pad+line, app.width)
		}
	}
	rect := &engine.LayoutRect{
		Name:   "modal",
		X:      uint32(start_col),
		Y:      uint32(start_row),
		Width:  uint32(box_w),
		Height: uint32(len(box_lines)),
	}
	return screen, rect
}

func (app *App) modalContent(snap engine.StateSnapshot) (string, []string) {
	switch snap.ActiveModal {
	case ModalModels:
		opts := app.modal_info.Models
		if len(opts) == 0 {
			return "Switch Session Model", []string{
				"No profile models listed. Use /model <provider/model>.",
			}
		}
		sel := min(app.modal_idx, len(opts)-1)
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
		return "Switch Session Model (session only)", lines
	case ModalTasks:
		if len(snap.Session.Todos) == 0 {
			return "Session Tasks", []string{"No tasks in this session yet."}
		}
		sel := min(app.modal_idx, len(snap.Session.Todos)-1)
		lines := make([]string, len(snap.Session.Todos))
		for idx, todo := range snap.Session.Todos {
			prefix := "  "
			if idx == sel {
				prefix = "› "
			}
			box := "[ ]"
			switch todo.Status {
			case "done", "completed":
				box = "[✓]"
			case "in_progress":
				box = "[●]"
			}
			lines[idx] = fmt.Sprintf("%s%s %s", prefix, box, todo.Content)
		}
		return "Session Tasks", lines
	case ModalHelp:
		return helpModalContent()
	default:
		return app.settingsModalContent(snap)
	}
}

func helpModalContent() (string, []string) {
	return "Keybindings & Slash Commands", []string{
		"Enter             Send prompt / run slash command",
		"Ctrl+J / Alt+Ent  Insert newline in composer",
		"Alt+M             Switch session model (profile-scoped)",
		"Alt+S             Settings & provider auth status",
		"Ctrl+/ / Alt+H    Show this keybindings help",
		"Tab / Up / Down   Autocomplete / commands & @ files",
		"Ctrl+A / Ctrl+E   Start / end of line (Ctrl+U clear)",
		"PgUp / PgDn       Scroll chat (or mouse wheel)",
		"Mouse drag        Highlight & copy plain text",
		"Esc               Cancel active turn / close modal",
		"Ctrl+Z            Suspend to shell",
		"Ctrl+C / Ctrl+Q   Quit",
		"",
		"Slash: /models /settings /tasks /skill /copy /new /sessions /load",
	}
}

func (app *App) settingsModalContent(snap engine.StateSnapshot) (string, []string) {
	lines := []string{
		fmt.Sprintf("Profile:      %s", snap.Session.Profile),
		fmt.Sprintf("Orchestrator: %s", app.modal_info.Orchestrator),
		fmt.Sprintf("Subagent:     %s", app.modal_info.Subagent),
		fmt.Sprintf("Active:       %s/%s", snap.Session.Provider, snap.Session.Model),
		"",
		"Providers:",
	}
	for _, prov := range app.modal_info.Providers {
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
