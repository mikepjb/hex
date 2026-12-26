package tools

import (
	"context"
	"encoding/json"
	"errors"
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
	reg.mu.RLock()
	verifier := reg.verifier
	reg.mu.RUnlock()
	if verifier == nil {
		return toolError("verify", errors.New("verifier is not configured"))
	}
	report, err := verifier(ctx, reg.policy.WorkDir)
	if err != nil {
		return toolError("verify", err)
	}
	summary := fmt.Sprintf("verify (%d diagnostics, %d added lines)",
		len(report.Diagnostics), report.AddedNonBlankLines)
	if len(report.Diagnostics) == 0 {
		summary = fmt.Sprintf("verify (clean, %d added lines)", report.AddedNonBlankLines)
	}
	return engine.ToolExecution{
		Output:  report.FormatText(),
		Summary: summary,
		IsError: report.HasDiagnostics(),
	}
}
