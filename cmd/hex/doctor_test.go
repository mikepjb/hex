package main

import (
	"encoding/json"
	"strings"
	"testing"

	"hex/internal/verify"
)

func TestVerifyExitCodeSeparatesFindingsFromGaps(t *testing.T) {
	cases := []struct {
		name   string
		report verify.Report
		want   int
	}{
		{
			name:   "clean",
			report: verify.Report{},
			want:   0,
		},
		{
			name: "findings win over an incomplete run",
			report: verify.Report{
				Diagnostics: []verify.Diagnostic{{Rule: "line-length-max"}},
				Skipped:     []string{"ruff not installed"},
			},
			want: 1,
		},
		{
			name: "skipped alone is incomplete, not clean",
			report: verify.Report{
				Skipped: []string{"ruff not installed"},
			},
			want: 2,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := verifyExitCode(test.report); got != test.want {
				t.Fatalf("exit code = %d, want %d", got, test.want)
			}
		})
	}
}

func TestVerifyExitCodeBudgetStillExitsOne(t *testing.T) {
	// The block budget is a diagnostic, so an over-budget block is a finding
	// rather than a gap: it must not read as "incomplete".
	report := verify.Report{
		Diagnostics: []verify.Diagnostic{{Rule: verify.RuleDiffAdditionsMax}},
	}
	if got := verifyExitCode(report); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
}

func TestDoctorJsonEncodesTheProbe(t *testing.T) {
	report := verify.Preflight(t.TempDir(), nil)
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("the probe must be JSON-encodable for scripts: %v", err)
	}
	text := string(encoded)
	for _, tool := range []string{"git", "rg"} {
		if !strings.Contains(text, `"`+tool+`"`) {
			t.Fatalf("expected the core tool %q in %s", tool, text)
		}
	}
	// Outside a repo with no adapters there is nothing missing but the tools
	// themselves, which the sandbox does have installed.
	if len(report.Missing()) > len(report.Items) {
		t.Fatalf("Missing cannot outgrow Items: %+v", report.Items)
	}
}
