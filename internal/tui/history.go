package tui

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

const history_entries_max int = 500

// InputHistory stores submitted prompts for Up/Down recall. Browsing keeps the
// in-progress draft so leaving history restores what the user was typing.
type InputHistory struct {
	entries   []string
	path      string
	cursor    int
	draft     string
	browsing  bool
	append_io bool
}

// NewInputHistory loads persisted prompts from path and returns a ready
// history. A missing or unreadable file yields an empty history.
func NewInputHistory(path string) *InputHistory {
	history := &InputHistory{
		entries:   nil,
		path:      strings.TrimSpace(path),
		cursor:    -1,
		draft:     "",
		browsing:  false,
		append_io: true,
	}
	history.load()
	return history
}

func (history *InputHistory) load() {
	if history.path == "" {
		return
	}
	file, err := os.Open(history.path)
	if err != nil {
		return
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 4096), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		history.entries = append(history.entries, unescapeHistoryLine(line))
	}
	if len(history.entries) > history_entries_max {
		history.entries = history.entries[len(history.entries)-history_entries_max:]
	}
}

// Add records a submitted prompt, skipping consecutive duplicates the way
// readline history does, and persists it when a path is configured.
func (history *InputHistory) Add(prompt string) {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return
	}
	if len(history.entries) > 0 && history.entries[len(history.entries)-1] == trimmed {
		history.Reset()
		return
	}
	history.entries = append(history.entries, trimmed)
	if len(history.entries) > history_entries_max {
		history.entries = history.entries[len(history.entries)-history_entries_max:]
	}
	history.Reset()
	history.appendLine(trimmed)
}

// Reset leaves history browsing and forgets any saved draft.
func (history *InputHistory) Reset() {
	history.cursor = -1
	history.browsing = false
	history.draft = ""
}

// Previous returns the next older entry. draft is captured on the first step
// into history so Next can restore it.
func (history *InputHistory) Previous(draft string) (string, bool) {
	if len(history.entries) == 0 {
		return "", false
	}
	next := len(history.entries) - 1
	if history.browsing {
		if history.cursor <= 0 {
			return history.entries[0], true
		}
		next = history.cursor - 1
	} else {
		history.draft = draft
		history.browsing = true
	}
	history.cursor = next
	return history.entries[next], true
}

// Next moves toward newer entries and returns the original draft once the
// newest entry is passed.
func (history *InputHistory) Next() (string, bool) {
	if !history.browsing {
		return "", false
	}
	if history.cursor < len(history.entries)-1 {
		history.cursor++
		return history.entries[history.cursor], true
	}
	draft := history.draft
	history.Reset()
	return draft, true
}

func (history *InputHistory) Browsing() bool {
	return history.browsing
}

func (history *InputHistory) Entries() []string {
	return history.entries
}

func (history *InputHistory) appendLine(prompt string) {
	if !history.append_io || history.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(history.path), 0o700); err != nil {
		return
	}
	file, err := os.OpenFile(history.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = file.Close() }()
	_, _ = file.WriteString(escapeHistoryLine(prompt) + "\n")
}

// escapeHistoryLine keeps multi-line prompts on one line so the JSONL-like
// history file stays line-oriented and trivially parseable.
func escapeHistoryLine(prompt string) string {
	replacer := strings.NewReplacer("\\", "\\\\", "\n", "\\n", "\r", "\\r")
	return replacer.Replace(prompt)
}

func unescapeHistoryLine(line string) string {
	replacer := strings.NewReplacer("\\n", "\n", "\\r", "\r", "\\\\", "\\")
	return replacer.Replace(line)
}
