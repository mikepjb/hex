package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hex/internal/provider"
)

func TestBashTimeoutKillsProcessGroup(t *testing.T) {
	work_dir := t.TempDir()
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}

	res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "bash",
		Arguments: `{"command":"(sleep 1; touch leaked.txt) | cat","timeout_ms":100}`,
	})
	if !res.IsError || !strings.Contains(res.Output, "timed out") {
		t.Fatalf("expected timeout error, got %+v", res)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(work_dir, "leaked.txt")); err == nil {
		t.Fatal("timed-out pipeline child kept running")
	}
}

func TestBashDrainsLargeOutput(t *testing.T) {
	work_dir := t.TempDir()
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	res := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "bash",
		Arguments: `{"command":"seq 1 100000","timeout_ms":2000}`,
	})
	if res.IsError {
		t.Fatalf("large output should not time out: %+v", res)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("large output stalled for %s", time.Since(started))
	}
	var expected strings.Builder
	for i := 1; i <= 100000; i++ {
		fmt.Fprintln(&expected, i)
	}
	full := expected.String()
	half := int(bash_output_max) / 2
	marker := fmt.Sprintf("\n[output truncated: %d bytes omitted]\n", len(full)-int(bash_output_max))
	if res.Output != full[:half]+marker+full[len(full)-half:] {
		t.Fatalf("did not retain exact head and tail; got %d bytes", len(res.Output))
	}
}

func TestBashCancelKillsProcessGroup(t *testing.T) {
	work_dir := t.TempDir()
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	res := reg.Execute(ctx, provider.ToolCall{
		Name:      "bash",
		Arguments: `{"command":"(sleep 1; touch cancelled.txt) | cat","timeout_ms":5000}`,
	})
	if !res.IsError || !strings.Contains(res.Output, "cancelled") {
		t.Fatalf("expected cancellation error, got %+v", res)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(work_dir, "cancelled.txt")); err == nil {
		t.Fatal("cancelled pipeline child kept running")
	}
}

func TestCappedBufferRetainsFullOutputAtLimit(t *testing.T) {
	input := strings.Repeat("a", 64<<10) + strings.Repeat("b", int(bash_output_max)-(64<<10)-1) + "\n"
	buf := &cappedBuffer{limit: int(bash_output_max)}
	for start := 0; start < len(input); start += 4093 {
		_, _ = buf.Write([]byte(input[start:min(start+4093, len(input))]))
	}
	if got := buf.String(); got != input {
		t.Fatalf("want exact output at limit, got %d bytes", len(got))
	}
}
