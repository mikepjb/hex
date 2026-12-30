package verify

import (
	"fmt"
	"strings"
)

const (
	// RuleDiffAdditionsMax is the added-line budget rule. The engine treats it
	// specially: alone it means "hand off", not "keep trying".
	RuleDiffAdditionsMax string = "diff-additions-max"
	// The heuristic rules. Each is a regex over lines rather than a parser, so
	// each is a heuristic a project may disagree with; naming them here is what
	// lets hex.yaml switch one off by name.
	RuleLineLengthMax          string = "line-length-max"
	RuleBlankLineHygiene       string = "blank-line-hygiene"
	RuleEqualLengthPairedNames string = "equal-length-paired-names"
	RuleFunctionLengthMax      string = "function-length-max"
	RuleHoistLoopInvariantIf   string = "hoist-loop-invariant-if"
	// RuleTestScript is the project's own test suite failing. It is a rule
	// name rather than a bare string so the advisory gate can be recognized by
	// name the way the budget rule is.
	RuleTestScript string = "test-script"

	// GateLint is a style or correctness finding the model should fix.
	GateLint Gate = "lint"
	// GateDiffGate is a workflow boundary; a violation ends the turn as a
	// handoff instead of a retry.
	GateDiffGate Gate = "diff-gate"
	// GateProject is a repository-specific invariant. It is opt-in by
	// definition: nothing repo-specific runs unless the repo configures it.
	GateProject Gate = "project"
	// GateTest is the project's own test suite. It is advisory in the one
	// sense that matters to the loop: the finding is reported so the user sees
	// it, but the turn does not retry on it, because a suite that was already
	// failing (or is flaky) would trap the model in a loop it cannot win.
	GateTest Gate = "test"

	addition_count_default uint32 = 300
	// advisory_band_divisor puts the "approaching the block budget" nudge in
	// the last 1/5 of the added-line budget (240 of 300).
	advisory_band_divisor uint32 = 5
	line_length_default   uint32 = 100
	func_length_default   uint32 = 70
	timeout_ms_default    uint32 = 10_000
	// adapter_timeout_ms_default bounds one language check so no external tool
	// can stretch a turn; a check that overruns is skipped, not failed.
	adapter_timeout_ms_default uint32 = 5_000
	// adapter_slow_timeout_ms_default bounds a check that has to build the
	// project. A cold build cache measured ~4.5s for one small package, so the
	// short timeout would skip the check exactly when it matters most.
	adapter_slow_timeout_ms_default uint32 = 30_000
	// adapter_bytes_max caps tool output the same way diff_bytes_max caps git.
	adapter_bytes_max uint64 = 8 * 1024 * 1024
	file_bytes_max    uint64 = 2 * 1024 * 1024
	diff_bytes_max    uint64 = 16 * 1024 * 1024
	tab_width_columns uint32 = 4
)

type LineRange struct {
	Start uint32 `json:"start"`
	End   uint32 `json:"end"`
}

// Gate classifies how a diagnostic is enforced, so policy can differ without
// every rule knowing about it.
type Gate string

// Diagnostic is a single rule violation. Every rule is a hard rule: there is
// no advisory tier, so any diagnostic must be resolved before a turn ends.
type Diagnostic struct {
	Path      string `json:"path"`
	LineStart uint32 `json:"line_start"`
	LineEnd   uint32 `json:"line_end"`
	Column    uint32 `json:"column"`
	Rule      string `json:"rule"`
	Message   string `json:"message"`
	// Gate is the enforcement class. It is not serialized: the rule name
	// already identifies the gate, and the JSON report shape stays stable for
	// the tool output the model reads.
	Gate Gate `json:"-"`
}

func (diagnostic Diagnostic) Format() string {
	return fmt.Sprintf(
		"%s:%d:%d: %s: %s",
		diagnostic.Path,
		diagnostic.LineStart,
		diagnostic.Column,
		diagnostic.Rule,
		diagnostic.Message,
	)
}

type Options struct {
	WorkDir           string
	AdditionsMax      uint32
	LineLengthMax     uint32
	FunctionLengthMax uint32
	TimeoutMsMax      uint32
	// Adapters are the language checks to run beside the heuristic rules.
	// Options carries them rather than Verify taking a second argument so
	// every existing call site (CLI, tools, engine) gets the default set by
	// only filling in DefaultOptions.
	Adapters []Adapter
	// DisabledRules names heuristic rules a project switched off. The budget
	// rule is not among them: it is the workflow boundary, not a style
	// preference, and a project that cannot fit its blocks in a reviewable size
	// is not a project that may opt out.
	DisabledRules map[string]bool
}

