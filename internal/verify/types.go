package verify

import "fmt"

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
	Start uint32
	End   uint32
}

type Diagnostic struct {
	Path      string
	LineStart uint32
	LineEnd   uint32
	Column    uint32
	Severity  Severity
	Rule      string
	Message   string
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
	AddedNonBlankLines uint32
	Diagnostics        []Diagnostic
}

func (report Report) HasErrors() bool {
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Severity == SeverityError {
			return true
		}
	}
	return false
}
