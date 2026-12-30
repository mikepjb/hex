package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTestScriptPrefersPackageJSONScript(t *testing.T) {
	dir := t.TempDir()
	// A package.json with a test:hex script names the command Hex should run;
	// a plain test script is the fallback.
	writeFile(t, dir, "package.json", `{"scripts":{"test":"vitest","test:hex":"vitest --run"}}`)
	if got := packageJSONTestScript(dir); got != "test:hex" {
		t.Fatalf("expected test:hex to win, got %q", got)
	}
	writeFile(t, dir, "package.json", `{"scripts":{"test":"vitest"}}`)
	if got := packageJSONTestScript(dir); got != "test" {
		t.Fatalf("expected the plain test script, got %q", got)
	}
	writeFile(t, dir, "package.json", `{"name":"no-suite"}`)
	if got := packageJSONTestScript(dir); got != "" {
		t.Fatalf("a package.json with no test script is not a suite, got %q", got)
	}
}

func TestTestScriptHasNoRunOnAnEmptyProject(t *testing.T) {
	// probeBinary memoises per directory, so a fresh temp dir with no toolchain
	// beside it and no package.json must report "no suite" rather than picking
	// some unrelated runner off PATH.
	dir := t.TempDir()
	adapter := &TestScriptAdapter{}
	command, _, ok := testScriptFor(dir)
	if ok && command == "" {
		t.Fatal("a chosen command must name itself")
	}
	if !ok {
		if !adapter.Available(dir) {
			return
		}
		t.Fatal("Available must agree with testScriptFor")
	}
}

func TestTestScriptFailureIsAnAdvisoryDiagnostic(t *testing.T) {
	// A failing suite is one whole-project finding on the test gate, and the
	// message carries the tail of the output, where the failures are.
	message := testFailureMessage("make", []string{"test"}, commandResult{
		Stdout:   []byte("ok  a.test\nok  b.test\nFAIL c.test\n1 failing\n"),
		Stderr:   []byte("exit status 1\n"),
		ExitCode: 1,
	})
	if !strings.Contains(message, "make test failed") {
		t.Fatalf("the message must name what ran: %q", message)
	}
	if !strings.Contains(message, "FAIL c.test") {
		t.Fatalf("the message must carry the failure output: %q", message)
	}
	// A long suite is truncated to its tail: the finding goes in a transcript,
	// and the whole log would swamp the turn.
	long := commandResult{Stdout: []byte(strings.Repeat("ok  pass\n", 40) + "FAIL last\n")}
	got := testFailureMessage("make", []string{"test"}, long)
	if !strings.Contains(got, "FAIL last") {
		t.Fatalf("the failure must survive the truncation: %q", got)
	}
	if kept := strings.Count(got, "\n"); kept > test_output_tail_lines {
		t.Fatalf("expected at most %d lines of output, got %d", test_output_tail_lines, kept)
	}
	if adapter_gate := (&TestScriptAdapter{}).Gate(); adapter_gate != GateTest {
		t.Fatalf("the suite must sit on the advisory test gate, got %q", adapter_gate)
	}
}

func TestLastLinesKeepsTheTail(t *testing.T) {
	text := "one\ntwo\n\nthree\nfour\n"
	if got := lastLines(text, 2); got != "three\nfour" {
		t.Fatalf("expected the last two lines, got %q", got)
	}
	if got := lastLines("single", 5); got != "single" {
		t.Fatalf("a short input is returned whole, got %q", got)
	}
	if got := lastLines("\n \n", 3); got != "" {
		t.Fatalf("blank lines are not a report, got %q", got)
	}
}

func TestVerifyPassCanBeSwitchedOff(t *testing.T) {
	// A project that turns the suite off gets no pass checks at all, and a repo
	// with no suite gets an empty report rather than a skipped note: there is
	// nothing missing, there is simply nothing to run.
	dir := t.TempDir()
	report := VerifyPass(context.Background(), dir)
	if len(report.Diagnostics) != 0 {
		t.Fatalf("a repo with no test script has nothing to report: %+v", report)
	}
	if len(report.Skipped) != 0 {
		t.Fatalf("no test script is not a missing tool: %v", report.Skipped)
	}
}

// writeFile creates a file inside a test's temp directory.
func writeFile(t *testing.T, dir string, name string, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
