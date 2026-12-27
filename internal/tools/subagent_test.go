package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/verify"
)

// subFake reads info.txt and reports, spending real prompt tokens so the
// parent can show usage both rolled up and on the delegated block.
func subFake() *provider.FakeClient {
	return &provider.FakeClient{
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
}

func parentFake() *provider.FakeClient {
	return &provider.FakeClient{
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
}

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
	sub_fake := subFake()
	reg.SetSubagentRunner(func(ctx context.Context, req SubagentRequest) (SubagentResult, error) {
		return RunSubagent(ctx, reg, sub_fake, "openai", "luna", "sub prompt", work_dir, req)
	})
	eng := engine.New(engine.Options{
		ProfileName: "work", ProviderName: "google", ModelName: "gemini-neon",
		WorkDir: work_dir, Client: parentFake(), Tools: reg,
	})
	reg.SetTodoCallback(eng.SetTodos)
	reg.SetSubagentCallbacks(
		eng.StartSubagent, eng.AppendSubagentChild, eng.SetSubagentUsage)

	if err := eng.SendPrompt(context.Background(), "inspect info.txt"); err != nil {
		t.Fatalf("parent SendPrompt failed: %v", err)
	}
	snap := eng.Snapshot()
	if snap.Session.Usage.TotalInputTokens != 500 || snap.Session.Usage.CostUSD != 0.005 {
		t.Fatalf("expected subagent usage rolled up, got %+v", snap.Session.Usage)
	}
	var subagent_entry *engine.Entry
	for idx := range snap.Session.Entries {
		if snap.Session.Entries[idx].Kind == engine.EntrySubagent {
			subagent_entry = &snap.Session.Entries[idx]
			break
		}
	}
	if subagent_entry == nil {
		t.Fatal("expected EntrySubagent in parent session")
	}
	if subagent_entry.Label != "inspect" || subagent_entry.Access != "read" ||
		subagent_entry.Task != "read info.txt" {
		t.Fatalf("unexpected subagent metadata: %+v", subagent_entry)
	}
	if len(subagent_entry.Children) != 1 || subagent_entry.Children[0].Summary != "read info.txt" {
		t.Fatalf("expected nested read child entry, got %+v", subagent_entry.Children)
	}
	// The child engine's context usage is mirrored on the parent's entry so the
	// block title can show it.
	if subagent_entry.ContextTokens == 0 {
		t.Fatalf("expected subagent context usage on the entry, got %+v", subagent_entry)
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
	read_specs := map[string]bool{}
	for _, spec := range read_sub.Specs() {
		read_specs[spec.Name] = true
	}
	if read_specs["verify"] {
		t.Fatal("read subagent should not expose verify: it cannot spend the budget")
	}
	write_sub := NewSubagentExecutor(reg, "write")
	if !write_sub.allow["verify"] {
		t.Fatal("write subagent should be able to run verify")
	}
	blocked := read_sub.Execute(context.Background(), provider.ToolCall{
		Name:      "write",
		Arguments: `{"path":"x.txt","content":"no"}`,
	})
	if !blocked.IsError || !strings.Contains(blocked.Output, "not permitted") {
		t.Fatalf("expected write blocked in read subagent: %+v", blocked)
	}
}

func TestSubagentInheritsAgentLimits(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	// The orchestrator's configured budgets are the whole limit set: a delegated
	// subagent gets the same rounds and context allowance, not a smaller default.
	limits := engine.Limits{ToolRoundsMax: 200, ContextTokensMax: 90_000}
	reg.SetAgentLimits(limits)
	var seen engine.Limits
	reg.SetSubagentRunner(func(_ context.Context, req SubagentRequest) (SubagentResult, error) {
		seen = req.Limits
		return SubagentResult{Report: "ok"}, nil
	})
	result := reg.Execute(context.Background(), provider.ToolCall{
		Name:      "delegate_subagent",
		Arguments: `{"label":"scan","task":"look around","access":"read"}`,
	})
	if result.IsError {
		t.Fatalf("delegate_subagent failed: %s", result.Output)
	}
	if seen != limits {
		t.Fatalf("subagent limits %+v; want the orchestrator's %+v", seen, limits)
	}
}

func TestSubagentLimitsIgnoreArguments(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	configured := engine.Limits{ToolRoundsMax: 100, ContextTokensMax: 50_000}
	reg.SetAgentLimits(configured)
	var seen engine.Limits
	reg.SetSubagentRunner(func(_ context.Context, req SubagentRequest) (SubagentResult, error) {
		seen = req.Limits
		return SubagentResult{Report: "ok"}, nil
	})
	// A model must not be able to raise its own budget through the arguments.
	result := reg.Execute(context.Background(), provider.ToolCall{
		Name: "delegate_subagent",
		Arguments: `{"label":"scan","task":"look around","access":"read",` +
			`"tool_rounds_max":9999,"limits":{"ToolRoundsMax":9999}}`,
	})
	if result.IsError {
		t.Fatalf("delegate_subagent failed: %s", result.Output)
	}
	if seen != configured {
		t.Fatalf("subagent limits %+v; want configured %+v", seen, configured)
	}
}

func TestVerifyRunsAreSerialised(t *testing.T) {
	reg, err := NewRegistry(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	active := make(chan struct{}, 8)
	overlap := make(chan struct{}, 8)
	reg.SetVerifier(func(_ context.Context, _ string) (verify.Report, error) {
		active <- struct{}{}
		if len(active) > 1 {
			overlap <- struct{}{}
		}
		time.Sleep(20 * time.Millisecond)
		<-active
		return verify.Report{AddedNonBlankLines: 3}, nil
	})

	var wg sync.WaitGroup
	for idx := 0; idx < 4; idx++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result := reg.Execute(context.Background(), provider.ToolCall{Name: "verify"})
			if result.IsError {
				t.Errorf("unexpected verify error: %s", result.Output)
			}
		}()
	}
	wg.Wait()
	if len(overlap) > 0 {
		t.Fatalf("verify runs overlapped (%d concurrent)", len(overlap)+1)
	}
}
