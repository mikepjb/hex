package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"hex/internal/engine"
	"hex/internal/verify"
)

func (reg *Registry) execRead(raw_args string) engine.ToolExecution {
	var args struct {
		Path       string  `json:"path"`
		Offset     *uint32 `json:"offset"`
		Limit      *uint32 `json:"limit"`
		ByteOffset *uint32 `json:"byte_offset"`
		ByteLimit  *uint32 `json:"byte_limit"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("read", err)
	}
	byte_mode := args.ByteOffset != nil || args.ByteLimit != nil
	if byte_mode && (args.Offset != nil || args.Limit != nil) {
		return toolError("read "+args.Path, errors.New("cannot mix line and byte pagination"))
	}
	resolved, err := reg.policy.ValidateReadPath(args.Path)
	if err != nil {
		return toolError("read "+args.Path, err)
	}
	content, err := readBoundedText(resolved, read_bytes_max)
	if err != nil {
		return toolError("read "+args.Path, err)
	}

	summary := "read " + displayPath(reg.policy.WorkDir, resolved)
	if byte_mode {
		const byte_page_max = 8 << 10
		var offset uint32
		if args.ByteOffset != nil {
			offset = *args.ByteOffset
		}
		limit := uint32(byte_page_max)
		if args.ByteLimit != nil && *args.ByteLimit > 0 {
			limit = min(*args.ByteLimit, limit)
		}
		start := int(min(offset, uint32(len(content))))
		end := min(start+int(limit), len(content))
		start = advancePastPartialRune(content, start)
		end = advancePastPartialRune(content, end)
		return engine.ToolExecution{Output: content[start:end], Summary: summary}
	}

	var offset uint32
	if args.Offset != nil {
		offset = *args.Offset
	}
	limit := read_lines_default
	if args.Limit != nil && *args.Limit > 0 {
		limit = min(*args.Limit, read_lines_max)
	}
	lines := strings.Split(content, "\n")
	start := int(min(offset, uint32(len(lines))))
	end := min(start+int(limit), len(lines))

	var builder strings.Builder
	for idx := start; idx < end; idx++ {
		fmt.Fprintf(&builder, "%5d|%s\n", idx+1, lines[idx])
	}
	return engine.ToolExecution{
		Output:  builder.String(),
		Summary: summary,
	}
}

func advancePastPartialRune(content string, offset int) int {
	if offset == len(content) || utf8.RuneStart(content[offset]) {
		return offset
	}
	for start := offset - 1; start >= max(0, offset-utf8.UTFMax+1); start-- {
		if utf8.RuneStart(content[start]) {
			_, size := utf8.DecodeRuneInString(content[start:])
			return max(offset, start+size)
		}
	}
	return offset
}

func (reg *Registry) execWrite(raw_args string) engine.ToolExecution {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("write", err)
	}
	if int64(len(args.Content)) > write_bytes_max {
		return toolError("write "+args.Path, errors.New("content exceeds maximum write size"))
	}
	resolved, err := reg.policy.ValidateWritePath(args.Path)
	if err != nil {
		return toolError("write "+args.Path, err)
	}
	previous, _ := readBoundedText(resolved, write_bytes_max)
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return toolError("write "+args.Path, err)
	}
	if err := os.WriteFile(resolved, []byte(args.Content), 0o644); err != nil {
		return toolError("write "+args.Path, err)
	}
	rel := displayPath(reg.policy.WorkDir, resolved)
	return reg.mutatedFileResult(
		"write",
		rel,
		fmt.Sprintf("wrote %s (%d bytes)", rel, len(args.Content)),
		buildUnifiedDiff(rel, previous, args.Content),
		args.Content,
	)
}

func (reg *Registry) execEdit(raw_args string) engine.ToolExecution {
	var args struct {
		Path       string `json:"path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("edit", err)
	}
	if args.OldString == "" {
		return toolError("edit "+args.Path, errors.New("old_string cannot be empty"))
	}
	resolved, err := reg.policy.ValidateWritePath(args.Path)
	if err != nil {
		return toolError("edit "+args.Path, err)
	}
	original, err := readBoundedText(resolved, write_bytes_max)
	if err != nil {
		return toolError("edit "+args.Path, err)
	}

	count := strings.Count(original, args.OldString)
	if count == 0 {
		return toolError("edit "+args.Path, errors.New("old_string not found in file"))
	}
	if count > 1 && !args.ReplaceAll {
		return toolError(
			"edit "+args.Path,
			fmt.Errorf("old_string matched %d times; specify more context or replace_all", count),
		)
	}
	updated := strings.Replace(original, args.OldString, args.NewString, 1)
	if args.ReplaceAll {
		updated = strings.ReplaceAll(original, args.OldString, args.NewString)
	}
	if err := os.WriteFile(resolved, []byte(updated), 0o644); err != nil {
		return toolError("edit "+args.Path, err)
	}
	rel := displayPath(reg.policy.WorkDir, resolved)
	return reg.mutatedFileResult(
		"edit",
		rel,
		fmt.Sprintf("edited %s (%d replacement(s))", rel, count),
		buildUnifiedDiff(rel, original, updated),
		updated,
	)
}

