package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hex/internal/engine"
	"hex/internal/provider"
)

func TestSubagentDelegationAndUsageRollup(t *testing.T) {
	work_dir := t.TempDir()
	info_path := filepath.Join(work_dir, "info.txt")
	if err := os.WriteFile(info_path, []byte("hello subagent"), 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err := NewRegistry(work_dir, "")
	if err != nil {
		t.Fatal(err)
	}

	sub_fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{
			{
				Events: []provider.Event{
					{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
						ID: "s1", Name: "read", Arguments: `{"path":"info.txt"}`,
					}},
					{Kind: provider.EventUsage, Usage: &provider.Usage{
						InputTokens: 500, OutputTokens: 100, TotalTokens: 600, CostUSD: 0.005,
					}},
				},
			},
			{
				Events: []provider.Event{
					{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
						ID: "s2", Name: "report", Arguments: `{"summary":"read hello subagent"}`,
					}},
				},
			},
			{Events: []provider.Event{{Kind: provider.EventTextDelta, Text: "done"}}},
		},
	}

	reg.SetSubagentRunner(func(ctx context.Context, req SubagentRequest) (SubagentResult, error) {
		return RunSubagent(ctx, reg, sub_fake, "openai", "luna", "sub prompt", work_dir, req)
	})

	parent_fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{
			{
				Events: []provider.Event{
					{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
						ID:        "p1",
						Name:      "delegate_subagent",
						Arguments: `{"label":"inspect","task":"read info.txt","access":"read"}`,
					}},
				},
			},
			{Events: []provider.Event{{Kind: provider.EventTextDelta, Text: "all set"}}},
		},
	}

	eng := engine.New(engine.Options{
		ProfileName: "work", ProviderName: "google", ModelName: "gemini-neon",
		WorkDir: work_dir, Client: parent_fake, Tools: reg,
	})
	reg.SetTodoCallback(eng.SetTodos)

	if err := eng.SendPrompt(context.Background(), "inspect info.txt"); err != nil {
		t.Fatalf("parent SendPrompt failed: %v", err)
	}
	snap := eng.Snapshot()
	if snap.Session.Usage.TotalInputTokens != 500 || snap.Session.Usage.CostUSD != 0.005 {
		t.Fatalf("expected subagent usage rolled up, got %+v", snap.Session.Usage)
	}
}

func TestSubagentReadOnlyAndNoRecursion(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	read_sub := NewSubagentExecutor(reg, "read")
	for _, spec := range read_sub.Specs() {
		if spec.Name == "write" || spec.Name == "delegate_subagent" {
			t.Fatalf("read subagent should not expose %q", spec.Name)
		}
	}
	blocked := read_sub.Execute(context.Background(), provider.ToolCall{
		Name:      "write",
		Arguments: `{"path":"x.txt","content":"no"}`,
	})
	if !blocked.IsError || !strings.Contains(blocked.Output, "not permitted") {
		t.Fatalf("expected write blocked in read subagent: %+v", blocked)
	}
}
