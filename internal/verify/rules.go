package verify

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

var (
	paired_abbrev_re = regexp.MustCompile(`\b(dest|dst)\b`)
	func_start_re    = regexp.MustCompile(
		`^\s*(export\s+)?(async\s+)?(pub\s+)?(func|function|fn)\b`,
	)
	loop_header_re = regexp.MustCompile(`^\s*(for|while)\b(.*)$`)
	if_header_re   = regexp.MustCompile(`^\s*if\b(.*)$`)
	ident_re       = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]*\b`)
)

func Verify(ctx context.Context, options Options) (Report, error) {
	options = normalizeOptions(options)
	diff_result, err := CollectDiff(ctx, options)
	// Outside a git repo there is nothing to diff, so there is no block to
	// measure: report the other checks and skip the added-line budget rather
	// than failing the whole call.
	outside_repo := errors.Is(err, ErrOutsideGitRepo)
	if err != nil && !outside_repo {
		return Report{}, err
	}

	report := Report{
		AddedNonBlankLines: diff_result.AddedNonBlankLines,
		AddedLinesMax:      options.AdditionsMax,
	}
	if outside_repo {
		report.Skipped = append(report.Skipped,
			"diff-additions-max skipped: not a git repository, nothing to diff")
	} else if diff_result.AddedNonBlankLines > options.AdditionsMax {
		report.Diagnostics = append(report.Diagnostics, Diagnostic{
			Path:      ".",
			LineStart: 1,
			LineEnd:   1,
			Column:    1,
			Rule:      RuleDiffAdditionsMax,
			Message: fmt.Sprintf(
				"added %d non-blank lines (max %d); split into reviewable blocks",
				diff_result.AddedNonBlankLines,
				options.AdditionsMax,
			),
		})
	} else {
		report.Advisory = additionsAdvisory(
			diff_result.AddedNonBlankLines,
			options.AdditionsMax,
		)
	}

	paths := sortedKeys(diff_result.RangesByPath)
	for _, path := range paths {
		if IsExcludedPath(path) {
			continue
		}
		full_path := filepath.Join(options.WorkDir, path)
		content, ok, read_err := readBoundedFile(full_path, file_bytes_max)
		if read_err != nil {
			return Report{}, read_err
		}
		if !ok {
			continue
		}
		diags := CheckFile(path, content, diff_result.RangesByPath[path], options)
		report.Diagnostics = append(report.Diagnostics, diags...)
	}

	adapter_diags, skipped := runAdapters(ctx, options.Adapters, Request{
		WorkDir: options.WorkDir,
		Ranges:  diff_result.RangesByPath,
	})
	report.Diagnostics = append(report.Diagnostics, adapter_diags...)
	report.Skipped = append(report.Skipped, skipped...)
	return report, nil
}

// VerifyPass runs the end-of-pass checks — the project's own test suite — and
// nothing else. It is a separate entry point rather than a flag on Verify
// because the two answer different questions: Verify asks "is this diff
// clean?", once per turn, and VerifyPass asks "does the project's own suite
// still pass?", once when the pass is over. Running both from one call would
// either pay for the suite every turn or report findings the per-turn checks
// already gave.
//
// The suite is not diff-scoped, so it does not go through runAdapters: there
// is no changed path to scope it to, and a missing tool is not reported here —
// the per-turn report already said so.
func VerifyPass(ctx context.Context, work_dir string) Report {
	var diagnostics []Diagnostic
	for _, adapter := range PassAdapters() {
		if !adapter.Available(work_dir) {
			continue
		}
		run_ctx, cancel := context.WithTimeout(ctx, adapterRunTimeout(adapter))
		found, err := adapter.Run(run_ctx, Request{WorkDir: work_dir})
		cancel()
		if err != nil {
			diagnostics = append(diagnostics, Diagnostic{
				Path:      ".",
				LineStart: 1,
				LineEnd:   1,
				Column:    1,
				Rule:      RuleTestScript,
				Message:   fmt.Sprintf("%s skipped: %v", adapter.Name(), err),
				Gate:      GateTest,
			})
			continue
		}
		diagnostics = append(diagnostics, found...)
	}
	return Report{Diagnostics: diagnostics}
}

func CheckFile(
	path string,
	content string,
	ranges []LineRange,
	options Options,
) []Diagnostic {
	options = normalizeOptions(options)
	lines := strings.Split(content, "\n")
	var diagnostics []Diagnostic

	diagnostics = append(diagnostics, checkLineRules(path, lines, ranges, options)...)
	if isCodeFile(path) {
		diagnostics = append(diagnostics, checkFunctionLengths(path, lines, ranges, options)...)
		diagnostics = append(diagnostics, checkLoopInvariantIfs(path, lines, ranges)...)
	}
	return dropDisabledRules(diagnostics, options)
}

// dropDisabledRules removes the findings of any rule the project switched off.
// It filters at the end rather than gating each check, so one place decides and
// a rule added later is switched off by the same name it reports under.
func dropDisabledRules(diagnostics []Diagnostic, options Options) []Diagnostic {
	if len(options.DisabledRules) == 0 {
		return diagnostics
	}
	kept := diagnostics[:0]
	for _, diagnostic := range diagnostics {
		if options.DisabledRules[diagnostic.Rule] {
			continue
		}
		kept = append(kept, diagnostic)
	}
	return kept
}

func checkLineRules(
	path string,
	lines []string,
	ranges []LineRange,
	options Options,
) []Diagnostic {
	var diagnostics []Diagnostic
	blank_run := uint32(0)

	for index, line := range lines {
		line_number := uint32(index + 1)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			blank_run++
		} else {
			blank_run = 0
		}
		if !lineInRanges(line_number, ranges) {
			continue
		}
		width := displayWidth(line)
		if width > options.LineLengthMax && !isProsePath(path) {
			diagnostics = append(diagnostics, Diagnostic{
				Path:      path,
				LineStart: line_number,
				LineEnd:   line_number,
				Column:    options.LineLengthMax + 1,
				Rule:      "line-length-max",
				Message: fmt.Sprintf(
					"line is %d columns (max %d)",
					width,
					options.LineLengthMax,
				),
			})
		}
		if blank_run == 2 {
			diagnostics = append(diagnostics, Diagnostic{
				Path:      path,
				LineStart: line_number,
				LineEnd:   line_number,
				Column:    1,
				Rule:      "blank-line-hygiene",
				Message:   "collapse consecutive blank lines into a single blank line",
			})
		}
		if isCodeFile(path) && !isCommentLine(trimmed) {
			code_only := stripStringsAndComments(line)
			if paired_abbrev_re.MatchString(code_only) {
				diagnostics = append(diagnostics, Diagnostic{
					Path:      path,
					LineStart: line_number,
					LineEnd:   line_number,
					Column:    1,
					Rule:      "equal-length-paired-names",
					Message:   "avoid 'dest'/'dst'; prefer equal-length 'source'/'target'",
				})
			}
		}
	}
	return diagnostics
}

func checkFunctionLengths(
	path string,
	lines []string,
	ranges []LineRange,
	options Options,
) []Diagnostic {
	var diagnostics []Diagnostic
	in_func := false
	func_start := uint32(0)
	brace_depth := 0
	seen_open := false

	for index, line := range lines {
		line_number := uint32(index + 1)
		if !in_func {
			if func_start_re.MatchString(line) {
				in_func = true
				func_start = line_number
				brace_depth = 0
				seen_open = false
			} else {
				continue
			}
		}
		opens, closes := countBraces(line)
		if opens > 0 {
			seen_open = true
		}
		brace_depth += opens - closes
		if seen_open && brace_depth <= 0 {
			span := line_number - func_start + 1
			if span > options.FunctionLengthMax && rangeOverlaps(func_start, line_number, ranges) {
				diagnostics = append(diagnostics, Diagnostic{
					Path:      path,
					LineStart: func_start,
					LineEnd:   line_number,
					Column:    1,
					Rule:      "function-length-max",
					Message: fmt.Sprintf(
						"function spans %d lines (max %d)",
						span,
						options.FunctionLengthMax,
					),
				})
			}
			in_func = false
		}
	}
	return diagnostics
}

func checkLoopInvariantIfs(path string, lines []string, ranges []LineRange) []Diagnostic {
	var diagnostics []Diagnostic
	for index := 0; index < len(lines); index++ {
		trimmed := strings.TrimSpace(lines[index])
		if isCommentLine(trimmed) {
			continue
		}
		match := loop_header_re.FindStringSubmatch(lines[index])
		if match == nil {
			continue
		}
		loop_end, ok := findBlockEnd(lines, index)
		if !ok {
			continue
		}
		loop_vars := extractLoopVars(match[2])
		collectBodyMutatedVars(lines[index+1:loop_end+1], loop_vars)
		diagnostics = append(
			diagnostics,
			checkLoopBodyIfs(path, lines, index+1, loop_end, loop_vars, ranges)...,
		)
	}
	return diagnostics
}

func findBlockEnd(lines []string, start int) (int, bool) {
	depth := 0
	seen_open := false
	for index := start; index < len(lines); index++ {
		opens, closes := countBraces(lines[index])
		if opens > 0 {
			seen_open = true
		}
		depth += opens - closes
		if seen_open && depth <= 0 {
			return index, true
		}
	}
	return 0, false
}

func collectBodyMutatedVars(body_lines []string, loop_vars map[string]bool) {
	for _, raw_line := range body_lines {
		code := stripStringsAndComments(raw_line)
		trimmed := strings.TrimSpace(code)
		if trimmed == "" {
			continue
		}
		if match := if_header_re.FindStringSubmatch(code); match != nil {
			if semi := strings.Index(match[1], ";"); semi >= 0 {
				addAssignedIdents(match[1][:semi], loop_vars)
			}
			continue
		}
		addAssignedIdents(trimmed, loop_vars)
	}
}

func addAssignedIdents(stmt string, target map[string]bool) {
	for _, op := range []string{":=", "+=", "-=", "*=", "/=", "="} {
		idx := strings.Index(stmt, op)
		if idx <= 0 {
			continue
		}
		// Skip equality/comparison operators such as ==, !=, <=, >=.
		if op == "=" {
			prev := stmt[idx-1]
			next_is_eq := idx+1 < len(stmt) && stmt[idx+1] == '='
			if prev == '=' || prev == '!' || prev == '<' || prev == '>' || next_is_eq {
				continue
			}
		}
		lhs := stmt[:idx]
		for _, ident := range ident_re.FindAllString(lhs, -1) {
			if ident != "_" {
				target[ident] = true
			}
		}
		return
	}
	for _, suffix := range []string{"++", "--"} {
		if idx := strings.Index(stmt, suffix); idx > 0 {
			for _, ident := range ident_re.FindAllString(stmt[:idx], -1) {
				target[ident] = true
			}
		}
	}
}

func checkLoopBodyIfs(
	path string,
	lines []string,
	start int,
	end int,
	loop_vars map[string]bool,
	ranges []LineRange,
) []Diagnostic {
	var diagnostics []Diagnostic
	for index := start; index <= end; index++ {
		code := stripStringsAndComments(lines[index])
		match := if_header_re.FindStringSubmatch(code)
		if match == nil {
			continue
		}
		line_number := uint32(index + 1)
		if !lineInRanges(line_number, ranges) {
			continue
		}
		condition := match[1]
		if strings.Contains(condition, ";") || strings.Contains(condition, ":=") ||
			strings.Contains(condition, ".Err()") {
			continue
		}
		if isLoopInvariant(condition, loop_vars) {
			diagnostics = append(diagnostics, Diagnostic{
				Path:      path,
				LineStart: line_number,
				LineEnd:   line_number,
				Column:    1,
				Rule:      "hoist-loop-invariant-if",
				Message:   "condition appears loop-invariant; consider hoisting",
			})
		}
	}
	return diagnostics
}

func stripStringsAndComments(line string) string {
	var builder strings.Builder
	in_quote := byte(0)
	escaped := false

	for index := 0; index < len(line); index++ {
		char := line[index]
		if escaped {
			escaped = false
			continue
		}
		if char == '\\' && in_quote != 0 && in_quote != '`' {
			escaped = true
			continue
		}
		if in_quote != 0 {
			if char == in_quote {
				in_quote = 0
			}
			continue
		}
		if char == '"' || char == '\'' || char == '`' {
			in_quote = char
			continue
		}
		if char == '/' && index+1 < len(line) && line[index+1] == '/' {
			break
		}
		builder.WriteByte(char)
	}
	return builder.String()
}