// mutatedFileResult builds the tool result for a file mutation and, when
// inline diagnostics are on, appends any rule violations in the new content
// to the output so the model sees them on the very next round instead of only
// in the post-turn verification pass.
func (reg *Registry) mutatedFileResult(
	tool_name string,
	rel_path string,
	output string,
	diff string,
	content string,
) engine.ToolExecution {
	diagnostics := reg.inlineDiagnostics(rel_path, content, diff)
	if len(diagnostics) == 0 {
		return engine.ToolExecution{
			Output:  output,
			Summary: tool_name + " " + rel_path,
			Diff:    diff,
			Mutated: true,
		}
	}
	return engine.ToolExecution{
		Output: fmt.Sprintf(
			"%s\nrule violations in %s (must be fixed):\n%s",
			output,
			rel_path,
			verify.FormatDiagnostics(diagnostics),
		),
		Summary: fmt.Sprintf("%s %s (%d diagnostics)", tool_name, rel_path, len(diagnostics)),
		Diff:    diff,
		Mutated: true,
		IsError: true,
	}
}

func (reg *Registry) inlineDiagnostics(rel_path, content, diff string) []verify.Diagnostic {
	reg.mu.RLock()
	enabled := reg.edit_diagnostics_on
	reg.mu.RUnlock()
	if !enabled {
		return nil
	}
	parsed, err := verify.ParseUnifiedDiff(diff)
	if err != nil {
		return nil
	}
	ranges := parsed.RangesByPath[rel_path]
	if len(ranges) == 0 {
		return nil
	}
	return verify.CheckFile(rel_path, content, ranges, verify.DefaultOptions(reg.policy.WorkDir))
}

func readBoundedText(path string, bytes_max int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("path is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, bytes_max+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > bytes_max {
		return "", fmt.Errorf("file exceeds %d byte read limit", bytes_max)
	}
	return string(data), nil
}

func displayPath(work_dir string, resolved string) string {
	if rel, err := filepath.Rel(work_dir, resolved); err == nil &&
		!strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return resolved
}

func buildUnifiedDiff(rel_path string, before string, after string) string {
	old_lines := strings.Split(before, "\n")
	new_lines := strings.Split(after, "\n")

	prefix := 0
	for prefix < len(old_lines) && prefix < len(new_lines) &&
		old_lines[prefix] == new_lines[prefix] {
		prefix++
	}
	old_end := len(old_lines)
	new_end := len(new_lines)
	for old_end > prefix && new_end > prefix &&
		old_lines[old_end-1] == new_lines[new_end-1] {
		old_end--
		new_end--
	}

	var builder strings.Builder
	fmt.Fprintf(&builder, "--- a/%s\n+++ b/%s\n", rel_path, rel_path)
	anchors := uniqueDiffLines(old_lines[prefix:old_end])
	new_positions := uniqueDiffLines(new_lines[prefix:new_end])
	old_start, new_start := prefix, prefix
	for new_index := prefix; new_index < new_end; new_index++ {
		line := new_lines[new_index]
		old_offset := anchors[line]
		if old_offset == 0 || new_positions[line] == 0 {
			continue
		}
		old_index := prefix + old_offset - 1
		if old_index < old_start {
			continue
		}
		writeDiffHunk(&builder, old_start, new_start,
			old_lines[old_start:old_index], new_lines[new_start:new_index])
		old_start, new_start = old_index+1, new_index+1
	}
	writeDiffHunk(&builder, old_start, new_start,
		old_lines[old_start:old_end], new_lines[new_start:new_end])
	return strings.TrimRight(builder.String(), "\n")
}

func uniqueDiffLines(lines []string) map[string]int {
	positions := make(map[string]int, len(lines))
	for index, line := range lines {
		if _, exists := positions[line]; exists {
			positions[line] = 0
			continue
		}
		positions[line] = index + 1
	}
	return positions
}

func writeDiffHunk(
	builder *strings.Builder, old_start, new_start int, old_lines, new_lines []string,
) {
	if len(old_lines)+len(new_lines) == 0 {
		return
	}
	fmt.Fprintf(builder, "@@ -%d,%d +%d,%d @@\n",
		old_start+1, len(old_lines), new_start+1, len(new_lines))
	for _, line := range old_lines {
		fmt.Fprintf(builder, "-%s\n", line)
	}
	for _, line := range new_lines {
		fmt.Fprintf(builder, "+%s\n", line)
	}
}
