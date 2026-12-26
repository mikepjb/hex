package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"hex/internal/engine"
	"hex/internal/sandbox"
)

type cappedBuffer struct {
	mu        sync.Mutex
	buf       []byte
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	space := b.limit - len(b.buf)
	if space > 0 {
		keep := min(len(p), space)
		b.buf = append(b.buf, p[:keep]...)
		if keep < len(p) {
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func (b *cappedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func bashFailureDetail(wait_err error, context_err error, timeout_ms uint32) string {
	switch {
	case errors.Is(context_err, context.DeadlineExceeded):
		return fmt.Sprintf("timed out after %dms", timeout_ms)
	case errors.Is(context_err, context.Canceled):
		return "cancelled"
	case errors.Is(wait_err, exec.ErrWaitDelay):
		return "command exited but a background process kept output open"
	default:
		return wait_err.Error()
	}
}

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
	output_buf := &cappedBuffer{limit: int(bash_output_max)}
	cmd.Stdout = output_buf
	cmd.Stderr = output_buf

	summary := "bash " + strings.TrimSpace(args.Command)
	if err := cmd.Start(); err != nil {
		return toolError("bash", err)
	}
	wait_err := cmd.Wait()

	output := strings.TrimRight(output_buf.String(), "\n")
	if output_buf.Truncated() {
		output += "\n[output truncated]"
	}
	if wait_err != nil {
		return engine.ToolExecution{
			Output: fmt.Sprintf("%s\nexit error: %s", output,
				bashFailureDetail(wait_err, run_ctx.Err(), timeout_ms)),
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
