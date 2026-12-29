package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"hex/internal/engine"
)

// SessionOption is one saved session as the picker shows it. Age and entry
// count are what tell two sessions apart when both are called "fix the tests".
type SessionOption struct {
	ID        string
	Title     string
	Provider  string
	Model     string
	UpdatedAt time.Time
	Entries   uint32
}

// refreshSessions re-reads the saved session list from disk. The list is read
// on open rather than cached, so a session started in another terminal a
// minute ago is already there.
func (app *App) refreshSessions() {
	res, err := app.engine.DispatchCommand(context.Background(), engine.Command{
		Action: "list_sessions",
	})
	if err != nil {
		return
	}
	options := make([]SessionOption, 0, len(res.Sessions))
	for _, meta := range res.Sessions {
		options = append(options, SessionOption{
			ID:        meta.ID,
			Title:     meta.Title,
			Provider:  meta.Provider,
			Model:     meta.Model,
			UpdatedAt: meta.UpdatedAt,
			Entries:   meta.Entries,
		})
	}
	app.modal_mu.Lock()
	app.modal_info.Sessions = options
	app.modal_mu.Unlock()
}

// visibleSessionOptions applies the picker's fuzzy query to the saved sessions,
// matching title, id and model so "prism" finds a session by the model it ran.
func (app *App) visibleSessionOptions() []SessionOption {
	options := app.getModalInfo().Sessions
	trimmed := strings.ToLower(strings.TrimSpace(app.modal_filter.Value()))
	if trimmed == "" {
		return options
	}
	type scoredOption struct {
		option SessionOption
		score  int
		index  int
	}
	matches := make([]scoredOption, 0, len(options))
	for idx, option := range options {
		candidate := strings.ToLower(
			option.Title + " " + option.ID + " " + option.Provider + "/" + option.Model,
		)
		score := fuzzyScore(trimmed, candidate)
		if score == 0 {
			continue
		}
		matches = append(matches, scoredOption{option: option, score: score, index: idx})
	}
	sort.SliceStable(matches, func(left int, right int) bool {
		if matches[left].score != matches[right].score {
			return matches[left].score > matches[right].score
		}
		return matches[left].index < matches[right].index
	})
	visible := make([]SessionOption, len(matches))
	for idx := range matches {
		visible[idx] = matches[idx].option
	}
	return visible
}

func (app *App) sessionModalContent() (string, []string, int) {
	options := app.visibleSessionOptions()
	if len(options) == 0 {
		if filter := app.modal_filter.Value(); filter != "" {
			return "Restore Session", []string{
				fmt.Sprintf("No sessions match %q.", filter),
			}, 0
		}
		return "Restore Session", []string{"No saved sessions yet."}, 0
	}
	sel := min(app.modal_idx, len(options)-1)
	app.modal_idx = sel
	active_id := app.engine.Snapshot().Session.ID
	lines := make([]string, len(options))
	for idx, option := range options {
		prefix := "  "
		if idx == sel {
			prefix = "› "
		}
		active_tag := ""
		if option.ID == active_id {
			active_tag = " (active)"
		}
		lines[idx] = fmt.Sprintf(
			"%s%s  %-9s %3d  %s · %s/%s%s",
			prefix,
			option.ID,
			sessionAge(option.UpdatedAt),
			option.Entries,
			truncatePlain(strings.TrimSpace(option.Title), 28),
			option.Provider,
			option.Model,
			active_tag,
		)
	}
	title := fmt.Sprintf("Restore Session (%d saved)", len(options))
	if filter := app.modal_filter.Value(); filter != "" {
		title = fmt.Sprintf("Restore Session filter:\"%s\"", filterWithCaret(app.modal_filter))
	}
	return title, lines, sel
}

// sessionAge renders a session's last activity as a short age for the picker
// row. Anything older than a day reads as a date, which is what you go looking
// for once the list spans a week.
func sessionAge(updated_at time.Time) string {
	if updated_at.IsZero() {
		return "?"
	}
	elapsed := time.Since(updated_at)
	switch {
	case elapsed < time.Minute:
		return "now"
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd", int(elapsed.Hours()/24))
	}
}

// loadSession restores a saved session and clears the viewport scroll, so the
// transcript comes back at its end where the conversation left off.
func (app *App) loadSession(session_id string) string {
	_, err := app.engine.DispatchCommand(context.Background(), engine.Command{
		Action:    "load_session",
		SessionID: session_id,
	})
	if err != nil {
		app.notice = "restore failed: " + err.Error()
		app.closeModal()
		return app.notice
	}
	app.scroll_lines = 0
	app.notice = "restored session " + session_id
	app.closeModal()
	return app.notice
}
