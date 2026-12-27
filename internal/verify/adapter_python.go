package verify

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// RuffAdapter runs ruff over the changed Python files with Hex's own selection
// rather than the project's, so the same rules apply to every repo the way the
// biome baseline does for TypeScript. ruff is the independent layer: it needs
// no project config and reports through a stable JSON shape.
type RuffAdapter struct{}

func (adapter *RuffAdapter) Name() string {
	return "ruff"
}

func (adapter *RuffAdapter) Languages() []string {
	return []string{".py", ".pyi"}
}

func (adapter *RuffAdapter) Gate() Gate {
	return GateLint
}

func (adapter *RuffAdapter) Available(work_dir string) bool {
	return probeBinary(work_dir, "ruff") != ""
}

func (adapter *RuffAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	paths := request.pathsFor(adapter.Languages())
	if len(paths) == 0 {
		return nil, nil
	}
	binary := probeBinary(request.WorkDir, "ruff")
	args := append([]string{
		"check",
		// The project's own pyproject.toml is not what this check enforces:
		// a repo that turns a rule off for itself must not be able to turn it
		// off for Hex, the same reason biome runs with an explicit config.
		"--isolated",
		// ruff writes .ruff_cache into the working tree, which would land in
		// the diff and be charged to the block's budget.
		"--no-cache",
		"--output-format=json",
		"--select=" + ruffRuleSelection,
	}, paths...)
	result, err := runCommandBounded(
		ctx, request.WorkDir, adapter_bytes_max, binary, args...,
	)
	if err != nil {
		return nil, err
	}
	// ruff exits non-zero whenever it reports a finding, so only an empty
	// payload means there was nothing to parse.
	if len(result.Stdout) == 0 {
		return nil, nil
	}
	return parseRuffReport(result.Stdout, request.WorkDir)
}

// ruffRuleSelection is the rule set this check enforces, chosen to match the
// biome baseline's shape: real defects and clear style wins, nothing a project
// would reasonably disagree with. E (pycodestyle), F (pyflakes) and I (import
// order) are the subset every Python codebase is held to.
const ruffRuleSelection string = "E,F,I"

type ruffFinding struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Filename string `json:"filename"`
	Location struct {
		Row    uint32 `json:"row"`
		Column uint32 `json:"column"`
	} `json:"location"`
	EndLocation struct {
		Row uint32 `json:"row"`
	} `json:"end_location"`
}

// parseRuffReport turns ruff's JSON report into diagnostics. A finding with no
// code is ruff saying it could not read the file — a parse error — which is
// tooling noise rather than a judgement about the code.
func parseRuffReport(data []byte, work_dir string) ([]Diagnostic, error) {
	var findings []ruffFinding
	if err := json.Unmarshal(data, &findings); err != nil {
		return nil, err
	}
	var diagnostics []Diagnostic
	for _, finding := range findings {
		if finding.Code == "" || finding.Location.Row == 0 {
			continue
		}
		end_row := finding.EndLocation.Row
		if end_row < finding.Location.Row {
			end_row = finding.Location.Row
		}
		diagnostics = append(diagnostics, Diagnostic{
			Path:      relativePath(finding.Filename, work_dir),
			LineStart: finding.Location.Row,
			LineEnd:   end_row,
			Column:    finding.Location.Column,
			Rule:      "ruff/" + strings.ToLower(finding.Code),
			Message:   finding.Message,
			Gate:      GateLint,
		})
	}
	return diagnostics, nil
}

// PyCompileAdapter checks that each changed Python file parses. It is the tier
// for repos without ruff: it reports nothing about style or names, only the
// syntax error that would stop the file importing, which is the cheapest check
// that catches a broken edit.
//
// It compiles the file's text in-process rather than running `python3 -m
// py_compile`: that module writes a __pycache__ directory next to the source,
// which lands in the working tree and would be charged to the block's diff.
type PyCompileAdapter struct{}

func (adapter *PyCompileAdapter) Name() string {
	return "py_compile"
}

func (adapter *PyCompileAdapter) Languages() []string {
	return []string{".py", ".pyi"}
}

func (adapter *PyCompileAdapter) Gate() Gate {
	return GateLint
}

func (adapter *PyCompileAdapter) Available(work_dir string) bool {
	return probeBinary(work_dir, "python3") != ""
}

// compile_script reads one path and compiles it, printing the traceback a
// syntax error raises. compile() takes a path as its second argument only to
// name the file in the error, so the message carries the same
// "File ... line N" shape a py_compile run would.
const compile_script string = `import sys
source = open(sys.argv[1], encoding="utf-8").read()
compile(source, sys.argv[1], "exec")
`

// Run checks the changed files one at a time: compile() takes one source, and
// a per-file call keeps each failure attributed to the file it came from.
func (adapter *PyCompileAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	paths := request.pathsFor(adapter.Languages())
	if len(paths) == 0 {
		return nil, nil
	}
	binary := probeBinary(request.WorkDir, "python3")
	var diagnostics []Diagnostic
	for _, path := range paths {
		if ctx.Err() != nil {
			return diagnostics, ctx.Err()
		}
		result, err := runCommandBounded(
			ctx, request.WorkDir, adapter_bytes_max,
			binary, "-c", compile_script, path,
		)
		if err != nil {
			return diagnostics, err
		}
		if result.ExitCode == 0 {
			continue
		}
		diagnostics = append(
			diagnostics,
			pyCompileDiagnostics(string(result.Stderr), request.WorkDir, path)...,
		)
	}
	return diagnostics, nil
}

// pyCompileDiagnostics reads a SyntaxError traceback. The message is the last
// non-empty line ("SyntaxError: invalid syntax"); the line number is the "File
// ..., line N" frame above it, and the offending source line is reported as the
// span because that is what the caret points at.
func pyCompileDiagnostics(
	stderr_text string,
	work_dir string,
	fallback_path string,
) []Diagnostic {
	line := uint32(0)
	message := ""
	for _, text := range strings.Split(stderr_text, "\n") {
		trimmed := strings.TrimSpace(text)
		if parsed, ok := parsePyCompileFrame(trimmed); ok {
			line = parsed
			continue
		}
		if trimmed != "" && !strings.HasPrefix(trimmed, "^") {
			message = trimmed
		}
	}
	if message == "" {
		// The interpreter failed without a traceback it could attribute — a
		// missing file, an unreadable one. Report it against the file it was
		// asked about rather than dropping the failure on the floor.
		message = strings.TrimSpace(firstNonEmptyLine(stderr_text))
	}
	return []Diagnostic{{
		Path:      relativePath(fallback_path, work_dir),
		LineStart: max(line, 1),
		LineEnd:   max(line, 1),
		Column:    1,
		Rule:      "py-compile",
		Message:   message,
		Gate:      GateLint,
	}}
}

// parsePyCompileFrame reads the line number out of a traceback's
// `  File "bad.py", line 1` frame.
func parsePyCompileFrame(trimmed string) (uint32, bool) {
	if !strings.HasPrefix(trimmed, `File "`) {
		return 0, false
	}
	_, rest, ok := strings.Cut(trimmed, ", line ")
	if !ok {
		return 0, false
	}
	digits := rest
	for index, char := range rest {
		if char < '0' || char > '9' {
			digits = rest[:index]
			break
		}
	}
	value, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(value), true
}
