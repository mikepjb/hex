package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"hex/internal/engine"
)

func (reg *Registry) execRead(raw_args string) engine.ToolExecution {
	var args struct {
		Path   string `json:"path"`
		Offset uint32 `json:"offset"`
		Limit  uint32 `json:"limit"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("read", err)
	}
	resolved, err := reg.policy.ValidateReadPath(args.Path)
	if err != nil {
		return toolError("read "+args.Path, err)
	}
	content, err := readBoundedText(resolved, read_bytes_max)
	if err != nil {
		return toolError("read "+args.Path, err)
	}

	limit := args.Limit
	if limit == 0 {
		limit = read_lines_default
	}
	if limit > read_lines_max {
		limit = read_lines_max
	}
	lines := strings.Split(content, "\n")
	start := min(int(args.Offset), len(lines))
	end := min(start+int(limit), len(lines))

	var builder strings.Builder
	for idx := start; idx < end; idx++ {
		fmt.Fprintf(&builder, "%5d|%s\n", idx+1, lines[idx])
	}
	return engine.ToolExecution{
		Output:  builder.String(),
		Summary: "read " + displayPath(reg.policy.WorkDir, resolved),
	}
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
	return engine.ToolExecution{
		Output:  fmt.Sprintf("wrote %s (%d bytes)", rel, len(args.Content)),
		Summary: "write " + rel,
		Diff:    buildUnifiedDiff(rel, previous, args.Content),
		Mutated: true,
	}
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
	return engine.ToolExecution{
		Output:  fmt.Sprintf("edited %s (%d replacement(s))", rel, count),
		Summary: "edit " + rel,
		Diff:    buildUnifiedDiff(rel, original, updated),
		Mutated: true,
	}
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
	fmt.Fprintf(
		&builder,
		"@@ -%d,%d +%d,%d @@\n",
		prefix+1,
		old_end-prefix,
		prefix+1,
		new_end-prefix,
	)
	for idx := prefix; idx < old_end; idx++ {
		builder.WriteString("-" + old_lines[idx] + "\n")
	}
	for idx := prefix; idx < new_end; idx++ {
		builder.WriteString("+" + new_lines[idx] + "\n")
	}
	return strings.TrimRight(builder.String(), "\n")
}
