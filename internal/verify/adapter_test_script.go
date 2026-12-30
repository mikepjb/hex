package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

// TestScriptAdapter runs the project's own test script — the one command that
// checks the whole repo rather than one changed file. It is the end-of-pass
// tier: a project's test suite is the only check that can see a change break
// something the diff never touched, and nothing else in the adapter set runs it.
//
// Everything else here is per-turn and diff-scoped. This one is deliberately
// not: a suite that takes a minute cannot be paid on every edit, and a suite
// that fails on a pre-existing failure would trap the model in a retry loop it
// cannot win. So it carries GateTest, which the engine treats as advisory —
// reported, never retried — and it only runs when the pass actually ends.
type TestScriptAdapter struct{}

func (adapter *TestScriptAdapter) Name() string {
	return "test script"
}

// Languages is every extension: the test suite is the project's, not one
// language's. A repo with no language in the table still has tests.
func (adapter *TestScriptAdapter) Languages() []string {
	return []string{".go", ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx",
		".py", ".pyi", ".zig", ".java"}
}

// Gate is GateTest: an advisory finding. The suite is the last thing run in a
// pass and the model cannot always fix what it reports — a flaky test, a
// pre-existing failure — so it is reported, never retried.
func (adapter *TestScriptAdapter) Gate() Gate {
	return GateTest
}

// Slow takes the build timeout: a test suite is the slowest thing Hex runs.
func (adapter *TestScriptAdapter) Slow() bool {
	return true
}

// Available reports whether this project has a test command at all. A repo with
// no test script is not missing a tool: it simply has no suite, so it is not
// reported as skipped.
func (adapter *TestScriptAdapter) Available(work_dir string) bool {
	command, _, ok := testScriptFor(work_dir)
	return ok && probeBinary(work_dir, command) != ""
}

// testScriptFor picks the project's test command: the test:hex script when a
// package.json declares one, then the common runners in a fixed order so the
// choice cannot depend on map iteration. The command is returned separately
// from its arguments because it is what gets probed for on PATH.
//
// Each candidate is gated on the project actually having that ecosystem: a
// global `go` on PATH must not make every repo with a Makefile run
// `go test ./...` and report "not a main module" as a failing suite.
func testScriptFor(work_dir string) (command string, args []string, ok bool) {
	if script := packageJSONTestScript(work_dir); script != "" {
		return "npm", []string{"run", "--silent", script}, true
	}
	candidates := []struct {
		command string
		args    []string
		marker  string
	}{
		{"go", []string{"test", "./..."}, "go.mod"},
		{"make", []string{"test"}, "Makefile"},
		{"pytest", nil, "pytest.ini"},
	}
	for _, candidate := range candidates {
		if !hasMarker(work_dir, candidate.marker) {
			continue
		}
		if probeBinary(work_dir, candidate.command) != "" {
			return candidate.command, candidate.args, true
		}
	}
	return "", nil, false
}

// hasMarker reports whether one of the named files is in the project root. The
// markers are the smallest signal that a project is of that kind, which is
// enough to decide whether its runner is worth probing for.
func hasMarker(work_dir string, markers ...string) bool {
	for _, marker := range markers {
		if isRegularFile(filepath.Join(work_dir, marker)) {
			return true
		}
	}
	return false
}

// packageJSONTestScript reads the script name to run out of package.json: an
// explicit test:hex wins, because a repo that has one is saying "this is the
// command Hex should run", then a plain test script. A package.json with
// neither is not a suite.
func packageJSONTestScript(work_dir string) string {
	data, err := os.ReadFile(filepath.Join(work_dir, "package.json"))
	if err != nil {
		return ""
	}
	for _, name := range []string{"test:hex", "test"} {
		if strings.Contains(string(data), `"`+name+`"`) {
			// A declared-but-empty "test": "npm test" placeholder still runs
			// the repo's own suite, so it counts.
			return name
		}
	}
	return ""
}

// Run runs the suite once and reports a failure as a single whole-project
// finding. There is no per-line attribution: the suite says the repo is
// broken, not which line of the diff broke it, and inventing a line would put
// the finding somewhere the model would chase wrongly.
func (adapter *TestScriptAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	command, args, ok := testScriptFor(request.WorkDir)
	if !ok {
		return nil, nil
	}
	result, err := runCommandBounded(
		ctx, request.WorkDir, adapter_bytes_max, command, args...,
	)
	if err != nil {
		return nil, err
	}
	if result.ExitCode == 0 {
		return nil, nil
	}
	return []Diagnostic{{
		Path:      ".",
		LineStart: 1,
		LineEnd:   1,
		Column:    1,
		Rule:      RuleTestScript,
		Message:   testFailureMessage(command, args, result),
		Gate:      GateTest,
	}}, nil
}

// testFailureMessage is the finding's text: what ran, and the tail of what it
// said. The tail rather than the head, because a test suite prints its
// failures last and the head is the passing list.
func testFailureMessage(command string, args []string, result commandResult) string {
	output := strings.TrimSpace(string(result.Stdout) + "\n" + string(result.Stderr))
	tail := lastLines(output, test_output_tail_lines)
	if tail == "" {
		return command + " " + strings.Join(args, " ") + " failed with no output"
	}
	return command + " " + strings.Join(args, " ") + " failed:\n" + tail
}

// test_output_tail_lines is how much of a failing suite's output is kept: the
// failures are at the end, and the whole log would swamp a turn.
const test_output_tail_lines int = 20

// test_output_tail_chars is the harder cap: twenty long lines can still be a
// whole traceback, and the finding is reported in a transcript, not a terminal.
const test_output_tail_chars = 1200

// lastLines returns the tail of text: at most count non-empty lines, and at
// most test_output_tail_chars bytes of them, always trimmed from the front so
// what survives is the end of the output.
func lastLines(text string, count int) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == "" {
			continue
		}
		lines = append(lines, trimmed)
	}
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	// A few very long lines can still be a whole traceback, so the byte cap is
	// checked on what actually survives the line cap.
	for len(lines) > 1 && joinedLength(lines) > test_output_tail_chars {
		lines = lines[1:]
	}
	return strings.Join(lines, "\n")
}

// joinedLength is the length of strings.Join(lines, "\n") without building it.
func joinedLength(lines []string) int {
	total := 0
	for _, line := range lines {
		total += len(line) + 1
	}
	return total
}
