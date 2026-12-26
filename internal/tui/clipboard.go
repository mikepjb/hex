package tui

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const clipboard_timeout_ms uint32 = 2_000

type CopyFunc func(text string) error

func CopyToClipboard(text string) error {
	if text == "" {
		return errors.New("nothing to copy")
	}
	candidates := clipboardCommands()
	for _, spec := range candidates {
		if _, err := exec.LookPath(spec[0]); err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(
			context.Background(),
			time.Duration(clipboard_timeout_ms)*time.Millisecond,
		)
		cmd := exec.CommandContext(ctx, spec[0], spec[1:]...)
		cmd.Stdin = strings.NewReader(text)
		err := cmd.Run()
		cancel()
		if err == nil {
			return nil
		}
	}
	return errors.New("no clipboard utility found (install pbcopy, wl-copy, xclip, or xsel)")
}

func clipboardCommands() [][]string {
	if runtime.GOOS == "darwin" {
		return [][]string{{"pbcopy"}}
	}
	return [][]string{
		{"wl-copy"},
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
	}
}

func OSC52Sequence(text string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	return fmt.Sprintf("\x1b]52;c;%s\a", encoded)
}

func StripANSI(text string) string {
	var builder strings.Builder
	in_escape := false
	for index := 0; index < len(text); index++ {
		char := text[index]
		if char == '\x1b' {
			in_escape = true
			continue
		}
		if in_escape {
			if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') {
				in_escape = false
			}
			continue
		}
		builder.WriteByte(char)
	}
	return builder.String()
}

// ExtractSelection pulls plain text from a 0-based (col, row) drag selection
// across rendered screen lines, normalizing reversed drags automatically.
// Mouse columns are terminal columns, so a wide glyph counts as the two
// columns it occupies rather than the one rune it is.
func ExtractSelection(
	plain_lines []string,
	start_col int,
	start_row int,
	end_col int,
	end_row int,
) string {
	if len(plain_lines) == 0 {
		return ""
	}
	if start_row > end_row || (start_row == end_row && start_col > end_col) {
		start_row, end_row = end_row, start_row
		start_col, end_col = end_col, start_col
	}
	start_row = max(0, min(start_row, len(plain_lines)-1))
	end_row = max(0, min(end_row, len(plain_lines)-1))

	var out []string
	for row := start_row; row <= end_row; row++ {
		runes := []rune(plain_lines[row])
		col_from := 0
		col_to := len(runes)
		if row == start_row {
			col_from = columnRuneIndex(runes, start_col)
		}
		if row == end_row {
			col_to = max(col_from, columnRuneIndex(runes, end_col+1))
		}
		segment := strings.TrimRight(string(runes[col_from:col_to]), " ")
		out = append(out, segment)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// columnRuneIndex returns the index of the first rune that begins at or after
// the given terminal column, clamped to the line. A column landing inside a
// wide glyph selects that whole glyph, so a drag can never split one in half.
func columnRuneIndex(runes []rune, column int) int {
	cols := 0
	idx := 0
	for idx < len(runes) {
		step := nextColumns(runes[idx], cols)
		if cols+step > column {
			break
		}
		cols += step
		idx++
	}
	return idx
}

func ExtractLastCodeBlock(markdown string) (string, bool) {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	in_fence := false
	var current []string
	last := ""
	found := false

	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			if !in_fence {
				in_fence = true
				current = nil
			} else {
				in_fence = false
				last = strings.Join(current, "\n")
				found = true
			}
			continue
		}
		if in_fence {
			current = append(current, line)
		}
	}
	return last, found
}
