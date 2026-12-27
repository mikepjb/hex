package verify

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseUnifiedDiffCountsAndExclusions(t *testing.T) {
	diff_text := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"+++ b/main.go",
		"@@ -1,3 +1,4 @@",
		"-deleted_one",
		"-deleted_two",
		"+line_one",
		"+",
		"+   ",
		"+line_two",
		"diff --git a/vendor/lib.go b/vendor/lib.go",
		"+++ b/vendor/lib.go",
		"@@ -0,0 +1,2 @@",
		"+ignored_vendor_one",
		"+ignored_vendor_two",
		"diff --git a/LICENSES/MIT.txt b/LICENSES/MIT.txt",
		"+++ b/LICENSES/MIT.txt",
		"@@ -0,0 +1 @@",
		"+ignored_license",
	}, "\n")

	result, err := ParseUnifiedDiff(diff_text)
	if err != nil {
		t.Fatalf("ParseUnifiedDiff failed: %v", err)
	}
	if result.AddedNonBlankLines != 2 {
		t.Fatalf("expected 2 added non-blank lines, got %d", result.AddedNonBlankLines)
	}
	ranges := result.RangesByPath["main.go"]
	if len(ranges) != 1 || ranges[0].Start != 1 || ranges[0].End != 4 {
		t.Fatalf("unexpected main.go ranges: %+v", ranges)
	}
}

func TestCheckFileLineLengthAndTabWidth(t *testing.T) {
	exact_100 := strings.Repeat("a", 100)
	over_100 := strings.Repeat("a", 101)
	tab_over := "\t" + strings.Repeat("b", 97) // 4 + 97 = 101 columns.
	content := strings.Join([]string{exact_100, over_100, tab_over, over_100}, "\n")

	// Only lines 1..3 are in the diff; line 4 is untouched and must be ignored.
	diags := CheckFile("sample.go", content, []LineRange{{Start: 1, End: 3}}, DefaultOptions("."))
	if len(diags) != 2 {
		t.Fatalf("expected 2 diagnostics, got %d: %+v", len(diags), diags)
	}
	if diags[0].Rule != "line-length-max" || diags[0].LineStart != 2 {
		t.Fatalf("unexpected first diagnostic: %+v", diags[0])
	}
	if diags[1].Rule != "line-length-max" || diags[1].LineStart != 3 {
		t.Fatalf("unexpected second diagnostic: %+v", diags[1])
	}
}

func TestCheckFileSkipsLineLengthForProseFiles(t *testing.T) {
	long_row := "| " + strings.Repeat("x", 200) + " |"
	content := strings.Join([]string{long_row, long_row}, "\n")
	for _, path := range []string{"RULES.md", "docs/notes.txt"} {
		diags := CheckFile(path, content, []LineRange{{Start: 1, End: 2}}, DefaultOptions("."))
		if len(diags) != 0 {
			t.Fatalf("expected no diagnostics for %s, got %+v", path, diags)
		}
	}
	// The exemption is prose-only: code files still enforce the width rule.
	code_diags := CheckFile(
		"sample.go",
		"package demo\nvar x = \""+strings.Repeat("y", 120)+"\"",
		[]LineRange{{Start: 1, End: 2}},
		DefaultOptions("."),
	)
	if len(code_diags) != 1 || code_diags[0].Rule != "line-length-max" {
		t.Fatalf("expected line-length-max for code file, got %+v", code_diags)
	}
}

func TestCheckFileBlankLineHygieneAndPairedNames(t *testing.T) {
	content := strings.Join([]string{
		"package demo",
		"",
		"",
		"func copyValue(src int, dest int) int { return src + dest }",
		"func copyClean(source int, target int) int { return source + target }",
	}, "\n")

	diags := CheckFile("demo.go", content, []LineRange{{Start: 1, End: 5}}, DefaultOptions("."))
	rules := map[string]bool{}
	for _, diag := range diags {
		rules[diag.Rule] = true
	}
	if !rules["blank-line-hygiene"] {
		t.Fatalf("expected blank-line-hygiene diagnostic, got %+v", diags)
	}
	if !rules["equal-length-paired-names"] {
		t.Fatalf("expected equal-length-paired-names diagnostic, got %+v", diags)
	}
}

