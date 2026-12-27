package verify

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// JavaFmtAdapter runs google-java-format over the changed Java files, scoped
// to the changed line ranges so pre-existing misformatting elsewhere in the
// file stays out of the report.
//
// google-java-format is a jar, not a binary: the adapter finds the jar and
// runs it with the java on PATH. A repo with no jar is reported as skipped,
// never as an error, the same way a missing binary is for every other check.
type JavaFmtAdapter struct {
	// JarPath is the resolved google-java-format jar, empty when not found.
	JarPath string
}

func (adapter *JavaFmtAdapter) Name() string {
	return "google-java-format"
}

func (adapter *JavaFmtAdapter) Languages() []string {
	return []string{".java"}
}

func (adapter *JavaFmtAdapter) Gate() Gate {
	return GateLint
}

// Slow takes the build timeout: every invocation pays a JVM start (~0.7s
// measured), and a dirty file costs one call per changed range, so a block
// touching a few Java files is past the linter tier's 5s.
func (adapter *JavaFmtAdapter) Slow() bool {
	return true
}

func (adapter *JavaFmtAdapter) Available(work_dir string) bool {
	if probeBinary(work_dir, "java") == "" {
		return false
	}
	return adapter.jarFor(work_dir) != ""
}

// jarFor picks the jar to run: an explicit path when one was configured,
// otherwise whatever resolves for the project being checked.
func (adapter *JavaFmtAdapter) jarFor(work_dir string) string {
	if adapter.JarPath != "" {
		return adapter.JarPath
	}
	return ResolveJavaFormatJar(work_dir)
}

// Run reports the changed ranges formatting would rewrite.
//
// The tool has no per-line report: it says only that the range it was given
// would change, so a finding names the range. One call checks the whole file
// — repeated --lines flags union, so that is the cheap path for a clean file —
// and only a file that is dirty pays one more call per range to attribute the
// finding to the range that is actually wrong.
func (adapter *JavaFmtAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	paths := request.pathsFor(adapter.Languages())
	if len(paths) == 0 {
		return nil, nil
	}
	java := resolveBinary(request.WorkDir, "java")
	var diagnostics []Diagnostic
	for _, path := range paths {
		if ctx.Err() != nil {
			return diagnostics, ctx.Err()
		}
		found, err := adapter.checkFile(ctx, java, request, path)
		if err != nil {
			return diagnostics, err
		}
		diagnostics = append(diagnostics, found...)
	}
	return diagnostics, nil
}

// checkFile returns the changed ranges of one file that formatting would
// rewrite.
func (adapter *JavaFmtAdapter) checkFile(
	ctx context.Context,
	java string,
	request Request,
	path string,
) ([]Diagnostic, error) {
	ranges := request.Ranges[path]
	if len(ranges) == 0 {
		return nil, nil
	}
	changed, err := adapter.wouldChange(ctx, java, request.WorkDir, path, ranges)
	if err != nil || !changed {
		return nil, err
	}
	var diagnostics []Diagnostic
	for _, line_range := range ranges {
		dirty, range_err := adapter.wouldChange(
			ctx, java, request.WorkDir, path, []LineRange{line_range},
		)
		if range_err != nil {
			return diagnostics, range_err
		}
		if !dirty {
			continue
		}
		diagnostics = append(diagnostics, Diagnostic{
			Path:      path,
			LineStart: line_range.Start,
			LineEnd:   line_range.End,
			Column:    1,
			Rule:      "java-format",
			Message:   "changed lines are not google-java-format formatted",
			Gate:      GateLint,
		})
	}
	return diagnostics, nil
}

// wouldChange runs the formatter over the given ranges in dry-run mode. It
// prints the file path on stdout when the ranges would change; a parse error
// goes to stderr and prints nothing to stdout, which is the compiler's finding
// rather than a formatting one, so stdout is the only signal read here.
func (adapter *JavaFmtAdapter) wouldChange(
	ctx context.Context,
	java string,
	work_dir string,
	path string,
	ranges []LineRange,
) (bool, error) {
	args := javaFormatArgs(adapter.jarFor(work_dir), path, ranges)
	result, err := runCommandBounded(
		ctx, work_dir, adapter_bytes_max, java, args...,
	)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(result.Stdout)) != "", nil
}

// javaFormatArgs builds one invocation. google-java-format rejects a "--"
// separator, so the path is the last argument with no separator and no range
// after it, which keeps a leading dash in it from being read as a flag.
func javaFormatArgs(jar_path string, path string, ranges []LineRange) []string {
	args := []string{
		"-jar", jar_path,
		"--dry-run",
		"--set-exit-if-changed",
	}
	for _, line_range := range ranges {
		args = append(args, "--lines="+
			strconv.FormatUint(uint64(line_range.Start), 10)+":"+
			strconv.FormatUint(uint64(line_range.End), 10))
	}
	return append(args, path)
}

// ResolveJavaFormatJar finds the google-java-format jar: $JAVA_FMT_JAR first,
// then a jar dropped at the project root or in tools/ or bin/, so a repo can
// pin a version without a global install.
func ResolveJavaFormatJar(work_dir string) string {
	if override := strings.TrimSpace(os.Getenv("JAVA_FMT_JAR")); override != "" {
		return override
	}
	for _, candidate := range []string{
		filepath.Join(work_dir, "google-java-format.jar"),
		filepath.Join(work_dir, "tools", "google-java-format.jar"),
		filepath.Join(work_dir, "bin", "google-java-format.jar"),
	} {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}
