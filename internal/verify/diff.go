package verify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type DiffResult struct {
	RangesByPath       map[string][]LineRange
	AddedNonBlankLines uint32
	// HandoffDocLines counts added lines in working-notes docs, reported to the
	// author but never charged to the change-block budget.
	HandoffDocLines uint32
}

// proseExtensions are documentation files: their lines are never wrapped to the
// code line-length rule (markdown tables and links routinely exceed it).
var proseExtensions = []string{".md", ".markdown", ".txt", ".rst", ".adoc"}

// handoffDocPrefixes are the working-notes documents an agent writes for its
// own continuation (HANDOFF.md, COMPACTION_HANDOFF.md, NOTES.md, ...). Their
// lines are not code under review, so charging them to the change-block budget
// would make writing the handoff the very thing that trips the limit.
var handoffDocPrefixes = []string{"handoff", "compaction_handoff", "notes", "todo"}

// isHandoffDoc reports whether the base name is a working-notes document.
func isHandoffDoc(base string) bool {
	lower := strings.ToLower(base)
	ext := filepath.Ext(lower)
	if !isProsePath(lower) {
		return false
	}
	stem := strings.TrimSuffix(lower, ext)
	for _, prefix := range handoffDocPrefixes {
		if stem == prefix || strings.HasPrefix(stem, prefix+"_") {
			return true
		}
	}
	return false
}

func isProsePath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	for _, prose_ext := range proseExtensions {
		if ext == prose_ext {
			return true
		}
	}
	return false
}

func IsExcludedPath(path string) bool {
	cleaned := filepath.ToSlash(strings.TrimPrefix(path, "./"))
	base := filepath.Base(cleaned)
	excluded_prefixes := []string{"vendor/", "LICENSES/", ".git/", "node_modules/"}
	for _, prefix := range excluded_prefixes {
		if strings.HasPrefix(cleaned, prefix) {
			return true
		}
	}
	excluded_files := []string{
		"LICENSE",
		"LICENSE.txt",
		"LICENSE.md",
		"go.sum",
		"package-lock.json",
		"pnpm-lock.yaml",
		"yarn.lock",
	}
	for _, name := range excluded_files {
		if base == name {
			return true
		}
	}
	return false
}

func ParseUnifiedDiff(diff_text string) (DiffResult, error) {
	result := DiffResult{RangesByPath: make(map[string][]LineRange)}
	current_path := ""
	lines := strings.Split(diff_text, "\n")

	for _, line := range lines {
		if strings.HasPrefix(line, "+++ b/") {
			current_path = strings.TrimPrefix(line, "+++ b/")
			continue
		}
		if strings.HasPrefix(line, "+++ /dev/null") {
			current_path = ""
			continue
		}
		if strings.HasPrefix(line, "@@ ") && current_path != "" {
			// Working notes hold no code, so there is nothing to scan and no
			// ranges to record for them.
			if isHandoffDoc(filepath.Base(current_path)) {
				continue
			}
			line_range, ok, err := parseHunkHeader(line)
			if err != nil {
				return DiffResult{}, err
			}
			if ok {
				result.RangesByPath[current_path] = append(
					result.RangesByPath[current_path],
					line_range,
				)
			}
			continue
		}
		if current_path == "" || IsExcludedPath(current_path) {
			continue
		}
		added := strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") &&
			strings.TrimSpace(line[1:]) != ""
		if !added {
			continue
		}
		// Handoff docs are counted separately so writing the handoff for a
		// block never eats the budget for the code in that block.
		if isHandoffDoc(filepath.Base(current_path)) {
			result.HandoffDocLines++
			continue
		}
		result.AddedNonBlankLines++
	}
	return result, nil
}