func TestCheckFileFunctionLengthMax(t *testing.T) {
	var builder strings.Builder
	builder.WriteString("package demo\nfunc longFunc() {\n")
	for index := 0; index < 70; index++ {
		builder.WriteString("\t_ = 1\n")
	}
	builder.WriteString("}\n")

	// Touched inside the 72-line function -> reports a violation.
	diags := CheckFile(
		"demo.go",
		builder.String(),
		[]LineRange{{Start: 10, End: 10}},
		DefaultOptions("."),
	)
	if len(diags) != 1 || diags[0].Rule != "function-length-max" {
		t.Fatalf("expected function-length-max diagnostic, got %+v", diags)
	}

	// Untouched line outside function -> should report nothing.
	untouched := CheckFile(
		"demo.go",
		builder.String(),
		[]LineRange{{Start: 1, End: 1}},
		DefaultOptions("."),
	)
	if len(untouched) != 0 {
		t.Fatalf("expected no diagnostics for untouched function, got %+v", untouched)
	}
}

func TestCheckFileHoistLoopInvariantIf(t *testing.T) {
	content := strings.Join([]string{
		"package demo",
		"func process(items []int, enabled bool) {",
		"\tfound := false",
		"\tfor _, item := range items {",
		"\t\tif enabled {",
		"\t\t\t_ = item",
		"\t\t}",
		"\t\tif !found {",
		"\t\t\tfound = item > 0",
		"\t\t}",
		"\t\tmsg := \"avoid dest in strings\"",
		"\t\t_ = msg",
		"\t}",
		"}",
	}, "\n")

	diags := CheckFile("demo.go", content, []LineRange{{Start: 1, End: 14}}, DefaultOptions("."))
	if len(diags) != 1 || diags[0].Rule != "hoist-loop-invariant-if" || diags[0].LineStart != 5 {
		t.Fatalf("expected single hoist-loop-invariant-if on line 5, got %+v", diags)
	}
}

