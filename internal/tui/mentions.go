package tui

import (
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

const (
	mention_scan_files_max int = 2000
	mention_popup_max      int = 6
)

func ScanWorkspaceFiles(work_dir string) []string {
	if strings.TrimSpace(work_dir) == "" {
		return nil
	}
	var files []string
	_ = filepath.WalkDir(work_dir, func(path string, entry fs.DirEntry, walk_err error) error {
		if walk_err != nil {
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" ||
				name == "bin" || name == ".zig-cache" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(work_dir, path)
		if err != nil {
			return nil
		}
		files = append(files, filepath.ToSlash(rel))
		if len(files) >= mention_scan_files_max {
			return fs.SkipAll
		}
		return nil
	})
	sort.Strings(files)
	return files
}

// ActiveAtQuery detects an in-progress `@query` token ending at cursor.
func ActiveAtQuery(runes []rune, cursor int) (string, int, bool) {
	if cursor <= 0 || cursor > len(runes) {
		return "", 0, false
	}
	start := cursor
	for start > 0 && runes[start-1] != ' ' && runes[start-1] != '\n' && runes[start-1] != '\t' {
		start--
	}
	if start >= cursor || runes[start] != '@' {
		return "", 0, false
	}
	return string(runes[start+1 : cursor]), start, true
}

func FilterFiles(files []string, query string, max_items int) []string {
	if max_items <= 0 || len(files) == 0 {
		return nil
	}
	lower_q := strings.ToLower(strings.TrimSpace(query))
	if lower_q == "" {
		limit := min(len(files), max_items)
		result := make([]string, limit)
		copy(result, files[:limit])
		return result
	}
	type scored struct {
		path  string
		score int
	}
	var matches []scored
	for _, file := range files {
		lower_f := strings.ToLower(file)
		base := strings.ToLower(filepath.Base(file))
		switch {
		case strings.HasPrefix(base, lower_q):
			matches = append(matches, scored{path: file, score: 3})
		case strings.Contains(lower_f, lower_q):
			matches = append(matches, scored{path: file, score: 2})
		case isSubsequence(lower_q, lower_f):
			matches = append(matches, scored{path: file, score: 1})
		}
	}
	sort.SliceStable(matches, func(left int, right int) bool {
		if matches[left].score != matches[right].score {
			return matches[left].score > matches[right].score
		}
		return len(matches[left].path) < len(matches[right].path)
	})
	limit := min(len(matches), max_items)
	result := make([]string, limit)
	for idx := range limit {
		result[idx] = matches[idx].path
	}
	return result
}

func isSubsequence(needle string, haystack string) bool {
	if needle == "" {
		return true
	}
	n_idx := 0
	for h_idx := 0; h_idx < len(haystack) && n_idx < len(needle); h_idx++ {
		if haystack[h_idx] == needle[n_idx] {
			n_idx++
		}
	}
	return n_idx == len(needle)
}
