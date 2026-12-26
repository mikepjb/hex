package tools

import (
	"context"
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
		Arguments: `{"command":"seq 1 20000","timeout_ms":2000}`,
	})
	if res.IsError {
		t.Fatalf("large output should not time out: %+v", res)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("large output stalled for %s", time.Since(started))
	}
	if !strings.HasPrefix(res.Output, "1\n2\n3\n") ||
		!strings.Contains(res.Output, "[output truncated]") {
		t.Fatalf("unexpected truncated output prefix: %q", res.Output[:min(len(res.Output), 120)])
	}
	if int64(len(res.Output)) > bash_output_max+int64(len("\n[output truncated]")) {
		t.Fatalf("output exceeded cap: %d bytes", len(res.Output))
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
