package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	"hex/internal/provider"
	"hex/internal/verify"
)

func TestVerifyToolReportsDiagnosticsAndErrors(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}

	missing := reg.Execute(context.Background(), provider.ToolCall{Name: "verify"})
	if !missing.IsError || !strings.Contains(missing.Output, "verifier is not configured") {
		t.Fatalf("expected unconfigured verifier error, got %+v", missing)
	}

	want_report := verify.Report{
		AddedNonBlankLines: 12,
		Diagnostics: []verify.Diagnostic{{
			Path:      "main.go",
			LineStart: 3,
			Column:    101,
			Rule:      "line-length-max",
			Message:   "line is 120 columns (max 100)",
		}},
	}
	reg.SetVerifier(func(_ context.Context, work_dir string) (verify.Report, error) {
		if work_dir == "" {
			t.Fatal("verifier received empty work_dir")
		}
		return want_report, nil
	})
	if !hasSpec(reg.Specs(), "verify") {
		t.Fatal("expected verify tool spec once a verifier is configured")
	}

	res := reg.Execute(context.Background(), provider.ToolCall{Name: "verify"})
	if !res.IsError || !strings.Contains(res.Output, "line-length-max") ||
		!strings.Contains(res.Output, "12 added non-blank lines") {
		t.Fatalf("unexpected verify output: %+v", res)
	}
	if !strings.Contains(res.Summary, "1 diagnostics") {
		t.Fatalf("unexpected verify summary: %q", res.Summary)
	}

	reg.SetVerifier(func(_ context.Context, _ string) (verify.Report, error) {
		return verify.Report{AddedNonBlankLines: 4}, nil
	})
	clean := reg.Execute(context.Background(), provider.ToolCall{Name: "verify"})
	if clean.IsError || !strings.Contains(clean.Output, "clean") {
		t.Fatalf("expected clean verify result, got %+v", clean)
	}

	reg.SetVerifier(func(_ context.Context, _ string) (verify.Report, error) {
		return verify.Report{
			AddedNonBlankLines: 250,
			Advisory:           "approaching the block budget (250/300)",
		}, nil
	})
	near := reg.Execute(context.Background(), provider.ToolCall{Name: "verify"})
	if near.IsError || !strings.Contains(near.Output, "approaching") {
		t.Fatalf("expected advisory surfaced without error, got %+v", near)
	}
	if !strings.Contains(near.Summary, "approaching the block budget") {
		t.Fatalf("expected advisory in summary, got %q", near.Summary)
	}

	reg.SetVerifier(func(_ context.Context, _ string) (verify.Report, error) {
		return verify.Report{}, errors.New("git diff failed")
	})
	failed := reg.Execute(context.Background(), provider.ToolCall{Name: "verify"})
	if !failed.IsError || !strings.Contains(failed.Output, "git diff failed") {
		t.Fatalf("expected verifier error surfaced, got %+v", failed)
	}
}

func hasSpec(specs []provider.ToolSpec, name string) bool {
	for _, spec := range specs {
		if spec.Name == name {
			return true
		}
	}
	return false
}

func TestWriteAndEditReportInlineRuleViolations(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}

	long_line := strings.Repeat("x", 120)
	write_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "write",
		Arguments: `{"path":"long.go","content":"package demo\nvar x = ` + long_line + `\n"}`,
	})
	if !write_res.IsError || !write_res.Mutated {
		t.Fatalf("expected violation flagged on write, got %+v", write_res)
	}
	if !strings.Contains(write_res.Output, "line-length-max") ||
		!strings.Contains(write_res.Output, "long.go:2") {
		t.Fatalf("expected line-length-max diagnostic in output, got %q", write_res.Output)
	}
	if !strings.Contains(write_res.Summary, "1 diagnostics") {
		t.Fatalf("expected diagnostic count in summary, got %q", write_res.Summary)
	}

	untouched := reg.Execute(context.Background(), provider.ToolCall{
		Name: "edit",
		Arguments: `{"path":"long.go","old_string":"package demo",` +
			`"new_string":"package renamed"}`,
	})
	if untouched.IsError || !untouched.Mutated {
		t.Fatalf("unrelated edit should not report the existing violation: %+v", untouched)
	}

	disjoint := reg.Execute(context.Background(), provider.ToolCall{
		Name: "write",
		Arguments: `{"path":"long.go","content":"package demo\nvar x = ` +
			long_line + `\nvar y = 1\n"}`,
	})
	if disjoint.IsError || !disjoint.Mutated || strings.Count(disjoint.Diff, "@@ -") != 2 {
		t.Fatalf("disjoint changes should not flag the line between them: %+v", disjoint)
	}

	clean_res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "write",
		Arguments: `{"path":"clean.go","content":"package demo\n\nvar x = 1\n"}`,
	})
	if clean_res.IsError || strings.Contains(clean_res.Output, "rule violations") {
		t.Fatalf("expected clean write, got %+v", clean_res)
	}

	edit_res := reg.Execute(context.Background(), provider.ToolCall{
		Name: "edit",
		Arguments: `{"path":"clean.go","old_string":"var x = 1",` +
			`"new_string":"var x = 1\n\n\nvar y = 2"}`,
	})
	if !edit_res.IsError {
		t.Fatalf("expected blank-line-hygiene flagged on edit, got %+v", edit_res)
	}
	if !strings.Contains(edit_res.Output, "blank-line-hygiene") {
		t.Fatalf("expected blank-line-hygiene diagnostic, got %q", edit_res.Output)
	}

	fixed := reg.Execute(context.Background(), provider.ToolCall{
		Name: "edit",
		Arguments: `{"path":"clean.go","old_string":"var x = 1\n\n\nvar y = 2",` +
			`"new_string":"var x = 1\n\nvar y = 2"}`,
	})
	if fixed.IsError {
		t.Fatalf("expected violation cleared after fix, got %+v", fixed)
	}
}
