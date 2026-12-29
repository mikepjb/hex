package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"hex/internal/config"
	"hex/internal/engine"
)

// runSessions is the CLI half of session restore: it lists what the TUI's
// /sessions command lists, and `hex --resume <id>` picks one up at startup, so
// a session can be quit and picked back up without hunting for the id in a
// modal.
func runSessions(args []string) int {
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex sessions: %v\n", err)
		return 1
	}
	store := engine.NewSessionStore(data_dir)
	list, err := store.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex sessions: %v\n", err)
		return 1
	}
	if len(list) == 0 {
		fmt.Println("no saved sessions")
		return 0
	}
	for _, meta := range list {
		fmt.Printf(
			"%s  %-15s %-22s %4d entries  %s\n",
			meta.ID,
			ageLabel(meta.UpdatedAt),
			truncateField(meta.Title, 22),
			meta.Entries,
			meta.Provider+"/"+meta.Model,
		)
	}
	return 0
}

// ageLabel renders a session's last activity as a short age, so the list
// reads as "which one did I mean" rather than as a wall of timestamps.
func ageLabel(updated_at time.Time) string {
	if updated_at.IsZero() {
		return "unknown"
	}
	elapsed := time.Since(updated_at)
	switch {
	case elapsed < time.Minute:
		return "just now"
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm ago", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(elapsed.Hours()/24))
	}
}

// truncateField shortens display text to a column budget, marking the cut.
func truncateField(text string, cols int) string {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) <= cols {
		return trimmed
	}
	return trimmed[:cols-1] + "…"
}
