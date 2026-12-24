package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"hex/internal/engine"
	"hex/internal/sandbox"
)

func (reg *Registry) execBash(ctx context.Context, raw_args string) engine.ToolExecution {
	var args struct {
		Command   string `json:"command"`
		TimeoutMs uint32 `json:"timeout_ms"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("bash", err)
	}
	if err := sandbox.CheckBashCommand(args.Command); err != nil {
		return toolError("bash", err)
	}

	timeout_ms := args.TimeoutMs
	if timeout_ms == 0 {
		timeout_ms = bash_timeout_ms_def
	}
	if timeout_ms > bash_timeout_ms_max {
		timeout_ms = bash_timeout_ms_max
	}

	run_ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout_ms)*time.Millisecond)
	defer cancel()

	cmd := sandbox.WrapCommand(run_ctx, reg.hex_exe, reg.policy, args.Command)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return toolError("bash", err)
	}
	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		return toolError("bash", err)
	}
	output_bytes, _ := io.ReadAll(io.LimitReader(stdout, bash_output_max+1))
	wait_err := cmd.Wait()

	truncated := false
	if int64(len(output_bytes)) > bash_output_max {
		output_bytes = output_bytes[:bash_output_max]
		truncated = true
	}
	output := strings.TrimRight(string(output_bytes), "\n")
	if truncated {
		output += "\n[output truncated]"
	}

	summary := "bash " + strings.TrimSpace(args.Command)
	if wait_err != nil {
		return engine.ToolExecution{
			Output:  fmt.Sprintf("%s\nexit error: %v", output, wait_err),
			Summary: summary,
			Mutated: true,
			IsError: true,
		}
	}
	return engine.ToolExecution{
		Output:  output,
		Summary: summary,
		Mutated: true,
	}
}
