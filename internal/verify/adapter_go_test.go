package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gofmt's own diff is the report: one diagnostic per run of lines it would
// rewrite, on the pre-image numbers so the range filter can drop pre-existing
// misformatting.
func TestParseGoFmtDiffReportsPreImageRuns(t *testing.T) {
	diff_text := strings.Join([]string{
		"diff a.go.orig a.go",
		"--- a.go.orig",
		"+++ a.go",
		"@@ -1,7 +1,7 @@",
		" package demo",
		" ",
		"-func Bad( x int ) int {",
		"-	return x+1",
		"+func Bad(x int) int {",
		"+	return x + 1",
		" }",
		" ",
		" func Ok() {}",
		"diff sub/c.go.orig sub/c.go",
		"--- sub/c.go.orig",
		"+++ sub/c.go",
		"@@ -1,5 +1,5 @@",
		" package sub",
		" ",
		"-func Third( z int ) int {",
		"+func Third(z int) int {",
		" 	return z + 3",
		" }",
	}, "\n")

	diagnostics := parseGoFmtDiff(diff_text)
	if len(diagnostics) != 2 {
		t.Fatalf("expected one diagnostic per rewritten run, got %+v", diagnostics)
	}
	first := diagnostics[0]
	if first.Path != "a.go" || first.LineStart != 3 || first.LineEnd != 4 ||
		first.Rule != "gofmt" || first.Gate != GateLint {
		t.Fatalf("unexpected first diagnostic: %+v", first)
	}
	second := diagnostics[1]
	if second.Path != "sub/c.go" || second.LineStart != 3 || second.LineEnd != 3 {
		t.Fatalf("unexpected second diagnostic: %+v", second)
	}
}

func TestParseGoFmtDiffIsSilentOnCleanDiff(t *testing.T) {
	if diagnostics := parseGoFmtDiff(""); len(diagnostics) != 0 {
		t.Fatalf("a clean run prints nothing, got %+v", diagnostics)
	}
}

// The range filter is what keeps a pre-existing misformatting out of the
// report: only a run overlapping a changed line is the model's to fix.
func TestGoFmtDiagnosticFilteredToChangedLines(t *testing.T) {
	diagnostics := parseGoFmtDiff(strings.Join([]string{
		"diff a.go.orig a.go",
		"--- a.go.orig",
		"+++ a.go",
		"@@ -3,2 +3,2 @@",
		"-func Bad( x int ) int {",
		"+func Bad(x int) int {",
		" }",
	}, "\n"))
	unchanged := filterToRanges(diagnostics, map[string][]LineRange{
		"a.go": {{Start: 9, End: 9}},
	})
	if len(unchanged) != 0 {
		t.Fatalf("a run outside the change must be dropped, got %+v", unchanged)
	}
	changed := filterToRanges(diagnostics, map[string][]LineRange{
		"a.go": {{Start: 1, End: 3}},
	})
	if len(changed) != 1 {
		t.Fatalf("a run touching the change must be kept, got %+v", changed)
	}
}

// go vet writes one JSON object per package back to back; both must be read,
// and the position's path normalised to the work-dir-relative form.
func TestParseGoVetReportDecodesMultiplePackages(t *testing.T) {
	data := []byte(`{
		"example.com/repo": {"printf": [
			{"posn":"/repo/src/a.go:8:17","end":"/repo/src/a.go:8:19",
			 "message":"fmt.Printf format %d reads arg #2"}
		]}
	}{
		"example.com/repo/sub": {"shadow": [
			{"posn":"/repo/src/sub/b.go:4:2","end":"/repo/src/sub/b.go:4:9",
			 "message":"declaration of x shadows declaration"}
		]}
	}`)
	diagnostics, err := parseGoVetReport(data, "/repo")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(diagnostics) != 2 {
		t.Fatalf("expected findings from both packages, got %+v", diagnostics)
	}
	rules := map[string]Diagnostic{}
	for _, diagnostic := range diagnostics {
		rules[diagnostic.Rule] = diagnostic
	}
	printf, ok := rules["go-vet/printf"]
	if !ok || printf.Path != "src/a.go" || printf.LineStart != 8 ||
		printf.Column != 17 || printf.Gate != GateLint {
		t.Fatalf("unexpected printf diagnostic: %+v", rules)
	}
	shadow, ok := rules["go-vet/shadow"]
	if !ok || shadow.Path != "src/sub/b.go" || shadow.LineStart != 4 {
		t.Fatalf("unexpected shadow diagnostic: %+v", rules)
	}
}

