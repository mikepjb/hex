package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ruff's JSON report is the finding list: one diagnostic per finding, with the
// rule named after the code so the model can look it up.
func TestParseRuffReportNormalisesPathsAndRules(t *testing.T) {
	data := []byte(`[
	  {"code":"F401","message":"\u0060os\u0060 imported but unused",
	   "filename":"/repo/src/a.py",
	   "location":{"row":1,"column":8},"end_location":{"row":1,"column":10}},
	  {"code":"E501","message":"Line too long",
	   "filename":"/repo/src/sub/b.py",
	   "location":{"row":4,"column":101},"end_location":{"row":4,"column":140}}
	]`)
	diagnostics, err := parseRuffReport(data, "/repo")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(diagnostics) != 2 {
		t.Fatalf("expected both findings, got %+v", diagnostics)
	}
	first := diagnostics[0]
	if first.Path != "src/a.py" || first.LineStart != 1 || first.Column != 8 ||
		first.Rule != "ruff/f401" || first.Gate != GateLint {
		t.Fatalf("unexpected first finding: %+v", first)
	}
	if diagnostics[1].Path != "src/sub/b.py" || diagnostics[1].Rule != "ruff/e501" {
		t.Fatalf("unexpected second finding: %+v", diagnostics[1])
	}
}

// A finding with no code is ruff saying it could not read the file, which is
// tooling noise rather than a judgement about the code.
func TestParseRuffReportSkipsUncodedFindings(t *testing.T) {
	data := []byte(`[{"code":null,"message":"Failed to parse","filename":"/repo/a.py",
	  "location":{"row":1,"column":1},"end_location":{"row":1,"column":1}}]`)
	diagnostics, err := parseRuffReport(data, "/repo")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(diagnostics) != 0 {
		t.Fatalf("a parse failure is not a lint finding: %+v", diagnostics)
	}
}

// py_compile's refusal is a traceback: the frame carries the line, the last
// line is the message, and the caret is neither.
func TestPyCompileDiagnosticsReadsTheFrameAndMessage(t *testing.T) {
	stderr_text := strings.Join([]string{
		`  File "src/bad.py", line 3`,
		"    def f(:",
		"          ^",
		"SyntaxError: invalid syntax",
	}, "\n")
	diagnostics := pyCompileDiagnostics(stderr_text, "/repo", "src/bad.py")
	if len(diagnostics) != 1 {
		t.Fatalf("expected one diagnostic, got %+v", diagnostics)
	}
	found := diagnostics[0]
	if found.Path != "src/bad.py" || found.LineStart != 3 || found.LineEnd != 3 ||
		found.Rule != "py-compile" ||
		found.Message != "SyntaxError: invalid syntax" {
		t.Fatalf("unexpected diagnostic: %+v", found)
	}
}

// A failure with no traceback still gets reported against the file it was
// asked about, rather than dropped on the floor.
func TestPyCompileDiagnosticsFallsBackWhenThereIsNoFrame(t *testing.T) {
	diagnostics := pyCompileDiagnostics(
		"python3: can't open file '/repo/gone.py'\n", "/repo", "gone.py",
	)
	if len(diagnostics) != 1 || diagnostics[0].Path != "gone.py" ||
		diagnostics[0].LineStart != 1 {
		t.Fatalf("expected a fallback finding, got %+v", diagnostics)
	}
	if diagnostics[0].Message == "" {
		t.Fatal("the fallback must carry the tool's own message")
	}
}

func TestParsePyCompileFrame(t *testing.T) {
	cases := map[string]uint32{
		`File "a.py", line 7`:        7,
		`File "/repo/a.py", line 1`:  1,
		`File "a.py", line 12, in f`: 12,
	}
	for text, want := range cases {
		got, ok := parsePyCompileFrame(text)
		if !ok || got != want {
			t.Fatalf("parsePyCompileFrame(%q) = %d, %v; want %d", text, got, ok, want)
		}
	}
	for _, text := range []string{"SyntaxError: invalid syntax", `File "a.py"`} {
		if _, ok := parsePyCompileFrame(text); ok {
			t.Fatalf("expected %q not to parse as a frame", text)
		}
	}
}