func extractLoopVars(header string) map[string]bool {
	vars := map[string]bool{}
	keywords := map[string]bool{
		"range": true, "const": true, "let": true, "var": true,
		"of": true, "in": true, "true": true, "false": true,
	}
	for _, token := range ident_re.FindAllString(header, -1) {
		if token != "_" && !keywords[token] {
			vars[token] = true
		}
	}
	return vars
}

func isLoopInvariant(condition string, loop_vars map[string]bool) bool {
	if len(loop_vars) == 0 {
		return false
	}
	tokens := ident_re.FindAllString(condition, -1)
	if len(tokens) == 0 {
		return false
	}
	for _, token := range tokens {
		if loop_vars[token] {
			return false
		}
	}
	return true
}

// additionsAdvisory nudges the agent to plan a handoff before the hard budget
// is reached. It returns "" outside the approach band; it never produces a
// Diagnostic, so it cannot fail a tool call or a turn.
func additionsAdvisory(added uint32, max uint32) string {
	if added < advisoryAdditionsMin(max) || added > max {
		return ""
	}
	return fmt.Sprintf(
		"approaching the block budget (%d/%d added non-blank lines); "+
			"finish this block and hand off with next steps",
		added,
		max,
	)
}

func advisoryAdditionsMin(max uint32) uint32 {
	return max - max/advisory_band_divisor
}

