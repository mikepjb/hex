package verify

import (
	"fmt"
	"strings"
)

const (
	// RuleDiffAdditionsMax is the added-line budget rule. The engine treats it
	// specially: alone it means "hand off", not "keep trying".
	RuleDiffAdditionsMax string = "diff-additions-max"

	addition_count_default uint32 = 300
	// advisory_band_divisor puts the "approaching the block budget" nudge in
	// the last 1/5 of the added-line budget (240 of 300).
	advisory_band_divisor uint32 = 5
	line_length_default   uint32 = 100
	func_length_default   uint32 = 70
	timeout_ms_default    uint32 = 10_000
	file_bytes_max        uint64 = 2 * 1024 * 1024
	diff_bytes_max        uint64 = 16 * 1024 * 1024
	tab_width_columns     uint32 = 4
)

type LineRange struct {
	Start uint32 `json:"start"`
	End   uint32 `json:"end"`
}

// Diagnostic is a single rule violation. Every rule is a hard rule: there is
// no advisory tier, so any diagnostic must be resolved before a turn ends.
type Diagnostic struct {
	Path      string `json:"path"`
	LineStart uint32 `json:"line_start"`
	LineEnd   uint32 `json:"line_end"`
	Column    uint32 `json:"column"`
	Rule      string `json:"rule"`
	Message   string `json:"message"`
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
}

func DefaultOptions(work_dir string) Options {
	return Options{
		WorkDir:           work_dir,
		AdditionsMax:      addition_count_default,
		LineLengthMax:     line_length_default,
		FunctionLengthMax: func_length_default,
		TimeoutMsMax:      timeout_ms_default,
	}
}

type Report struct {
	AddedNonBlankLines uint32       `json:"added_non_blank_lines"`
	Diagnostics        []Diagnostic `json:"diagnostics"`
	// HandoffDocLines counts added lines in working-notes docs (HANDOFF.md and
	// friends). They are reported so the author can see them, but they are not
	// charged to the change-block budget and never scanned for code rules.
	HandoffDocLines uint32 `json:"handoff_doc_lines,omitempty"`
	// Advisory carries budget guidance (e.g. approaching the added-line limit).
	// It is guidance, not a rule: it is never a Diagnostic and never fails a
	// call.
	Advisory string `json:"advisory,omitempty"`
}

// FormatText renders the report as plain text for chat transcripts, tool
// output, and the `hex verify` CLI.
func (report Report) FormatText() string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "verify: %d added non-blank lines\n", report.AddedNonBlankLines)
	if report.HandoffDocLines > 0 {
		fmt.Fprintf(&builder, "verify: %d handoff-doc lines (not counted)\n",
			report.HandoffDocLines)
	}
	if report.Advisory != "" {
		fmt.Fprintf(&builder, "verify: %s\n", report.Advisory)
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

// HasDiagnostics reports whether any rule was violated. Since rules are hard
// rules, that is the signal to feed diagnostics back and retry.
func (report Report) HasDiagnostics() bool {
	return len(report.Diagnostics) > 0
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
	}
	return true
}