func TestGoPackageDirsDeduplicatesAndUsesRelativePatterns(t *testing.T) {
	dirs := goPackageDirs([]string{
		"main.go",
		"internal/verify/a.go",
		"internal/verify/b.go",
		"cmd/hex/main.go",
	})
	want := []string{".", "./cmd/hex", "./internal/verify"}
	if len(dirs) != len(want) {
		t.Fatalf("expected %v, got %v", want, dirs)
	}
	for index, dir := range want {
		if dirs[index] != dir {
			t.Fatalf("expected %v, got %v", want, dirs)
		}
	}
}

// A slow check gets the build timeout rather than the linter timeout; a plain
// one keeps the short bound so no external tool can stretch a turn.
func TestAdapterRunTimeoutTiers(t *testing.T) {
	if got := adapterRunTimeout(&GoVetAdapter{}); got != adapterSlowTimeout() {
		t.Fatalf("go vet must take the build timeout, got %v", got)
	}
	if got := adapterRunTimeout(&GoFmtAdapter{}); got != adapterTimeout() {
		t.Fatalf("gofmt is a linter, got %v", got)
	}
	if adapterSlowTimeout() <= adapterTimeout() {
		t.Fatalf("the build tier must be longer than the linter tier")
	}
}

// go vet compiles the package, so the finding must come back on the changed
// line and nothing must come back for the untouched one.
func TestGoVetAdapterReportsChangedLine(t *testing.T) {
	if resolveBinary(".", "go") == "" {
		t.Skip("go toolchain not installed")
	}
	dir := t.TempDir()
	writeFileOrFail(t, filepath.Join(dir, "go.mod"),
		"module example.com/vetprobe\n\ngo 1.24\n")
	writeFileOrFail(t, filepath.Join(dir, "a.go"), strings.Join([]string{
		"package vetprobe",
		"",
		`import "fmt"`,
		"",
		"func Bad(x int) {",
		`	fmt.Printf("%d %d", x)`,
		"}",
	}, "\n"))
	adapter := &GoVetAdapter{}
	request := Request{WorkDir: dir, Ranges: map[string][]LineRange{
		"a.go": {{Start: 1, End: 7}},
	}}
	diagnostics, err := adapter.Run(context.Background(), request)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	kept := filterFindings(adapter, diagnostics, request.Ranges)
	if len(kept) != 1 || kept[0].Rule != "go-vet/printf" || kept[0].LineStart != 6 {
		t.Fatalf("expected one go-vet/printf on line 6, got %+v", kept)
	}
}

func TestGoFmtAdapterReportsUnformattedChange(t *testing.T) {
	if resolveBinary(".", "gofmt") == "" {
		t.Skip("gofmt not installed")
	}
	dir := t.TempDir()
	writeFileOrFail(t, filepath.Join(dir, "a.go"), strings.Join([]string{
		"package demo",
		"",
		"func Bad( x int ) int {",
		"\treturn x+1",
		"}",
	}, "\n"))
	adapter := &GoFmtAdapter{}
	request := Request{WorkDir: dir, Ranges: map[string][]LineRange{
		"a.go": {{Start: 1, End: 5}},
	}}
	diagnostics, err := adapter.Run(context.Background(), request)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(diagnostics) == 0 {
		t.Fatal("expected a gofmt diagnostic for the unformatted function")
	}
	for _, diagnostic := range diagnostics {
		if diagnostic.Path != "a.go" || diagnostic.Rule != "gofmt" {
			t.Fatalf("unexpected diagnostic: %+v", diagnostic)
		}
	}
}

func TestGoFmtAdapterIsSilentOnFormattedFile(t *testing.T) {
	if resolveBinary(".", "gofmt") == "" {
		t.Skip("gofmt not installed")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "a.go")
	writeFileOrFail(t, path, "package demo\n\nfunc Ok() int { return 1 }\n")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	adapter := &GoFmtAdapter{}
	diagnostics, err := adapter.Run(context.Background(), Request{
		WorkDir: dir,
		Ranges:  map[string][]LineRange{"a.go": {{Start: 1, End: 3}}},
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if len(diagnostics) != 0 {
		t.Fatalf("a formatted file must report nothing, got %+v", diagnostics)
	}
}
