package main

import (
	"errors"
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

// resumeFlag is --resume with an optional value: a bare `--resume` means "the
// session I was last in", which is the common case after quitting one by
// accident. flag cannot express an optional argument, so the flag records that
// it was set and the id separately.
type resumeFlag struct {
	set bool
	id  string
}

func (flag *resumeFlag) String() string { return flag.id }

func (flag *resumeFlag) Set(value string) error {
	flag.set = true
	flag.id = strings.TrimSpace(value)
	return nil
}

// IsBoolFlag lets flag accept --resume with nothing after it. The value then
// stays empty and resolveResumeID picks the most recent session.
func (flag *resumeFlag) IsBoolFlag() bool { return true }

// resolveResumeID turns an empty --resume into the most recently updated
// session, and a unique prefix into the full id, so `hex --resume 83c5` works
// on ids nobody types in full.
func resolveResumeID(data_dir string, arg string) (string, error) {
	store := engine.NewSessionStore(data_dir)
	list, err := store.List()
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "", errors.New("no saved sessions to restore")
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		return list[0].ID, nil
	}
	var matches []string
	for _, meta := range list {
		if meta.ID == trimmed {
			return meta.ID, nil
		}
		if strings.HasPrefix(meta.ID, trimmed) {
			matches = append(matches, meta.ID)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no session matches %q", trimmed)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("%q matches %d sessions; use a longer prefix", trimmed, len(matches))
	}
}
