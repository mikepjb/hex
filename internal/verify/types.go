package verify

import (
	"fmt"
	"strings"
)

type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

const (
	addition_count_default uint32 = 300
	line_length_default    uint32 = 100
	func_length_default    uint32 = 70
	timeout_ms_default     uint32 = 10_000
	file_bytes_max         uint64 = 2 * 1024 * 1024
	diff_bytes_max         uint64 = 16 * 1024 * 1024
	tab_width_columns      uint32 = 4
)

type LineRange struct {
	Start uint32 `json:"start"`
	End   uint32 `json:"end"`
}

type Diagnostic struct {
	Path      string   `json:"path"`
	LineStart uint32   `json:"line_start"`
	LineEnd   uint32   `json:"line_end"`
	Column    uint32   `json:"column"`
	Severity  Severity `json:"severity"`
	Rule      string   `json:"rule"`
	Message   string   `json:"message"`
}

func (diagnostic Diagnostic) Format() string {
	return fmt.Sprintf(
		"%s:%d:%d: [%s] %s: %s",
		diagnostic.Path,
		diagnostic.LineStart,
		diagnostic.Column,
		diagnostic.Severity,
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
}

// FormatText renders the report as plain text for chat transcripts, tool
// output, and the `hex verify` CLI.
func (report Report) FormatText() string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "verify: %d added non-blank lines\n", report.AddedNonBlankLines)
	if len(report.Diagnostics) == 0 {
		builder.WriteString("verify: clean, no diagnostics")
		return builder.String()
	}
	fmt.Fprintf(&builder, "verify: %d diagnostics\n", len(report.Diagnostics))
	for _, diagnostic := range report.Diagnostics {
		builder.WriteString("- ")
		builder.WriteString(diagnostic.Format())
		builder.WriteString("\n")
	}
	return strings.TrimRight(builder.String(), "\n")
}

func (report Report) HasErrors() bool {
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Severity == SeverityError {
			return true
		}
	}
	return false
}