func DefaultOptions(work_dir string) Options {
	return Options{
		WorkDir:           work_dir,
		AdditionsMax:      addition_count_default,
		LineLengthMax:     line_length_default,
		FunctionLengthMax: func_length_default,
		TimeoutMsMax:      timeout_ms_default,
		Adapters:          defaultAdapters(),
		DisabledRules:     configuredVerify().rules,
	}
}

type Report struct {
	AddedNonBlankLines uint32 `json:"added_non_blank_lines"`
	// AddedLinesMax is the budget AddedNonBlankLines was measured against, so
	// surfaces that display a handoff can show "412 of 300" without reaching
	// into config. Zero means unknown.
	AddedLinesMax uint32       `json:"added_lines_max,omitempty"`
	Diagnostics   []Diagnostic `json:"diagnostics"`
	// Advisory carries budget guidance (e.g. approaching the added-line limit).
	// It is guidance, not a rule: it is never a Diagnostic and never fails a
	// call.
	Advisory string `json:"advisory,omitempty"`
	// Skipped names the language checks that did not run (missing binary,
	// timeout, unparseable output). A skipped check means the report is
	// incomplete, never that it is clean.
	Skipped []string `json:"skipped,omitempty"`
}

// FormatText renders the report as plain text for chat transcripts, tool
// output, and the `hex verify` CLI.
func (report Report) FormatText() string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "verify: %d added non-blank lines\n", report.AddedNonBlankLines)
	if report.Advisory != "" {
		fmt.Fprintf(&builder, "verify: %s\n", report.Advisory)
	}
	for _, note := range report.Skipped {
		fmt.Fprintf(&builder, "verify: %s\n", note)
	}
	if len(report.Diagnostics) == 0 {
		builder.WriteString("verify: clean, no diagnostics")
		return builder.String()
	}
	fmt.Fprintf(&builder, "verify: %d diagnostics\n", len(report.Diagnostics))
	if report.HandoffOnly() {
		builder.WriteString("verify: block over budget; hand off with next steps\n")
	}
	builder.WriteString(FormatDiagnostics(report.Diagnostics))
	return builder.String()
}

// FormatDiagnostics renders diagnostics as one "- path:line:col: rule: message"
// line each, used by both report and per-edit feedback.
func FormatDiagnostics(diagnostics []Diagnostic) string {
	var builder strings.Builder
	for _, diagnostic := range diagnostics {
		builder.WriteString("- ")
		builder.WriteString(diagnostic.Format())
		builder.WriteString("\n")
	}
	return strings.TrimRight(builder.String(), "\n")
}

// HasDiagnostics reports whether any rule was violated that the model is
// expected to fix. An advisory-gate finding (the project's own test suite) is
// reported but is not one of them: retrying a suite the model may not be able
// to fix traps the turn in a loop.
func (report Report) HasDiagnostics() bool {
	return len(report.BlockingDiagnostics()) > 0
}

// BlockingDiagnostics are the findings that gate a retry: everything except the
// advisory-gate ones.
func (report Report) BlockingDiagnostics() []Diagnostic {
	var blocking []Diagnostic
	for _, diagnostic := range report.Diagnostics {
		if gateOf(diagnostic) == GateTest {
			continue
		}
		blocking = append(blocking, diagnostic)
	}
	return blocking
}

// AdvisoryDiagnostics are the findings reported but not enforced: the project's
// own test suite, whose failure is the user's to judge rather than the model's
// to chase.
func (report Report) AdvisoryDiagnostics() []Diagnostic {
	var advisory []Diagnostic
	for _, diagnostic := range report.Diagnostics {
		if gateOf(diagnostic) == GateTest {
			advisory = append(advisory, diagnostic)
		}
	}
	return advisory
}

// HandoffOnly reports whether the added-line budget is the only violation left.
// That diagnostic is a workflow boundary rather than a defect: the block is
// done and the agent must hand it back, so retrying cannot resolve it and only
// invites the agent to cram or revert.
func (report Report) HandoffOnly() bool {
	if len(report.Diagnostics) == 0 {
		return false
	}
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Rule != RuleDiffAdditionsMax {
			return false
		}
		if gateOf(diagnostic) != GateDiffGate {
			return false
		}
	}
	return true
}

// gateOf reports the diagnostic's enforcement class, falling back to the rule
// name so callers that construct a Diagnostic by hand still classify correctly.
func gateOf(diagnostic Diagnostic) Gate {
	if diagnostic.Gate != "" {
		return diagnostic.Gate
	}
	if diagnostic.Rule == RuleDiffAdditionsMax {
		return GateDiffGate
	}
	return GateLint
}
