package verify

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestZigFmtDiagnosticsMarksWholeFile(t *testing.T) {
	diagnostics := zigFmtDiagnostics("a.zig\nsub/c.zig\na.zig\n", "/repo")
	if len(diagnostics) != 2 {
		t.Fatalf("expected one diagnostic per file, got %+v", diagnostics)
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.Rule != "zig-fmt" || diagnostic.Gate != GateLint {
			t.Fatalf("unexpected diagnostic: %+v", diagnostic)
		}
		if diagnostic.LineStart != 1 || diagnostic.LineEnd != zigWholeFileLines {
			t.Fatalf("a format finding spans the whole file: %+v", diagnostic)
		}
	}
	if diagnostics[0].Path != "a.zig" || diagnostics[1].Path != "sub/c.zig" {
		t.Fatalf("paths must be work-dir relative: %+v", diagnostics)
	}
}

// zig fmt --check reports only that a file differs, so the only narrowing the
// range filter can do is "this file changed at all".
func TestZigFmtWholeFileDiagnosticSurvivesChangedLine(t *testing.T) {
	diagnostics := zigFmtDiagnostics("a.zig\n", "/repo")
	kept := filterToRanges(diagnostics, map[string][]LineRange{
		"a.zig": {{Start: 40, End: 41}},
	})
	if len(kept) != 1 {
		t.Fatalf("a whole-file finding must survive a line range in the file: %+v", kept)
	}
	other := filterToRanges(diagnostics, map[string][]LineRange{
		"b.zig": {{Start: 1, End: 2}},
	})
	if len(other) != 0 {
		t.Fatalf("a file the change did not touch must be dropped: %+v", other)
	}
}

func TestParseZigAstCheckLineReadsHeader(t *testing.T) {
	path, line, column, message, ok := parseZigAstCheckLine(
		"src/main.zig:12:16: error: expected ';' after statement",
	)
	if !ok || path != "src/main.zig" || line != 12 || column != 16 ||
		message != "expected ';' after statement" {
		t.Fatalf("unexpected parse: %q %d %d %q %v", path, line, column, message, ok)
	}
	// The source line and caret that follow the header are context, not a
	// second finding.
	for _, context_line := range []string{
		"    const x = 1",
		"               ^",
		"error: extra positional parameter: \"b.zig\"",
	} {
		if _, _, _, _, parsed := parseZigAstCheckLine(context_line); parsed {
			t.Fatalf("%q must not parse as a finding", context_line)
		}
	}
}

func TestZigAstCheckDiagnosticsFallsBackToTheFile(t *testing.T) {
	diagnostics := zigAstCheckDiagnostics(
		"error: FileNotFound\n", "/repo", "/repo/src/main.zig",
	)
	if len(diagnostics) != 1 {
		t.Fatalf("a failure with no position is still reported, got %+v", diagnostics)
	}
	if diagnostics[0].Path != "src/main.zig" || diagnostics[0].Rule != "zig-ast-check" {
		t.Fatalf("unexpected fallback diagnostic: %+v", diagnostics[0])
	}
}

// The real tool, so the stderr-not-stdout discovery cannot drift: a broken
// file is reported and a clean one is not.
func TestZigAstCheckAdapterReportsSyntaxError(t *testing.T) {
	if resolveBinary(".", "zig") == "" {
		t.Skip("zig not installed")
	}
	dir := t.TempDir()
	writeFileOrFail(t, filepath.Join(dir, "a.zig"),
		"pub fn main() void {\n    const x = 1\n    _ = x;\n}\n")
	writeFileOrFail(t, filepath.Join(dir, "ok.zig"),
		"pub fn main() void {\n    const x = 1;\n    _ = x;\n}\n")
	adapter := &ZigAstCheckAdapter{}
	diagnostics, err := adapter.Run(context.Background(), Request{
		WorkDir: dir,
		Ranges: map[string][]LineRange{
			"a.zig":  {{Start: 1, End: 4}},
			"ok.zig": {{Start: 1, End: 4}},
		},
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	kept := filterFindings(adapter, diagnostics, map[string][]LineRange{
		"a.zig":  {{Start: 1, End: 4}},
		"ok.zig": {{Start: 1, End: 4}},
	})
	if len(kept) != 1 {
		t.Fatalf("expected one finding for the broken file, got %+v", kept)
	}
	if kept[0].Path != "a.zig" || kept[0].LineStart != 2 ||
		kept[0].Rule != "zig-ast-check" {
		t.Fatalf("unexpected diagnostic: %+v", kept[0])
	}
}

func TestZigFmtAdapterReportsUnformattedFile(t *testing.T) {
	if resolveBinary(".", "zig") == "" {
		t.Skip("zig not installed")
	}
	dir := t.TempDir()
	writeFileOrFail(t, filepath.Join(dir, "a.zig"),
		"pub fn main( ) void {\n    const x=1;\n    _ = x;\n}\n")
	writeFileOrFail(t, filepath.Join(dir, "ok.zig"),
		"pub fn main() void {\n    const x = 1;\n    _ = x;\n}\n")
	adapter := &ZigFmtAdapter{}
	request := Request{WorkDir: dir, Ranges: map[string][]LineRange{
		"a.zig":  {{Start: 1, End: 4}},
		"ok.zig": {{Start: 1, End: 4}},
	}}
	diagnostics, err := adapter.Run(context.Background(), request)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	kept := filterFindings(adapter, diagnostics, request.Ranges)
	if len(kept) != 1 || kept[0].Path != "a.zig" || kept[0].Rule != "zig-fmt" {
		t.Fatalf("expected only the unformatted file, got %+v", kept)
	}
}

// A .zon file is Zig data, not code, but the same formatter checks it.
func TestZigAdaptersClaimZonFiles(t *testing.T) {
	for _, adapter := range []Adapter{&ZigFmtAdapter{}, &ZigAstCheckAdapter{}} {
		claimed := strings.Join(adapter.Languages(), ",")
		if !strings.Contains(claimed, ".zon") {
			t.Fatalf("%s must claim .zon files, got %q", adapter.Name(), claimed)
		}
	}
}
