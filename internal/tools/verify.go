package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/verify"
)

// VerifyFunc runs Hex's diff-scoped verifier for a workspace directory. It is
// injected so tools stay independent of verifier configuration.
type VerifyFunc func(ctx context.Context, work_dir string) (verify.Report, error)

func verifyToolSpec() provider.ToolSpec {
	return provider.ToolSpec{
		Name: "verify",
		Description: "Run Hex's diff-scoped verification checks now and return any " +
			"diagnostics (added-line budget, line/function length, loop invariants).",
		Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
	}
}

func (reg *Registry) execVerify(ctx context.Context) engine.ToolExecution {
	report, err := reg.runVerifier(ctx, reg.policy.WorkDir)
	if err != nil {
		return toolError("verify", err)
	}
	summary := fmt.Sprintf("verify (%d diagnostics, %d added lines)",
		len(report.Diagnostics), report.AddedNonBlankLines)
	if len(report.Diagnostics) == 0 {
		summary = fmt.Sprintf("verify (clean, %d added lines)", report.AddedNonBlankLines)
	}
	if report.Advisory != "" {
		summary += ", approaching the block budget"
	}
	return engine.ToolExecution{
		Output:  report.FormatText(),
		Summary: summary,
		IsError: report.HasDiagnostics(),
	}
}
