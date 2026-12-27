package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

// TestCappedBufferPreviewKeepsTailOnly: the live echo holds only the newest
// bytes so a long-running command cannot grow the snapshot the TUI copies, and
// it never hands out a half-written rune.
func TestCappedBufferPreviewKeepsTailOnly(t *testing.T) {
	var previews []string
	buf := &cappedBuffer{limit: int(bash_output_max), preview_limit: 16}
	buf.on_output = func(preview string) { previews = append(previews, preview) }
	_, _ = buf.Write([]byte(strings.Repeat("a", 32<<10)))
	// The echo is throttled, so clear the sample clock to see the next write.
	buf.mu.Lock()
	buf.preview_sent = time.Time{}
	buf.mu.Unlock()
	_, _ = buf.Write([]byte("🦀"))

	if len(previews) < 2 {
		t.Fatalf("expected first and last write echoed, got %d previews", len(previews))
	}
	for _, preview := range previews {
		if len(preview) > 16 || !utf8.ValidString(preview) {
			t.Fatalf("preview %q broke the tail cap or rune boundary", preview)
		}
	}
	if got := previews[0]; got != strings.Repeat("a", 16) {
		t.Fatalf("want the newest bytes echoed, got %q", got)
	}
	if got := buf.String(); !strings.Contains(got, "🦀") {
		t.Fatalf("finished result lost the streamed rune: %q", got)
	}
}

// TestCappedBufferPreviewIsSampled: a chatty command writes far faster than a
// transcript can redraw, so the echo is throttled instead of firing per write.
func TestCappedBufferPreviewIsSampled(t *testing.T) {
	calls := 0
	buf := &cappedBuffer{limit: int(bash_output_max), preview_limit: 64}
	buf.on_output = func(string) { calls++ }
	for range 5000 {
		_, _ = buf.Write([]byte("tick\n"))
	}
	if calls == 0 || calls > 2 {
		t.Fatalf("expected the burst sampled down to one echo, got %d", calls)
	}
}

// TestBashStreamsOutputToLiveEcho: the registry hands a running command's tail
// to the callback the engine registers, under the running call's id.
func TestBashStreamsOutputToLiveEcho(t *testing.T) {
	work_dir := t.TempDir()
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}
	var previews []string
	reg.SetToolOutput(func(call_id string, output string) {
		if call_id != "call_1" {
			t.Errorf("expected the running call id, got %q", call_id)
		}
		previews = append(previews, output)
	})

	res := reg.Execute(context.Background(), provider.ToolCall{
		ID:        "call_1",
		Name:      "bash",
		Arguments: `{"command":"echo hello","timeout_ms":5000}`,
	})
	if res.IsError || strings.TrimSpace(res.Output) != "hello" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(previews) == 0 || strings.TrimSpace(previews[len(previews)-1]) != "hello" {
		t.Fatalf("expected the live echo to carry the output, got %q", previews)
	}
}