func TestVerifyDiffAdditionsMaxInGitRepo(t *testing.T) {
	repo_dir := t.TempDir()
	runGit(t, repo_dir, "init")
	runGit(t, repo_dir, "config", "user.email", "test@example.com")
	runGit(t, repo_dir, "config", "user.name", "Test")

	base_file := filepath.Join(repo_dir, "base.txt")
	if err := os.WriteFile(base_file, []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo_dir, "add", "base.txt")
	runGit(t, repo_dir, "commit", "-m", "init")

	// Add 5 non-blank lines and verify boundary at 4 vs 5.
	added_file := filepath.Join(repo_dir, "added.go")
	body := "package a\n\nconst a = 1\nconst b = 2\nconst c = 3\nconst d = 4\n"
	if err := os.WriteFile(added_file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	options := DefaultOptions(repo_dir)
	options.AdditionsMax = 4
	report, err := Verify(context.Background(), options)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if report.AddedNonBlankLines != 5 || !report.HasDiagnostics() {
		t.Fatalf("expected 5 added lines with error, got %+v", report)
	}

	options.AdditionsMax = 5
	report_ok, err := Verify(context.Background(), options)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if report_ok.HasDiagnostics() {
		t.Fatalf("expected pass at exact boundary 5, got %+v", report_ok)
	}
	// 5 of 5 is inside the approach band, so the nudge shows without failing.
	if report_ok.Advisory == "" {
		t.Fatalf("expected an approach advisory at 5/5, got %+v", report_ok)
	}

	options.AdditionsMax = 40
	quiet, err := Verify(context.Background(), options)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if quiet.Advisory != "" {
		t.Fatalf("expected no advisory well below budget, got %q", quiet.Advisory)
	}
}

func TestAdditionsAdvisoryBand(t *testing.T) {
	if got := additionsAdvisory(239, 300); got != "" {
		t.Fatalf("expected no advisory at 239/300, got %q", got)
	}
	if got := additionsAdvisory(240, 300); !strings.Contains(got, "240/300") {
		t.Fatalf("expected advisory at 240/300, got %q", got)
	}
	if got := additionsAdvisory(300, 300); got == "" {
		t.Fatal("expected advisory at 300/300")
	}
	if got := additionsAdvisory(301, 300); got != "" {
		t.Fatalf("over budget is the hard diagnostic, not an advisory: %q", got)
	}
}

func TestFormatTextShowsAdvisoryBeforeDiagnostics(t *testing.T) {
	report := Report{AddedNonBlankLines: 250, Advisory: "approaching the block budget"}
	text := report.FormatText()
	if !strings.Contains(text, "verify: approaching the block budget") {
		t.Fatalf("expected advisory in report text, got:\n%s", text)
	}
	if !strings.Contains(text, "clean, no diagnostics") {
		t.Fatalf("advisory must not read as a diagnostic:\n%s", text)
	}
	if report.HasDiagnostics() {
		t.Fatal("an advisory must never count as a diagnostic")
	}
}

func TestHandoffOnlyReport(t *testing.T) {
	over_budget := Diagnostic{Path: ".", LineStart: 1, Column: 1, Rule: RuleDiffAdditionsMax}
	other := Diagnostic{Path: "a.go", LineStart: 2, Column: 1, Rule: "line-length-max"}

	if !(Report{Diagnostics: []Diagnostic{over_budget}}).HandoffOnly() {
		t.Fatal("budget diagnostic alone is a handoff")
	}
	if (Report{Diagnostics: []Diagnostic{over_budget, other}}).HandoffOnly() {
		t.Fatal("another diagnostic must still be fixed, not handed off")
	}
	if (Report{Diagnostics: []Diagnostic{other}}).HandoffOnly() {
		t.Fatal("a non-budget diagnostic is never a handoff")
	}
	if (Report{}).HandoffOnly() {
		t.Fatal("a clean report is not a handoff")
	}
}

func TestFormatTextAnnouncesHandoff(t *testing.T) {
	report := Report{
		AddedNonBlankLines: 401,
		Diagnostics: []Diagnostic{{
			Path: ".", LineStart: 1, Column: 1,
			Rule:    RuleDiffAdditionsMax,
			Message: "added 401 non-blank lines (max 300)",
		}},
	}
	text := report.FormatText()
	if !strings.Contains(text, "block over budget; hand off with next steps") {
		t.Fatalf("expected handoff line in report text, got:\n%s", text)
	}
	if !report.HasDiagnostics() || !report.HandoffOnly() {
		t.Fatal("handoff is still a hard diagnostic")
	}
	more := Report{
		AddedNonBlankLines: 401,
		Diagnostics: []Diagnostic{
			{Path: ".", LineStart: 1, Column: 1, Rule: RuleDiffAdditionsMax},
			{Path: "a.go", LineStart: 1, Column: 101, Rule: "line-length-max"},
		},
	}
	if strings.Contains(more.FormatText(), "hand off") {
		t.Fatalf("handoff must not be announced while other rules still fail:\n%s",
			more.FormatText())
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

// There is no notes-doc exemption: handoffs are replies, so a HANDOFF.md or
// TODO.md written anyway is charged to the block like any other added line.
func TestParseUnifiedDiffChargesNotesDocsToBudget(t *testing.T) {
	diff_text := strings.Join([]string{
		"diff --git a/HANDOFF.md b/HANDOFF.md",
		"+++ b/HANDOFF.md",
		"@@ -0,0 +1,2 @@",
		"+# Handoff",
		"+next steps",
		"diff --git a/COMPACTION_HANDOFF.md b/COMPACTION_HANDOFF.md",
		"+++ b/COMPACTION_HANDOFF.md",
		"@@ -0,0 +1 @@",
		"+compaction notes",
		"diff --git a/internal/engine/engine.go b/internal/engine/engine.go",
		"+++ b/internal/engine/engine.go",
		"@@ -1 +1,2 @@",
		"+real_code",
		"diff --git a/README.md b/README.md",
		"+++ b/README.md",
		"@@ -0,0 +1 @@",
		"+documented behaviour",
	}, "\n")

	result, err := ParseUnifiedDiff(diff_text)
	if err != nil {
		t.Fatalf("ParseUnifiedDiff failed: %v", err)
	}
	// Every non-blank added line counts, notes files included.
	if result.AddedNonBlankLines != 5 {
		t.Fatalf("expected 5 budgeted lines, got %d", result.AddedNonBlankLines)
	}
	for _, path := range []string{"HANDOFF.md", "COMPACTION_HANDOFF.md", "README.md"} {
		if _, ok := result.RangesByPath[path]; !ok {
			t.Fatalf("%s should be diff-scanned", path)
		}
	}
}

func TestFilterToRangesDropsUntouchedFindings(t *testing.T) {
	diagnostics := []Diagnostic{
		{Path: "src/App.jsx", LineStart: 5, Rule: "lint/style/useConst"},
		{Path: "src/App.jsx", LineStart: 40, Rule: "lint/style/useConst"},
		{Path: "src/Other.jsx", LineStart: 5, Rule: "lint/style/useConst"},
	}
	ranges := map[string][]LineRange{
		"src/App.jsx": {{Start: 4, End: 6}},
	}
	kept := filterToRanges(diagnostics, ranges)
	if len(kept) != 1 || kept[0].LineStart != 5 || kept[0].Path != "src/App.jsx" {
		t.Fatalf("expected only the finding inside the hunk, got %+v", kept)
	}
}

func TestRequestPathsForClaimsOnlyChangedFiles(t *testing.T) {
	request := Request{Ranges: map[string][]LineRange{
		"src/App.jsx":       {{Start: 1, End: 2}},
		"src/util.ts":       {{Start: 1, End: 2}},
		"README.md":         {{Start: 1, End: 2}},
		"node_modules/a.js": {{Start: 1, End: 2}},
	}}
	adapter := &BiomeAdapter{ConfigPath: "baseline.biome.json"}
	paths := request.pathsFor(adapter.Languages())
	if len(paths) != 2 || paths[0] != "src/App.jsx" || paths[1] != "src/util.ts" {
		t.Fatalf("expected the two claimed source paths, got %v", paths)
	}
}

// fakeAdapter records whether it ran and returns canned findings.
type fakeAdapter struct {
	name      string
	languages []string
	available bool
	findings  []Diagnostic
	err       error
	ran       bool
}

func (adapter *fakeAdapter) Name() string          { return adapter.name }
func (adapter *fakeAdapter) Languages() []string   { return adapter.languages }
func (adapter *fakeAdapter) Gate() Gate            { return GateLint }
func (adapter *fakeAdapter) Available(string) bool { return adapter.available }
func (adapter *fakeAdapter) Run(ctx context.Context, request Request) ([]Diagnostic, error) {
	_ = ctx
	_ = request
	adapter.ran = true
	return adapter.findings, adapter.err
}

func TestRunAdaptersFailsOpenWhenToolMissing(t *testing.T) {
	adapter := &fakeAdapter{
		name:      "missing-tool",
		languages: []string{".ts"},
		available: false,
		findings:  []Diagnostic{{Path: "src/a.ts", LineStart: 1, Rule: "boom"}},
	}
	request := Request{Ranges: map[string][]LineRange{"src/a.ts": {{Start: 1, End: 1}}}}
	diagnostics, skipped := runAdapters(context.Background(), []Adapter{adapter}, request)
	if len(diagnostics) != 0 {
		t.Fatalf("a missing tool must never produce diagnostics, got %+v", diagnostics)
	}
	if adapter.ran {
		t.Fatal("Run must not be called when the tool is unavailable")
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "not installed") {
		t.Fatalf("expected a skipped note, got %v", skipped)
	}
}

func TestRunAdaptersSkipsWhenNoChangedFileMatches(t *testing.T) {
	adapter := &fakeAdapter{
		name:      "typescript-only",
		languages: []string{".ts"},
		available: true,
		findings:  []Diagnostic{{Path: "README.md", LineStart: 1, Rule: "boom"}},
	}
	request := Request{Ranges: map[string][]LineRange{"README.md": {{Start: 1, End: 1}}}}
	diagnostics, skipped := runAdapters(context.Background(), []Adapter{adapter}, request)
	if len(diagnostics) != 0 || len(skipped) != 0 || adapter.ran {
		t.Fatalf("adapter must not run outside its languages: %+v %v", diagnostics, skipped)
	}
}

func TestParseBiomeReportDropsParseErrorsAndNormalisesPaths(t *testing.T) {
	data := []byte(`{"diagnostics":[
		{"severity":"error","category":"parse","message":"syntax",
		 "location":{"path":"/repo/src/broken.ts","start":{"line":1,"column":1},
		 "end":{"line":1,"column":2}}},
		{"severity":"warn","category":"lint/style/useConst","message":"use const",
		 "location":{"path":"/repo/src/ok.ts","start":{"line":4,"column":3},
		 "end":{"line":4,"column":9}}}
	]}`)
	diagnostics, err := parseBiomeReport(data, "/repo")
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(diagnostics) != 1 {
		t.Fatalf("expected the parse error to be dropped, got %+v", diagnostics)
	}
	found := diagnostics[0]
	if found.Path != "src/ok.ts" || found.LineStart != 4 || found.Column != 3 ||
		found.Rule != "lint/style/useConst" || found.Gate != GateLint {
		t.Fatalf("unexpected diagnostic: %+v", found)
	}
}

func TestLSPRuleNameUsesCodeWhenPresent(t *testing.T) {
	cases := []struct {
		diagnostic lspDiagnostic
		want       string
	}{
		{lspDiagnostic{Code: "TS2322"}, "lsp/TS2322"},
		{lspDiagnostic{Code: float64(2304)}, "lsp/2304"},
		{lspDiagnostic{Source: "eslint"}, "lsp/eslint"},
		{lspDiagnostic{}, "lsp/diagnostic"},
	}
	for _, test_case := range cases {
		if got := lspRuleName(test_case.diagnostic); got != test_case.want {
			t.Fatalf("lspRuleName(%+v) = %q, want %q",
				test_case.diagnostic, got, test_case.want)
		}
	}
}

func TestLSPLanguageIDByExtension(t *testing.T) {
	cases := map[string]string{
		"/repo/src/App.tsx":  "typescriptreact",
		"/repo/src/App.jsx":  "javascriptreact",
		"/repo/src/util.ts":  "typescript",
		"/repo/src/util.mjs": "javascript",
		"/repo/notes.txt":    "plaintext",
	}
	for uri, want := range cases {
		if got := lspLanguageID(uri); got != want {
			t.Fatalf("lspLanguageID(%q) = %q, want %q", uri, got, want)
		}
	}
}

// A server that cannot be started is a skip, not a failure, and the failure
// is remembered so the next turn does not probe again.
func TestLSPSessionRemembersStartFailure(t *testing.T) {
	manager := newLSPManager()
	server := lspServer{
		Name:       "definitely-not-installed",
		Command:    "hex-nonexistent-language-server",
		Extensions: []string{".ts"},
	}
	_, err := manager.sessionFor(context.Background(), server, t.TempDir())
	if !errors.Is(err, errLSPUnavailable) {
		t.Fatalf("expected errLSPUnavailable, got %v", err)
	}
	session, _ := manager.sessionFor(context.Background(), server, t.TempDir())
	if session != nil {
		t.Fatal("a failed server must not leave a usable session")
	}
}

func TestLSPAdapterSkipsWhenServerMissing(t *testing.T) {
	adapter := &lspAdapter{server: lspServer{
		Name:       "missing",
		Command:    "hex-nonexistent-language-server",
		Extensions: []string{".ts"},
	}}
	request := Request{Ranges: map[string][]LineRange{"src/a.ts": {{Start: 1, End: 1}}}}
	diagnostics, skipped := runAdapters(context.Background(), []Adapter{adapter}, request)
	if len(diagnostics) != 0 {
		t.Fatalf("a missing server must never produce diagnostics: %+v", diagnostics)
	}
	if len(skipped) == 0 {
		t.Fatal("a missing server must be reported as skipped")
	}
}

// The reason the LSP tier exists: a shape change to one module must report
// the importer the change did not edit. The importer is opened by the
// adapter's own scan, so the finding is never on a changed line.
func TestLSPAdapterReportsImporterBreakage(t *testing.T) {
	if resolveBinary(".", "typescript-language-server") == "" {
		t.Skip("typescript-language-server not installed")
	}
	typescript_path := "/home/mikepjb/src/js-evergreen/node_modules/typescript"
	if _, err := os.Stat(typescript_path); err != nil {
		t.Skip("no typescript installation to link")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "node_modules", "typescript")
	if err := os.Symlink(typescript_path, link); err != nil {
		t.Fatal(err)
	}
	config := `{"compilerOptions":{"target":"ES2020","module":"ESNext",` +
		`"moduleResolution":"bundler","strict":true,"noEmit":true},"include":["src"]}`
	writeFileOrFail(t, filepath.Join(dir, "tsconfig.json"), config)
	// widget takes a string now, so page.ts's widget(1) no longer compiles.
	widget := "export const widget = (n: string): string => n\n"
	page := "import { widget } from './widget'\n" +
		"export const render = () => widget(1)\n"
	writeFileOrFail(t, filepath.Join(dir, "src", "widget.ts"), widget)
	writeFileOrFail(t, filepath.Join(dir, "src", "page.ts"), page)
	adapter := &lspAdapter{server: defaultLSPServers()[0]}
	request := Request{WorkDir: dir, Ranges: map[string][]LineRange{
		"src/widget.ts": {{Start: 1, End: 1}},
	}}
	diagnostics, err := adapter.Run(context.Background(), request)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	kept := filterFindings(adapter, diagnostics, request.Ranges)
	found_importer := false
	for _, diagnostic := range kept {
		if strings.HasSuffix(diagnostic.Path, "page.ts") {
			found_importer = true
		}
	}
	if !found_importer {
		t.Fatalf("expected a diagnostic for the importer page.ts, got %+v", kept)
	}
}

func writeFileOrFail(t *testing.T, path string, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFilterFindingsKeepsCrossFileFindingsOnlyForCrossFileChecks(t *testing.T) {
	ranges := map[string][]LineRange{"src/a.ts": {{Start: 1, End: 1}}}
	diagnostics := []Diagnostic{
		{Path: "src/a.ts", LineStart: 1, Rule: "lint/x"},
		{Path: "src/a.ts", LineStart: 9, Rule: "lint/x"},
		{Path: "src/importer.ts", LineStart: 4, Rule: "lsp/2345"},
	}
	plain := filterFindings(&fakeAdapter{name: "plain"}, diagnostics, ranges)
	if len(plain) != 1 || plain[0].LineStart != 1 {
		t.Fatalf("a plain check keeps only changed-line findings, got %+v", plain)
	}
	cross := filterFindings(&crossFileFake{name: "cross"}, diagnostics, ranges)
	if len(cross) != 2 {
		t.Fatalf("a cross-file check keeps the importer finding too, got %+v", cross)
	}
}

type crossFileFake struct{ name string }

func (adapter *crossFileFake) Name() string          { return adapter.name }
func (adapter *crossFileFake) Languages() []string   { return []string{".ts"} }
func (adapter *crossFileFake) Gate() Gate            { return GateLint }
func (adapter *crossFileFake) Available(string) bool { return true }
func (adapter *crossFileFake) ReportsCrossFile() bool {
	return true
}
func (adapter *crossFileFake) Run(ctx context.Context, request Request) ([]Diagnostic, error) {
	_ = ctx
	_ = request
	return nil, nil
}

// An idle session must be released; one that is in use must never be.
func TestLSPManagerEvictsIdleSessionsOnly(t *testing.T) {
	manager := newLSPManager()
	server := lspServer{Name: "test", Command: "test", Extensions: []string{".ts"}}
	idle_key := "test\x00/idle"
	busy_key := "test\x00/busy"
	idle := &lspSession{server: server, work_dir: "/idle"}
	busy := &lspSession{server: server, work_dir: "/busy"}
	idle.last_used = time.Now().Add(-2 * lsp_idle_ttl)
	busy.last_used = time.Now()
	manager.sessions[idle_key] = idle
	manager.sessions[busy_key] = busy

	manager.evictIdle()

	if _, ok := manager.sessions[idle_key]; ok {
		t.Fatal("an idle session must be evicted")
	}
	if _, ok := manager.sessions[busy_key]; !ok {
		t.Fatal("a session in use must not be evicted")
	}
}

// Binding cancels with the owner: the reaper stops every session it kept.
func TestLSPManagerBindStopsSessionsOnCancel(t *testing.T) {
	manager := newLSPManager()
	server := lspServer{Name: "test", Command: "test", Extensions: []string{".ts"}}
	session := &lspSession{server: server, work_dir: "/proj", last_used: time.Now()}
	manager.sessions["test\x00/proj"] = session

	ctx, cancel := context.WithCancel(context.Background())
	manager.bind(ctx)
	cancel()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		remaining := len(manager.sessions)
		manager.mu.Unlock()
		if remaining == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("sessions must be stopped when the owner's context is cancelled")
}

// The binary probe is asked once per process, not once per turn, and every
// adapter shares the one answer: the same tool is asked about by the manager
// and by the linter adapters that run beside it.
func TestBinaryProbeIsMemoisedAcrossAdapters(t *testing.T) {
	dir := t.TempDir()
	// A project-local install must beat PATH, which is the whole reason the
	// probe is per project rather than per process.
	writeAt(t, filepath.Join(dir, "node_modules", ".bin", "hex-probe-tool"), "#!/bin/sh\n")
	if got := probeBinary(dir, "hex-probe-tool"); got != filepath.Join(
		dir, "node_modules", ".bin", "hex-probe-tool") {
		t.Fatalf("expected the project-local binary, got %q", got)
	}
	probes_mu.Lock()
	probes[dir+"\x00hex-probe-tool"] = "/cached/path"
	probes_mu.Unlock()
	if got := probeBinary(dir, "hex-probe-tool"); got != "/cached/path" {
		t.Fatalf("expected the memoised path, got %q", got)
	}
	// The manager's probe is the same memo, not a second cache.
	manager := newLSPManager()
	if got := manager.probe(dir, "hex-probe-tool"); got != "/cached/path" {
		t.Fatalf("the manager must share the memo, got %q", got)
	}
	if got := probeBinary("/elsewhere", "hex-nonexistent-tool"); got != "" {
		t.Fatalf("a missing tool must resolve to empty, got %q", got)
	}
}