// The real interpreter, so the adapter's claim holds end to end: a syntax error
// is reported on the line it is on, and a clean file reports nothing.
func TestPyCompileAdapterReportsOnlyTheBrokenFile(t *testing.T) {
	if resolveBinary(".", "python3") == "" {
		t.Skip("python3 not installed")
	}
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "bad.py"), "def f(:\n    pass\n")
	writeAt(t, filepath.Join(dir, "ok.py"), "def ok() -> int:\n    return 1\n")
	adapter := &PyCompileAdapter{}
	request := Request{WorkDir: dir, Ranges: map[string][]LineRange{
		"bad.py": {{Start: 1, End: 2}},
		"ok.py":  {{Start: 1, End: 2}},
	}}
	diagnostics, err := adapter.Run(context.Background(), request)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	kept := filterFindings(adapter, diagnostics, request.Ranges)
	if len(kept) != 1 || kept[0].Path != "bad.py" || kept[0].LineStart != 1 {
		t.Fatalf("expected one finding on bad.py line 1, got %+v", kept)
	}
}

// Compiling must not leave a __pycache__ behind: a directory written into the
// working tree would land in the diff and be charged to the block's budget.
func TestPyCompileAdapterWritesNothing(t *testing.T) {
	if resolveBinary(".", "python3") == "" {
		t.Skip("python3 not installed")
	}
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "ok.py"), "def ok() -> int:\n    return 1\n")
	adapter := &PyCompileAdapter{}
	_, err := adapter.Run(context.Background(), Request{
		WorkDir: dir,
		Ranges:  map[string][]LineRange{"ok.py": {{Start: 1, End: 2}}},
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "ok.py" {
			t.Fatalf("verification must not write into the work dir, found %q",
				entry.Name())
		}
	}
}

// The real linter where one is installed: a repo's own ruff config must not be
// able to switch off what Hex checks, and the finding comes back named.
func TestRuffAdapterReportsWithHexRuleSelection(t *testing.T) {
	if resolveBinary(".", "ruff") == "" {
		t.Skip("ruff not installed")
	}
	dir := t.TempDir()
	// The project turns everything off for itself; Hex's selection still runs.
	writeAt(t, filepath.Join(dir, "pyproject.toml"),
		"[tool.ruff]\nselect = []\nignore = [\"F\"]\n")
	writeAt(t, filepath.Join(dir, "a.py"), "import os\n\n\ndef f() -> int:\n    return 1\n")
	adapter := &RuffAdapter{}
	request := Request{WorkDir: dir, Ranges: map[string][]LineRange{
		"a.py": {{Start: 1, End: 1}},
	}}
	diagnostics, err := adapter.Run(context.Background(), request)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	kept := filterFindings(adapter, diagnostics, request.Ranges)
	if len(kept) != 1 || kept[0].Rule != "ruff/f401" || kept[0].Path != "a.py" {
		t.Fatalf("expected the unused import, got %+v", kept)
	}
}

// A repo with ruff installed must not get a __pycache__ sibling: ruff writes a
// cache directory into the working tree unless it is told not to.
func TestRuffAdapterWritesNoCache(t *testing.T) {
	if resolveBinary(".", "ruff") == "" {
		t.Skip("ruff not installed")
	}
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "a.py"), "x = 1\n")
	adapter := &RuffAdapter{}
	_, err := adapter.Run(context.Background(), Request{
		WorkDir: dir,
		Ranges:  map[string][]LineRange{"a.py": {{Start: 1, End: 1}}},
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "a.py" {
			t.Fatalf("verification must not write into the work dir, found %q",
				entry.Name())
		}
	}
}
