package verify

import (
	"context"
	"strconv"
	"strings"
)

// ZigFmtAdapter runs `zig fmt --check` over the changed Zig files. zig fmt
// lists the files it would rewrite and exits non-zero when the list is not
// empty, so the list itself is the report; there is no per-line diff to
// attribute, which makes a format finding whole-file.
type ZigFmtAdapter struct{}

func (adapter *ZigFmtAdapter) Name() string {
	return "zig fmt"
}

func (adapter *ZigFmtAdapter) Languages() []string {
	return []string{".zig", ".zon"}
}

func (adapter *ZigFmtAdapter) Gate() Gate {
	return GateLint
}

func (adapter *ZigFmtAdapter) Available(work_dir string) bool {
	return probeBinary(work_dir, "zig") != ""
}

func (adapter *ZigFmtAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	paths := request.pathsFor(adapter.Languages())
	if len(paths) == 0 {
		return nil, nil
	}
	binary := resolveBinary(request.WorkDir, "zig")
	args := append([]string{"fmt", "--check"}, paths...)
	result, err := runCommandBounded(
		ctx, request.WorkDir, adapter_bytes_max, binary, args...,
	)
	if err != nil {
		return nil, err
	}
	// A file zig cannot parse is reported on stderr and listed nowhere on
	// stdout: that is the syntax check's finding, not a formatting one.
	return zigFmtDiagnostics(string(result.Stdout), request.WorkDir), nil
}

// zigFmtDiagnostics turns zig fmt's list of non-conforming files into one
// diagnostic per file. The finding spans the whole file because `--check`
// reports only that the file differs, not which lines differ, so the range
// filter cannot narrow it any further than "this file changed".
func zigFmtDiagnostics(list_output string, work_dir string) []Diagnostic {
	var diagnostics []Diagnostic
	seen := map[string]bool{}
	for _, text := range strings.Split(list_output, "\n") {
		path := relativePath(strings.TrimSpace(text), work_dir)
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		diagnostics = append(diagnostics, Diagnostic{
			Path:      path,
			LineStart: 1,
			LineEnd:   zigWholeFileLines,
			Column:    1,
			Rule:      "zig-fmt",
			Message:   "file is not zig fmt-formatted; run zig fmt",
			Gate:      GateLint,
		})
	}
	return diagnostics
}

// ZigAstCheckAdapter runs `zig ast-check` on each changed Zig file. It
// reports the syntax errors that can be found from the source alone, without
// a target or a build, which is the fastest tier that catches a broken edit.
type ZigAstCheckAdapter struct{}

func (adapter *ZigAstCheckAdapter) Name() string {
	return "zig ast-check"
}

func (adapter *ZigAstCheckAdapter) Languages() []string {
	return []string{".zig", ".zon"}
}

func (adapter *ZigAstCheckAdapter) Gate() Gate {
	return GateLint
}

func (adapter *ZigAstCheckAdapter) Available(work_dir string) bool {
	return probeBinary(work_dir, "zig") != ""
}

// Run checks the changed files one at a time: `zig ast-check` takes a single
// positional file and rejects a second one, so there is no batched form to
// use.
func (adapter *ZigAstCheckAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	paths := request.pathsFor(adapter.Languages())
	if len(paths) == 0 {
		return nil, nil
	}
	binary := resolveBinary(request.WorkDir, "zig")
	var diagnostics []Diagnostic
	for _, path := range paths {
		if ctx.Err() != nil {
			return diagnostics, ctx.Err()
		}
		result, err := runCommandBounded(
			ctx, request.WorkDir, adapter_bytes_max,
			binary, "ast-check", path,
		)
		if err != nil {
			return diagnostics, err
		}
		if result.ExitCode == 0 {
			continue
		}
		diagnostics = append(
			diagnostics,
			zigAstCheckDiagnostics(string(result.Stderr), request.WorkDir, path)...,
		)
	}
	return diagnostics, nil
}

// zigWholeFileLines is the span a whole-file finding reports, so a change to
// any line of the file keeps it.
const zigWholeFileLines uint32 = 1_000_000

// zigAstCheckDiagnostics parses `zig ast-check`'s stderr. The tool prints a
// "path:line:column: error: message" header followed by the offending source
// line and a caret, so the header is the finding and the rest is context.
func zigAstCheckDiagnostics(
	stderr_text string,
	work_dir string,
	fallback_path string,
) []Diagnostic {
	var diagnostics []Diagnostic
	for _, text := range strings.Split(stderr_text, "\n") {
		path, line, column, message, ok := parseZigAstCheckLine(text)
		if !ok {
			continue
		}
		diagnostics = append(diagnostics, Diagnostic{
			Path:      relativePath(path, work_dir),
			LineStart: line,
			LineEnd:   line,
			Column:    column,
			Rule:      "zig-ast-check",
			Message:   message,
			Gate:      GateLint,
		})
	}
	if len(diagnostics) == 0 {
		// The tool failed without a position it could attribute — a missing
		// file, an unreadable one. Report it against the file it was asked
		// about rather than dropping the failure on the floor.
		return []Diagnostic{{
			Path:      relativePath(fallback_path, work_dir),
			LineStart: 1,
			LineEnd:   1,
			Column:    1,
			Rule:      "zig-ast-check",
			Message:   strings.TrimSpace(firstNonEmptyLine(stderr_text)),
			Gate:      GateLint,
		}}
	}
	return diagnostics
}

// parseZigAstCheckLine reads one "path:line:column: error: message" header.
func parseZigAstCheckLine(text string) (
	path string,
	line uint32,
	column uint32,
	message string,
	ok bool,
) {
	marker := ": error: "
	index := strings.Index(text, marker)
	if index < 0 {
		return "", 0, 0, "", false
	}
	head := text[:index]
	message = strings.TrimSpace(text[index+len(marker):])
	if message == "" {
		return "", 0, 0, "", false
	}
	rest, column_text, cut_ok := cutLast(head, ":")
	if !cut_ok {
		return "", 0, 0, "", false
	}
	path, line_text, cut_ok := cutLast(rest, ":")
	if !cut_ok || path == "" {
		return "", 0, 0, "", false
	}
	line_value, line_err := parseUint32(line_text)
	column_value, column_err := parseUint32(column_text)
	if line_err != nil || column_err != nil {
		return "", 0, 0, "", false
	}
	return path, line_value, column_value, message, true
}

// firstNonEmptyLine is the message to fall back to when a tool failed without
// a position; zig puts the useful text on the first line it prints.
func firstNonEmptyLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return "zig ast-check failed"
}

// parseUint32 reads a decimal field of a tool-reported position, where the
// tool may print a number wider than the type it means.
func parseUint32(text string) (uint32, error) {
	value, err := strconv.ParseUint(strings.TrimSpace(text), 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(value), nil
}
