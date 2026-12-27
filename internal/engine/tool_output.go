package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	tool_output_inline_bytes_max  int64 = 64 << 10
	tool_output_preview_bytes_max int64 = 16 << 10
	tool_output_spill_bytes_max   int64 = 512 << 10
)

func boundToolOutput(store *SessionStore, session_id string, output string) string {
	if int64(len(output)) <= tool_output_inline_bytes_max {
		return output
	}
	note := "full output unavailable"
	if store != nil && int64(len(output)) <= tool_output_spill_bytes_max {
		if path, err := store.spillToolOutput(session_id, output); err == nil {
			note = fmt.Sprintf(
				"saved all %d bytes to %q; read with byte_limit=8192, byte_offset=0,8192,...",
				len(output), path,
			)
		}
	} else if int64(len(output)) > tool_output_spill_bytes_max {
		note = "output exceeded spill size limit"
	}
	marker := fmt.Sprintf("\n[output truncated; %s]\n", note)
	if int64(len(marker)) >= tool_output_preview_bytes_max/2 {
		marker = "\n[output truncated; spill path too long]\n"
	}
	length := (int(tool_output_preview_bytes_max) - len(marker)) / 2
	head, tail := length, len(output)-length
	for head > 0 && !utf8.RuneStart(output[head]) {
		head--
	}
	for tail < len(output) && !utf8.RuneStart(output[tail]) {
		tail++
	}
	return strings.ToValidUTF8(output[:head], "?") + marker + strings.ToValidUTF8(output[tail:], "?")
}

// sanitizeToolPreview makes streamed tool output safe to place in a frame. A
// command writes whatever bytes it likes, so the tail can carry escape
// sequences and control bytes that would move the terminal's cursor or repaint
// cells the renderer already counted. Escape sequences are dropped, a lone
// carriage return becomes a line break (a progress bar rewrites one line, and
// keeping the CR would make the row lie about its own width), and the remaining
// control bytes are removed.
func sanitizeToolPreview(text string) string {
	var builder strings.Builder
	builder.Grow(len(text))
	for index := 0; index < len(text); {
		char := text[index]
		switch {
		case char == '\x1b':
			index = skipEscapeSequence(text, index)
		case char == '\r':
			if index+1 < len(text) && text[index+1] == '\n' {
				index++
				continue
			}
			builder.WriteByte('\n')
			index++
		case char == '\n' || char == '\t':
			builder.WriteByte(char)
			index++
		case char < 0x20 || char == 0x7F:
			index++
		default:
			r, size := utf8.DecodeRuneInString(text[index:])
			if r >= 0x80 && r <= 0x9F {
				index += size
				continue
			}
			builder.WriteRune(r)
			index += size
		}
	}
	return builder.String()
}

// skipEscapeSequence returns the index just past the escape sequence starting
// at text[index]. A CSI runs to its final byte, an OSC to BEL or ST, and any
// other introducer consumes exactly the byte after the ESC, so no sequence can
// swallow the text behind it.
func skipEscapeSequence(text string, index int) int {
	index++
	if index >= len(text) {
		return index
	}
	switch text[index] {
	case '[':
		index++
		for index < len(text) && text[index] >= 0x20 && text[index] <= 0x3F {
			index++
		}
		if index < len(text) {
			index++
		}
		return index
	case ']':
		index++
		for index < len(text) {
			if text[index] == '\a' {
				return index + 1
			}
			if text[index] == '\x1b' && index+1 < len(text) && text[index+1] == '\\' {
				return index + 2
			}
			index++
		}
		return index
	default:
		return index + 1
	}
}

func (store *SessionStore) spillToolOutput(session_id string, output string) (string, error) {
	if err := validateSessionID(session_id); err != nil {
		return "", err
	}
	directory := filepath.Join(store.dir, "tool-output", session_id)
	if err := os.MkdirAll(directory, session_dir_mode); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(directory, "result-*.txt")
	if err != nil {
		return "", err
	}
	_, write_err := file.WriteString(output)
	close_err := file.Close()
	if write_err != nil || close_err != nil {
		_ = os.Remove(file.Name())
		if write_err != nil {
			return "", write_err
		}
		return "", close_err
	}
	return file.Name(), nil
}
