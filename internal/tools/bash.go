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
	limit     int
	head      []byte
	tail      []byte
	tail_next int
	total     int64
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.total += int64(n)
	head_limit := b.limit / 2
	tail_limit := b.limit - head_limit
	keep := min(n, head_limit-len(b.head))
	b.head = append(b.head, p[:keep]...)
	p = p[keep:]
	if len(p) >= tail_limit {
		b.tail = append(b.tail[:0], p[len(p)-tail_limit:]...)
		b.tail_next = 0
		return n, nil
	}
	keep = min(len(p), tail_limit-len(b.tail))
	b.tail = append(b.tail, p[:keep]...)
	p = p[keep:]
	if len(p) > 0 {
		first := copy(b.tail[b.tail_next:], p)
		copy(b.tail, p[first:])
		b.tail_next = (b.tail_next + len(p)) % tail_limit
	}
	return n, nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var output strings.Builder
	output.Grow(len(b.head) + len(b.tail))
	output.Write(b.head)
	if omitted := b.total - int64(len(b.head)+len(b.tail)); omitted > 0 {
		fmt.Fprintf(&output, "\n[output truncated: %d bytes omitted]\n", omitted)
	}
	output.Write(b.tail[b.tail_next:])
	output.Write(b.tail[:b.tail_next])
	return output.String()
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

	output := output_buf.String()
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