func parseHunkHeader(header string) (LineRange, bool, error) {
	plus_index := strings.Index(header, "+")
	if plus_index < 0 {
		return LineRange{}, false, fmt.Errorf("missing '+' in hunk header: %s", header)
	}
	rest := header[plus_index+1:]
	space_index := strings.Index(rest, " ")
	if space_index < 0 {
		return LineRange{}, false, fmt.Errorf("malformed hunk header: %s", header)
	}
	token := rest[:space_index]
	parts := strings.SplitN(token, ",", 2)

	start_val, err := strconv.ParseUint(parts[0], 10, 32)
	if err != nil {
		return LineRange{}, false, fmt.Errorf("invalid hunk start %q: %w", parts[0], err)
	}
	count_val := uint64(1)
	if len(parts) == 2 {
		count_val, err = strconv.ParseUint(parts[1], 10, 32)
		if err != nil {
			return LineRange{}, false, fmt.Errorf("invalid hunk count %q: %w", parts[1], err)
		}
	}
	if count_val == 0 {
		return LineRange{}, false, nil
	}
	start := uint32(start_val)
	end := start + uint32(count_val) - 1
	return LineRange{Start: start, End: end}, true, nil
}

func CollectDiff(ctx context.Context, options Options) (DiffResult, error) {
	timeout := time.Duration(options.TimeoutMsMax) * time.Millisecond
	run_ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	diff_bytes, err := runGitBounded(
		run_ctx,
		options.WorkDir,
		diff_bytes_max,
		"diff", "HEAD", "-U0", "--no-color",
	)
	if err != nil {
		return DiffResult{}, err
	}
	result, err := ParseUnifiedDiff(string(diff_bytes))
	if err != nil {
		return DiffResult{}, err
	}

	untracked_bytes, err := runGitBounded(
		run_ctx,
		options.WorkDir,
		diff_bytes_max,
		"ls-files", "--others", "--exclude-standard",
	)
	if err != nil {
		return DiffResult{}, err
	}
	if err := mergeUntrackedFiles(options.WorkDir, string(untracked_bytes), &result); err != nil {
		return DiffResult{}, err
	}
	return result, nil
}

func mergeUntrackedFiles(work_dir string, list_output string, result *DiffResult) error {
	for _, raw_path := range strings.Split(list_output, "\n") {
		path := strings.TrimSpace(raw_path)
		if path == "" || IsExcludedPath(path) {
			continue
		}
		content, ok, err := readBoundedFile(filepath.Join(work_dir, path), file_bytes_max)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		lines := strings.Split(content, "\n")
		line_count := uint32(len(lines))
		if isHandoffDoc(filepath.Base(path)) {
			// Working notes: still read so they can be reported, but never
			// scanned for code diagnostics and never charged to the budget.
			for _, line := range lines {
				if strings.TrimSpace(line) != "" {
					result.HandoffDocLines++
				}
			}
		} else {
			result.RangesByPath[path] = []LineRange{{Start: 1, End: line_count}}
			for _, line := range lines {
				if strings.TrimSpace(line) != "" {
					result.AddedNonBlankLines++
				}
			}
		}
	}
	return nil
}

func runGitBounded(
	ctx context.Context,
	work_dir string,
	bytes_max uint64,
	args ...string,
) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = work_dir

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	limited := io.LimitReader(stdout, int64(bytes_max)+1)
	data, read_err := io.ReadAll(limited)
	wait_err := cmd.Wait()

	if read_err != nil {
		return nil, read_err
	}
	if uint64(len(data)) > bytes_max {
		return nil, fmt.Errorf("git %s output exceeded %d bytes", args[0], bytes_max)
	}
	if wait_err != nil {
		return nil, fmt.Errorf("git %s failed: %w: %s", args[0], wait_err, stderr.String())
	}
	return data, nil
}

func readBoundedFile(full_path string, bytes_max uint64) (string, bool, error) {
	info, err := os.Stat(full_path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	if info.IsDir() || uint64(info.Size()) > bytes_max {
		return "", false, nil
	}
	data, err := os.ReadFile(full_path)
	if err != nil {
		return "", false, err
	}
	// Skip binary files to avoid false positives from non-source assets.
	if bytes.IndexByte(data, 0) >= 0 {
		return "", false, nil
	}
	return string(data), true, nil
}
