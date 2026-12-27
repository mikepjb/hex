package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// GoFmtAdapter runs gofmt over the changed Go files and reports the lines that
// are not formatted. It is the Go counterpart of the biome baseline: a stable
// tool with a stable output shape, so the rule holds on any repo regardless of
// what the project's own lint enforces.
type GoFmtAdapter struct{}

func (adapter *GoFmtAdapter) Name() string {
	return "gofmt"
}

func (adapter *GoFmtAdapter) Languages() []string {
	return []string{".go"}
}

func (adapter *GoFmtAdapter) Gate() Gate {
	return GateLint
}

func (adapter *GoFmtAdapter) Available(work_dir string) bool {
	return probeBinary(work_dir, "gofmt") != ""
}

func (adapter *GoFmtAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	paths := request.pathsFor(adapter.Languages())
	if len(paths) == 0 {
		return nil, nil
	}
	binary := resolveBinary(request.WorkDir, "gofmt")
	args := append([]string{"-d", "--"}, paths...)
	result, err := runCommandBounded(
		ctx, request.WorkDir, adapter_bytes_max, binary, args...,
	)
	if err != nil {
		return nil, err
	}
	return parseGoFmtDiff(string(result.Stdout)), nil
}

// parseGoFmtDiff turns gofmt's -d output into one diagnostic per run of lines
// gofmt would rewrite. gofmt exits non-zero whenever a file needs formatting,
// so the diff itself is the signal; a clean run prints nothing at all.
//
// The reported lines are the pre-image ones, i.e. lines of the file as it is
// on disk, so the range filter can tell a line this change left unformatted
// from one the file already had wrong.
func parseGoFmtDiff(diff_text string) []Diagnostic {
	var diagnostics []Diagnostic
	path := ""
	in_hunk := false
	line := uint32(0)
	run_start := uint32(0)
	run_end := uint32(0)
	flush := func() {
		if run_start == 0 {
			return
		}
		diagnostics = append(diagnostics, Diagnostic{
			Path:      path,
			LineStart: run_start,
			LineEnd:   run_end,
			Column:    1,
			Rule:      "gofmt",
			Message:   "line is not gofmt-formatted; run gofmt -w",
			Gate:      GateLint,
		})
		run_start = 0
	}
	for _, text := range strings.Split(diff_text, "\n") {
		if strings.HasPrefix(text, "diff ") {
			flush()
			in_hunk = false
			continue
		}
		if strings.HasPrefix(text, "+++ ") {
			flush()
			path = strings.TrimPrefix(text, "+++ ")
			in_hunk = false
			continue
		}
		if strings.HasPrefix(text, "@@ ") {
			flush()
			start, ok := diffHunkStart(text)
			in_hunk = ok
			line = start
			continue
		}
		if !in_hunk || path == "" {
			continue
		}
		if strings.HasPrefix(text, "-") {
			if run_start == 0 {
				run_start = line
			}
			run_end = line
			line++
			continue
		}
		flush()
		// A post-image line has no pre-image number, so only context lines
		// advance the line counter.
		if !strings.HasPrefix(text, "+") {
			line++
		}
	}
	flush()
	return diagnostics
}

