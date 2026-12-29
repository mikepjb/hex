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
//
// It must not implement IsBoolFlag: that is what makes flag stop looking for a
// value, so `--resume ee93d97a800ce396` arrived as an empty value plus a
// positional argument and resolveResumeID was asked for a session named
// "true". The id is taken positionally instead, in resumeSessionArg.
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

// normalizeResumeArgs rewrites a bare --resume to --resume= before flag sees
// it, because flag cannot tell an optional value from no value: with
// IsBoolFlag the following id became a positional argument, and without it a
// bare --resume is refused as missing an argument. The empty value then means
// "most recent session". Everything after a "--" terminator is left alone.
func normalizeResumeArgs(args []string) []string {
	normalized := make([]string, 0, len(args))
	for idx, arg := range args {
		if arg == "--" {
			return append(normalized, args[idx:]...)
		}
		if arg == "-resume" || arg == "--resume" {
			arg = "--resume="
		}
		normalized = append(normalized, arg)
	}
	return normalized
}

// resumeSessionArg merges the two ways an id reaches --resume: as the flag's
// value when it is written `--resume=<id>`, and as the next argument when it is
// written `--resume <id>`. With neither, the flag alone means "most recent".
func resumeSessionArg(flag resumeFlag, positional []string) (string, error) {
	arg := strings.TrimSpace(flag.id)
	if len(positional) > 0 {
		if arg != "" {
			return "", errors.New("--resume takes one session id, not both a value and an argument")
		}
		arg = strings.TrimSpace(positional[0])
		if len(positional) > 1 {
			return "", errors.New("--resume takes one session id")
		}
	}
	return arg, nil
}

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
