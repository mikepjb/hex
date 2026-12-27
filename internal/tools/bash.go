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
	"unicode/utf8"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/sandbox"
)

type cappedBuffer struct {
	mu        sync.Mutex
	limit     int
	head      []byte
	tail      []byte
	tail_next int
	total     int64
	// preview holds the last preview_limit bytes written, in order, so a live
	// echo can sample the streaming tail without assembling the head/tail view
	// the finished result needs.
	preview []byte
	// preview_limit bounds the retained tail; zero keeps no preview.
	preview_limit int
	// preview_sent is when the preview was last handed to on_output, so a
	// burst of writes cannot flood the engine with snapshot updates.
	preview_sent time.Time
	// on_output runs after each sampled write with the buffered preview, when
	// the tool is streaming its output to the transcript while it runs.
	on_output func(preview string)
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n := b.writeLocked(p)
	callback, preview := b.takePreviewLocked()
	b.mu.Unlock()
	if callback != nil {
		callback(preview)
	}
	return n, nil
}

// takePreviewLocked decides whether this write deserves a transcript update. A
// chatty command writes thousands of times a second and every update copies the
// engine snapshot into the TUI, so the streaming tail is sampled at most once
// per preview_interval. The first write always samples, so a tool row appears
// with its output as soon as the command says anything.
func (b *cappedBuffer) takePreviewLocked() (func(string), string) {
	if b.on_output == nil {
		return nil, ""
	}
	now := time.Now()
	if !b.preview_sent.IsZero() && now.Sub(b.preview_sent) < bash_preview_interval {
		return nil, ""
	}
	b.preview_sent = now
	return b.on_output, trimPartialRune(string(b.preview))
}

func (b *cappedBuffer) writeLocked(p []byte) int {
	n := len(p)
	b.total += int64(n)
	b.appendPreviewLocked(p)
	head_limit := b.limit / 2
	tail_limit := b.limit - head_limit
	keep := min(n, head_limit-len(b.head))
	b.head = append(b.head, p[:keep]...)
	p = p[keep:]
	if len(p) >= tail_limit {
		b.tail = append(b.tail[:0], p[len(p)-tail_limit:]...)
		b.tail_next = 0
		return n
	}
	keep = min(len(p), tail_limit-len(b.tail))
	b.tail = append(b.tail, p[:keep]...)
	p = p[keep:]
	if len(p) > 0 {
		first := copy(b.tail[b.tail_next:], p)
		copy(b.tail, p[first:])
		b.tail_next = (b.tail_next + len(p)) % tail_limit
	}
	return n
}

func (b *cappedBuffer) appendPreviewLocked(p []byte) {
	if b.preview_limit <= 0 {
		return
	}
	b.preview = append(b.preview, p...)
	if extra := len(b.preview) - b.preview_limit; extra > 0 {
		b.preview = append(b.preview[:0], b.preview[extra:]...)
	}
}

// trimPartialRune drops a trailing incomplete UTF-8 sequence from a byte slice
// cut at an arbitrary offset. The preview tail is sampled mid-write, so the
// last rune can be half-written; showing it would put a replacement glyph in
// the transcript until the next chunk arrives.
func trimPartialRune(text string) string {
	for back := 1; back <= utf8.UTFMax && back <= len(text); back++ {
		if utf8.RuneStart(text[len(text)-back]) {
			if utf8.FullRuneInString(text[len(text)-back:]) {
				return text
			}
			return text[:len(text)-back]
		}
	}
	return text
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

func (reg *Registry) execBash(ctx context.Context, call provider.ToolCall) engine.ToolExecution {
	var args struct {
		Command   string `json:"command"`
		TimeoutMs uint32 `json:"timeout_ms"`
	}
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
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
	reg.attachLiveOutput(output_buf, call.ID)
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