// diffHunkStart reads the pre-image line number out of a "@@ -a,b +c,d @@"
// header, so a diagnostic lands on the line the file actually has.
func diffHunkStart(header string) (uint32, bool) {
	dash := strings.Index(header, "-")
	if dash < 0 {
		return 0, false
	}
	rest := header[dash+1:]
	space := strings.IndexAny(rest, " ,")
	if space < 0 {
		return 0, false
	}
	start, err := strconv.ParseUint(rest[:space], 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(start), true
}

// GoVetAdapter runs `go vet` over the packages the changed files belong to.
// It compiles the package as it goes, which is why it takes the slow-tier
// timeout: a cold build cache costs seconds, not milliseconds.
type GoVetAdapter struct{}

func (adapter *GoVetAdapter) Name() string {
	return "go vet"
}

func (adapter *GoVetAdapter) Languages() []string {
	return []string{".go"}
}

func (adapter *GoVetAdapter) Gate() Gate {
	return GateLint
}

// Slow gives the check the build timeout instead of the linter timeout.
func (adapter *GoVetAdapter) Slow() bool {
	return true
}

func (adapter *GoVetAdapter) Available(work_dir string) bool {
	return probeBinary(work_dir, "go") != ""
}

func (adapter *GoVetAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	dirs := goPackageDirs(request.pathsFor(adapter.Languages()))
	if len(dirs) == 0 {
		return nil, nil
	}
	binary := resolveBinary(request.WorkDir, "go")
	args := append([]string{"vet", "-json"}, dirs...)
	result, err := runCommandBounded(
		ctx, request.WorkDir, adapter_bytes_max, binary, args...,
	)
	if err != nil {
		return nil, err
	}
	// A package that does not compile leaves go vet with nothing to report on
	// standard output; that is the build's problem, not a diagnostic we can
	// attribute to a changed line.
	if len(result.Stdout) == 0 {
		return nil, nil
	}
	return parseGoVetReport(result.Stdout, request.WorkDir)
}

// goPackageDirs maps changed files to the package directories to vet, in the
// "./dir" form the go tool takes as a package pattern.
func goPackageDirs(paths []string) []string {
	seen := map[string]bool{}
	var dirs []string
	for _, path := range paths {
		dir := filepath.ToSlash(filepath.Dir(path))
		if dir == "." || dir == "" {
			dir = "."
		} else {
			dir = "./" + dir
		}
		if seen[dir] {
			continue
		}
		seen[dir] = true
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs
}

// goVetFinding is one analyzer finding. Posn is "path:line:column" and End is
// the same shape for the end of the range.
type goVetFinding struct {
	Posn    string `json:"posn"`
	End     string `json:"end"`
	Message string `json:"message"`
}

// parseGoVetReport decodes go vet's -json output. With more than one package
// the tool writes one JSON object per package back to back with nothing
// between them, so this decodes a stream rather than a single document.
func parseGoVetReport(data []byte, work_dir string) ([]Diagnostic, error) {
	var diagnostics []Diagnostic
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		var report map[string]map[string][]goVetFinding
		if err := decoder.Decode(&report); err != nil {
			if err == io.EOF {
				return diagnostics, nil
			}
			return nil, err
		}
		diagnostics = append(diagnostics, goVetDiagnostics(report, work_dir)...)
	}
}

func goVetDiagnostics(
	report map[string]map[string][]goVetFinding,
	work_dir string,
) []Diagnostic {
	var diagnostics []Diagnostic
	for _, analyzers := range report {
		for analyzer, findings := range analyzers {
			for _, finding := range findings {
				path, line, column, ok := splitPosition(finding.Posn, work_dir)
				if !ok {
					continue
				}
				diagnostics = append(diagnostics, Diagnostic{
					Path:      path,
					LineStart: line,
					LineEnd:   line,
					Column:    column,
					Rule:      "go-vet/" + analyzer,
					Message:   finding.Message,
					Gate:      GateLint,
				})
			}
		}
	}
	return diagnostics
}

// splitPosition decodes a "path:line:column" position into its parts, with the
// path normalised to the work-dir-relative form the report uses.
func splitPosition(posn string, work_dir string) (string, uint32, uint32, bool) {
	rest, column_text, ok := cutLast(posn, ":")
	if !ok {
		return "", 0, 0, false
	}
	path, line_text, ok := cutLast(rest, ":")
	if !ok {
		return "", 0, 0, false
	}
	line, line_err := strconv.ParseUint(line_text, 10, 32)
	column, column_err := strconv.ParseUint(column_text, 10, 32)
	if line_err != nil || column_err != nil {
		return "", 0, 0, false
	}
	return relativePath(path, work_dir), uint32(line), uint32(column), true
}

// cutLast splits text at its last occurrence of sep, returning the text before
// and after it.
func cutLast(text string, sep string) (string, string, bool) {
	index := strings.LastIndex(text, sep)
	if index < 0 {
		return "", "", false
	}
	return text[:index], text[index+len(sep):], true
}