func normalizeOptions(options Options) Options {
	if options.AdditionsMax == 0 {
		options.AdditionsMax = addition_count_default
	}
	if options.LineLengthMax == 0 {
		options.LineLengthMax = line_length_default
	}
	if options.FunctionLengthMax == 0 {
		options.FunctionLengthMax = func_length_default
	}
	if options.TimeoutMsMax == 0 {
		options.TimeoutMsMax = timeout_ms_default
	}
	return options
}

func displayWidth(line string) uint32 {
	width := uint32(0)
	for _, char := range line {
		if char == '\t' {
			width += tab_width_columns - (width % tab_width_columns)
		} else if utf8.ValidRune(char) {
			width++
		}
	}
	return width
}

func countBraces(line string) (int, int) {
	opens := 0
	closes := 0
	in_quote := byte(0)
	escaped := false

	for index := 0; index < len(line); index++ {
		char := line[index]
		if escaped {
			escaped = false
			continue
		}
		if char == '\\' && in_quote != 0 {
			escaped = true
			continue
		}
		if in_quote != 0 {
			if char == in_quote {
				in_quote = 0
			}
			continue
		}
		if char == '"' || char == '\'' || char == '`' {
			in_quote = char
			continue
		}
		if char == '/' && index+1 < len(line) && line[index+1] == '/' {
			break
		}
		switch char {
		case '{':
			opens++
		case '}':
			closes++
		}
	}
	return opens, closes
}

func lineInRanges(line_number uint32, ranges []LineRange) bool {
	for _, line_range := range ranges {
		if line_number >= line_range.Start && line_number <= line_range.End {
			return true
		}
	}
	return false
}

func rangeOverlaps(start uint32, end uint32, ranges []LineRange) bool {
	for _, line_range := range ranges {
		if line_range.Start <= end && line_range.End >= start {
			return true
		}
	}
	return false
}

func isCodeFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".java", ".zig":
		return true
	default:
		return false
	}
}

func isCommentLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "//") ||
		strings.HasPrefix(trimmed, "/*") ||
		strings.HasPrefix(trimmed, "*")
}

func sortedKeys(ranges_by_path map[string][]LineRange) []string {
	keys := make([]string, 0, len(ranges_by_path))
	for key := range ranges_by_path {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
