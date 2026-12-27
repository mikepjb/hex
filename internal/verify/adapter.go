package verify

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Adapter is one external per-language check (a linter or typechecker) run
// alongside the heuristic rules. Adapters are diff-scoped and fail open: a
// tool that is missing, broken, or slow reports nothing and says so in
// Report.Skipped, because a false diagnostic makes the model edit working code
// to silence it.
type Adapter interface {
	Name() string
	// Languages are the file extensions the check claims, e.g. [".ts"].
	Languages() []string
	Gate() Gate
	Available() bool
	Run(ctx context.Context, request Request) ([]Diagnostic, error)
}

// Request is the diff-scoped view an adapter may look at. Ranges maps every
// changed path to its added-line ranges, so an adapter can both choose which
// files to check and drop findings outside the change.
type Request struct {
	WorkDir string
	Ranges  map[string][]LineRange
}

// pathsFor lists the changed files whose extension one of languages claims.
func (request Request) pathsFor(languages []string) []string {
	var paths []string
	for path := range request.Ranges {
		if IsExcludedPath(path) {
			continue
		}
		ext := strings.ToLower(filepath.Ext(path))
		for _, language := range languages {
			if ext == language {
				paths = append(paths, path)
				break
			}
		}
	}
	sort.Strings(paths)
	return paths
}

// runAdapters runs every adapter whose languages match a changed file, each
// under the hard adapter timeout. Errors become skipped notes, never
// diagnostics.
func runAdapters(
	ctx context.Context,
	adapters []Adapter,
	request Request,
) ([]Diagnostic, []string) {
	var diagnostics []Diagnostic
	var skipped []string
	for _, adapter := range adapters {
		if len(request.pathsFor(adapter.Languages())) == 0 {
			continue
		}
		if !adapter.Available() {
			skipped = append(skipped, adapter.Name()+" not installed")
			continue
		}
		run_ctx, cancel := context.WithTimeout(ctx, adapterRunTimeout(adapter))
		found, err := adapter.Run(run_ctx, request)
		cancel()
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s skipped: %v", adapter.Name(), err))
			continue
		}
		diagnostics = append(diagnostics, filterFindings(adapter, found, request.Ranges)...)
	}
	return diagnostics, skipped
}

// crossFileAdapter is implemented by checks that may report on a file the
// change did not edit, such as a language server reporting the importer a
// shape change broke.
type crossFileAdapter interface {
	ReportsCrossFile() bool
}

// slowAdapter is implemented by checks that compile or type-check the
// project, which take seconds cold rather than milliseconds. They get a longer
// hard timeout so a cold build cache reports a complete result instead of
// being skipped every time.
type slowAdapter interface {
	Slow() bool
}

// adapterRunTimeout is the hard timeout for one adapter: the short default for
// a linter, the slow tier's for a check that has to build.
func adapterRunTimeout(adapter Adapter) time.Duration {
	slow, ok := adapter.(slowAdapter)
	if ok && slow.Slow() {
		return adapterSlowTimeout()
	}
	return adapterTimeout()
}

// filterFindings keeps a check's findings that land on a changed line, plus —
// for a check that reports across files — any finding in a file the change did
// not touch, which is the whole point of opening the importers.
func filterFindings(
	adapter Adapter,
	diagnostics []Diagnostic,
	ranges map[string][]LineRange,
) []Diagnostic {
	kept := filterToRanges(diagnostics, ranges)
	cross_file, ok := adapter.(crossFileAdapter)
	if !ok || !cross_file.ReportsCrossFile() {
		return kept
	}
	for _, diagnostic := range diagnostics {
		if _, changed := ranges[diagnostic.Path]; changed {
			continue
		}
		kept = append(kept, diagnostic)
	}
	return kept
}

// filterToRanges keeps only findings that land on a changed line. A tool sees
// whole files, so without this an edit to one line surfaces every pre-existing
// violation in that file.
func filterToRanges(
	diagnostics []Diagnostic,
	ranges map[string][]LineRange,
) []Diagnostic {
	var kept []Diagnostic
	for _, diagnostic := range diagnostics {
		if lineInRanges(diagnostic.LineStart, ranges[diagnostic.Path]) {
			kept = append(kept, diagnostic)
		}
	}
	return kept
}

// commandResult is stdout plus the exit code. Linters exit non-zero to report
// findings, so the exit code alone never means the run failed.
type commandResult struct {
	Stdout   []byte
	ExitCode int
}

// runCommandBounded runs a tool in work_dir, capping stdout at bytes_max. It
// returns an error only when the tool could not be started or its output could
// not be read; a non-zero exit is reported in the result.
func runCommandBounded(
	ctx context.Context,
	work_dir string,
	bytes_max uint64,
	name string,
	args ...string,
) (commandResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = work_dir

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return commandResult{}, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return commandResult{}, err
	}
	limited := io.LimitReader(stdout, int64(bytes_max)+1)
	data, read_err := io.ReadAll(limited)
	wait_err := cmd.Wait()
	if read_err != nil {
		return commandResult{}, read_err
	}
	if uint64(len(data)) > bytes_max {
		return commandResult{}, fmt.Errorf("%s output exceeded %d bytes", name, bytes_max)
	}
	result := commandResult{Stdout: data}
	if wait_err != nil {
		var exit_err *exec.ExitError
		if !errorAs(wait_err, &exit_err) {
			return commandResult{}, wait_err
		}
		result.ExitCode = exit_err.ExitCode()
	}
	return result, nil
}

// resolveBinary finds a tool the way a project would: its own node_modules
// first, then PATH, so a pinned project version wins over a global one.
func resolveBinary(work_dir string, name string) string {
	local := filepath.Join(work_dir, "node_modules", ".bin", name)
	if info, err := os.Stat(local); err == nil && !info.IsDir() {
		return local
	}
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	return ""
}

func adapterTimeout() time.Duration {
	return time.Duration(adapter_timeout_ms_default) * time.Millisecond
}

// adapterSlowTimeout bounds a check that has to build the project. It is a
// timeout, not a target: a warm cache finishes in well under a second.
func adapterSlowTimeout() time.Duration {
	return time.Duration(adapter_slow_timeout_ms_default) * time.Millisecond
}

// errorAs is errors.As without the extra import at every call site.
func errorAs(err error, target **exec.ExitError) bool {
	exit_err, ok := err.(*exec.ExitError)
	if ok {
		*target = exit_err
	}
	return ok
}

var _ = bytes.IndexByte
