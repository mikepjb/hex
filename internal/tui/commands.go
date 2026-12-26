package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"hex/internal/config"
	"hex/internal/engine"
)

const skill_file_bytes_max int64 = 64 << 10

type SlashCommandSpec struct {
	Name        string
	Usage       string
	Description string
}

var slash_commands = []SlashCommandSpec{
	{Name: "/model", Usage: "/model <provider/model>", Description: "switch active session model"},
	{Name: "/models", Usage: "/models", Description: "open model switcher modal (Alt+M)"},
	{Name: "/profiles", Usage: "/profiles", Description: "edit profile models (Alt+C)"},
	{Name: "/settings", Usage: "/settings", Description: "open providers & settings modal (Alt+S)"},
	{Name: "/tasks", Usage: "/tasks", Description: "open session tasks modal"},
	{Name: "/skill", Usage: "/skill <name>", Description: "load reusable prompt skill"},
	{Name: "/copy", Usage: "/copy [code]", Description: "copy last reply or code block"},
	{Name: "/new", Usage: "/new", Description: "start a new session"},
	{Name: "/clear", Usage: "/clear", Description: "start a new session (same as /new)"},
	{Name: "/sessions", Usage: "/sessions", Description: "list recent saved sessions"},
	{Name: "/load", Usage: "/load <session_id>", Description: "resume a saved session"},
	{Name: "/verify", Usage: "/verify", Description: "run diff-scoped verification checks now"},
	{Name: "/help", Usage: "/help", Description: "show slash commands and keys"},
}

func FilterSlashCommands(input string) []SlashCommandSpec {
	trimmed := strings.TrimSpace(input)
	if !strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, " ") {
		return nil
	}
	query := strings.ToLower(trimmed)
	var matches []SlashCommandSpec
	for _, spec := range slash_commands {
		if strings.HasPrefix(spec.Name, query) {
			matches = append(matches, spec)
		}
	}
	return matches
}

func (app *App) executeSlashCommand(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	name := strings.ToLower(fields[0])
	arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), fields[0]))

	switch name {
	case "/model":
		if arg == "" {
			app.openModal(ModalModels)
			return ""
		}
		return app.slashSwitchModel(arg)
	case "/models":
		app.openModal(ModalModels)
		return ""
	case "/profiles":
		app.startProfileWizard()
		return ""
	case "/settings":
		app.openModal(ModalSettings)
		return ""
	case "/tasks":
		app.openModal(ModalTasks)
		return ""
	case "/skill":
		return app.slashLoadSkill(arg)
	case "/copy":
		return app.slashCopy(arg)
	case "/new", "/clear":
		return app.slashNewSession()
	case "/sessions":
		return app.slashListSessions()
	case "/load":
		return app.slashLoadSession(arg)
	case "/verify":
		return app.slashVerify()
	case "/help":
		app.openModal(ModalHelp)
		return ""
	default:
		return fmt.Sprintf("unknown command %q (try /help)", name)
	}
}

func (app *App) slashNewSession() string {
	res, err := app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "new_session",
	})
	if err != nil {
		return "error: " + err.Error()
	}
	app.scroll_lines = 0
	return "started new session " + res.State.Session.ID
}

func (app *App) slashListSessions() string {
	res, err := app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "list_sessions",
	})
	if err != nil {
		return "error: " + err.Error()
	}
	if len(res.Sessions) == 0 {
		return "no saved sessions"
	}
	var parts []string
	for idx, meta := range res.Sessions {
		if idx >= 5 {
			break
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", meta.ID, truncatePlain(meta.Title, 24)))
	}
	return "sessions: " + strings.Join(parts, ", ")
}

func (app *App) slashLoadSession(session_id string) string {
	if session_id == "" {
		return "usage: /load <session_id>"
	}
	_, err := app.engine.DispatchCommand(context.Background(), engine.Command{
		Action:    "load_session",
		SessionID: session_id,
	})
	if err != nil {
		return "error: " + err.Error()
	}
	app.scroll_lines = 0
	return "loaded session " + session_id
}

func (app *App) slashSwitchModel(spec string) string {
	choice, err := config.ParseModelSpec(spec)
	if err != nil {
		return "usage: /model <provider/model>"
	}
	if err := app.engine.SwitchModel(choice.Provider, choice.Model); err != nil {
		return "model switch failed: " + err.Error()
	}
	return fmt.Sprintf("session model set to %s/%s", choice.Provider, choice.Model)
}

func (app *App) slashLoadSkill(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || strings.ContainsAny(trimmed, "/\\") || strings.Contains(trimmed, "..") {
		return "usage: /skill <name>"
	}
	snap := app.engine.Snapshot()
	candidates := []string{
		filepath.Join(snap.Session.WorkDir, ".hex", "skills", trimmed+".md"),
	}
	if app.home_dir != "" {
		candidates = append(
			candidates,
			filepath.Join(app.home_dir, ".config", "hex", "skills", trimmed+".md"),
		)
	}
	for _, path := range candidates {
		text, ok := readBoundedSkill(path)
		if ok {
			app.composer.Reset()
			app.composer.InsertString(text)
			return fmt.Sprintf("loaded skill %q into composer", trimmed)
		}
	}
	return fmt.Sprintf("skill %q not found in .hex/skills or ~/.config/hex/skills", trimmed)
}

func (app *App) slashVerify() string {
	res, err := app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "verify",
	})
	if err != nil {
		return "verify failed: " + err.Error()
	}
	return res.Message
}

func (app *App) slashCopy(arg string) string {
	snap := app.engine.Snapshot()
	last_reply := ""
	for idx := len(snap.Session.Entries) - 1; idx >= 0; idx-- {
		entry := snap.Session.Entries[idx]
		if entry.Kind == engine.EntryAssistant && strings.TrimSpace(entry.Content) != "" {
			last_reply = entry.Content
			break
		}
	}
	if last_reply == "" {
		return "no assistant reply to copy"
	}
	target := last_reply
	label := "last reply"
	if strings.EqualFold(strings.TrimSpace(arg), "code") {
		block, ok := ExtractLastCodeBlock(last_reply)
		if !ok {
			return "no code block found in last reply"
		}
		target = block
		label = "last code block"
	}
	if err := app.copyText(target); err != nil {
		return "copy failed: " + err.Error()
	}
	return fmt.Sprintf("copied %s (%d chars)", label, len(target))
}

func readBoundedSkill(path string) (string, bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > skill_file_bytes_max {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(file, skill_file_bytes_max))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(data)), true
}
