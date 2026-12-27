package verify

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
)

// importersOf returns the source files that import one of the given paths.
//
// A language server publishes diagnostics only for documents it has open, so a
// change that breaks a file it did not touch is invisible unless that file is
// open too. Opening the whole workspace to catch it costs ~12s and reports the
// project's pre-existing findings on a 188-file repo, so instead we open the
// files that reference what changed — the ones a shape change can break. One
// hop only: transitive breakage is left to the project's own typecheck.
func importersOf(ctx context.Context, work_dir string, changed []string) []string {
	if len(changed) == 0 {
		return nil
	}
	pattern := importerPattern(changed)
	if pattern == "" {
		return nil
	}
	result, err := runCommandBounded(
		ctx, work_dir, adapter_bytes_max,
		"rg", "--files-with-matches", "--no-messages", pattern, ".",
	)
	if err != nil && result.ExitCode != 1 {
		return nil
	}
	changed_set := map[string]bool{}
	for _, path := range changed {
		changed_set[filepath.ToSlash(path)] = true
	}
	var importers []string
	for _, line := range strings.Split(string(result.Stdout), "\n") {
		path := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(line)), "./")
		if path == "" || changed_set[path] || IsExcludedPath(path) {
			continue
		}
		importers = append(importers, path)
	}
	sort.Strings(importers)
	return importers
}

// importerPattern matches an import of any changed module by its file stem.
// The stem is what appears in the specifier: `./components/Basket`, so
// matching "Basket" finds the importers without needing to resolve every
// import to a file.
func importerPattern(changed []string) string {
	var stems []string
	seen := map[string]bool{}
	for _, path := range changed {
		base := filepath.Base(path)
		stem := strings.TrimSuffix(base, filepath.Ext(base))
		if stem == "" || stem == "index" || seen[stem] {
			continue
		}
		seen[stem] = true
		stems = append(stems, regexpQuoteMeta(stem))
	}
	if len(stems) == 0 {
		return ""
	}
	return `(import|require|from)\s*\(?['"][^'"]*(` + strings.Join(stems, "|") + `)['"]`
}

// regexpQuoteMeta escapes regex metacharacters so a file stem cannot change
// the shape of the search.
func regexpQuoteMeta(text string) string {
	var builder strings.Builder
	for _, char := range text {
		switch char {
		case '.', '+', '*', '?', '(', ')', '[', ']', '{', '}', '^', '$', '|', '\\':
			builder.WriteByte('\\')
		}
		builder.WriteRune(char)
	}
	return builder.String()
}
