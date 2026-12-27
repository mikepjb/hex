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
