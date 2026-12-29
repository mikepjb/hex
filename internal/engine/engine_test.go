package engine

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"hex/internal/provider"
	"hex/internal/verify"
)

func TestLimitsDefaultsAndConfiguredBounds(t *testing.T) {
	// An engine built with no budgets still runs bounded, and the reported
	// limits are the ones the subagent inheritance copies from.
	unbounded := New(Options{})
	if got := unbounded.Limits(); got.ToolRoundsMax != tool_rounds_default ||
		got.ContextTokensMax != context_tokens_max {
		t.Fatalf("unexpected default limits: %+v", got)
	}
	configured := New(Options{ToolRoundsMax: 200, ContextTokensMax: 90_000})
	if got := configured.Limits(); got.ToolRoundsMax != 200 ||
		got.ContextTokensMax != 90_000 {
		t.Fatalf("unexpected configured limits: %+v", got)
	}
	// The context ceiling is a hard cap, so a larger configured value is clamped
	// rather than trusted.
	over := New(Options{ContextTokensMax: context_tokens_max + 1})
	if got := over.Limits(); got.ContextTokensMax != context_tokens_max {
		t.Fatalf("expected clamp to %d, got %d", context_tokens_max, got.ContextTokensMax)
	}
}

func TestSessionContextCeilingStopsBeforeProviderRequest(t *testing.T) {
	client := &provider.FakeClient{}
	// The ceiling clamps a configured budget, so asking for more than the cap
	// still stops at the cap instead of letting the turn run unbounded.
	eng := New(Options{Client: client, ContextTokensMax: context_tokens_max + 1})
	eng.session.Entries = []Entry{
		{Kind: EntryUser, Content: strings.Repeat("abcd", 2*int(context_tokens_max))},
	}
	_, err := eng.streamOneRound(context.Background())
	if err == nil || !strings.Contains(err.Error(), "limit 256000") ||
		len(client.Requests) != 0 {
		t.Fatalf(
			"got error %v and %d requests; want context limit error and no requests",
			err, len(client.Requests),
		)
	}
}

func TestContextCompactionKeepsActiveToolRoundAcrossResume(t *testing.T) {
	store := NewSessionStore(t.TempDir())
	client := &provider.FakeClient{Turns: []provider.FakeTurn{
		{Events: []provider.Event{{Kind: provider.EventTextDelta, Text: "Keep the API stable."}}},
		{}, {},
	}}
	options := Options{Client: client, Store: store, ContextTokensMax: 500}
	eng := New(options)
	eng.system_prompt = "system"
	eng.session.Entries = []Entry{
		{Kind: EntryUser, Content: "Keep the API stable. " + strings.Repeat("old ", 325)},
		{Kind: EntryUser, Content: "current prompt"},
		{Kind: EntryAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read"}}},
		{Kind: EntryTool, ToolCallID: "c1", Content: strings.Repeat("tool result ", 30)},
	}
	eng.session.Usage.AnchorEntries = 3
	eng.session.Usage.AnchorTokens = 500
	eng.session.Usage.ContextTokens = 500

	if _, err := eng.streamOneRound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(eng.session.Entries) != 4 || eng.session.Usage.ContextTokens >= 500 {
		t.Fatal("expected intact transcript and a reset context count")
	}
	eng.persistSession()
	resumed := New(options)
	if _, err := resumed.cmdLoadSession(eng.session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := resumed.streamOneRound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(client.Requests) != 3 || len(client.Requests[0].Tools) != 0 {
		t.Fatal("expected one tool-free checkpoint request and two normal requests")
	}
	for _, request := range client.Requests[1:] {
		messages := request.Messages
		if len(messages) != 4 || !strings.Contains(messages[0].Content, "Keep the API stable.") ||
			messages[1].Content != "current prompt" || len(messages[2].ToolCalls) != 1 ||
			messages[2].ToolCalls[0].ID != "c1" || messages[3].ToolCallID != "c1" ||
			messages[3].Content != strings.Repeat("tool result ", 30) {
			t.Fatalf("unexpected replay: %+v", messages)
		}
	}
}

func TestContextCompactionRejectsOversizedActiveTurn(t *testing.T) {
	client := &provider.FakeClient{}
	eng := New(Options{Client: client, ContextTokensMax: 100})
	eng.session.Entries = []Entry{
		{Kind: EntryUser, Content: "old prompt"},
		{Kind: EntryUser, Content: "current prompt"},
		{Kind: EntryAssistant, ToolCalls: []provider.ToolCall{{ID: "c1", Name: "read"}}},
		{Kind: EntryTool, ToolCallID: "c1", Content: strings.Repeat("data", 100)},
	}
	_, err := eng.streamOneRound(context.Background())
	if err == nil || !strings.Contains(err.Error(), "session context limit reached") {
		t.Fatalf("expected a context limit error, got %v", err)
	}
	if len(client.Requests) != 0 || eng.session.ReplayStart != 0 || len(eng.session.Entries) != 4 {
		t.Fatal("failed compaction must not send a partial turn or change the transcript")
	}
}

func TestSessionCacheUsageAndRequestAffinity(t *testing.T) {
	read, miss := uint64(0), uint64(5)
	turns := []provider.FakeTurn{{}, {}}
	client := &provider.FakeClient{Turns: turns}
	eng := New(Options{Client: client})
	eng.recordUsageLocked(provider.Usage{
		InputTokens: 5, TotalTokens: 5,
		CacheReadTokens: &read, CacheMissTokens: &miss,
	})
	eng.recordUsageLocked(provider.Usage{InputTokens: 7, TotalTokens: 7})
	usage := eng.session.Usage
	if usage.CacheUsageRounds != 1 || usage.CacheReadTokens != 0 || usage.CacheMissTokens != 5 {
		t.Fatalf("unexpected cache usage: %+v", usage)
	}
	for range 2 {
		if _, err := eng.streamOneRound(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, request := range client.Requests {
		if request.SessionID != eng.session.ID || request.SessionID == "" {
			t.Fatalf("unexpected request session ID: %q", request.SessionID)
		}
	}
}

func TestEngineReplaysCompleteLongToolOutput(t *testing.T) {
	output := strings.Repeat("head", 2500) + "middle" + strings.Repeat("tail", 2500)
	client := newFakeEditTurns()
	store := NewSessionStore(t.TempDir())
	eng := New(Options{Client: client, Store: store, Tools: &stubToolExecutor{output: output}})
	if err := eng.SendPrompt(context.Background(), "edit a.go"); err != nil {
		t.Fatal(err)
	}
	for _, message := range client.Requests[1].Messages {
		if message.ToolCallID == "c1" && message.Content == output {
			return
		}
	}
	t.Fatal("next provider request did not replay the complete tool output")
}

type stubToolExecutor struct {
	calls  []provider.ToolCall
	output string
}

func (stub *stubToolExecutor) Specs() []provider.ToolSpec {
	return []provider.ToolSpec{{Name: "edit", Description: "edit file"}}
}

func (stub *stubToolExecutor) Execute(_ context.Context, call provider.ToolCall) ToolExecution {
	stub.calls = append(stub.calls, call)
	output := stub.output
	if output == "" {
		output = "edited a.go"
	}
	return ToolExecution{
		Output:  output,
		Summary: "edit a.go",
		Diff:    "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new",
		Mutated: true,
	}
}

func newFakeEditTurns() *provider.FakeClient {
	return &provider.FakeClient{
		Turns: []provider.FakeTurn{
			{
				Events: []provider.Event{
					{Kind: provider.EventThinkingDelta, Text: "editing file"},
					{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
						ID: "c1", Name: "edit", Arguments: `{"path":"a.go"}`,
					}},
					{Kind: provider.EventUsage, Usage: &provider.Usage{
						InputTokens: 100, OutputTokens: 50, TotalTokens: 150, CostUSD: 0.01,
					}},
				},
			},
			{
				Events: []provider.Event{
					{Kind: provider.EventTextDelta, Text: "made edit"},
					{Kind: provider.EventUsage, Usage: &provider.Usage{
						InputTokens: 200, OutputTokens: 40, TotalTokens: 240, CostUSD: 0.02,
					}},
				},
			},
			{
				Events: []provider.Event{
					{Kind: provider.EventTextDelta, Text: "fixed line length"},
				},
			},
		},
	}
}

func TestEngineToolLoopVerifyFeedbackAndSessionResume(t *testing.T) {
	store := NewSessionStore(t.TempDir())
	tools := &stubToolExecutor{}
	verify_calls := 0

	eng := New(Options{
		ProviderName: "fake",
		ModelName:    "luna",
		WorkDir:      t.TempDir(),
		Client:       newFakeEditTurns(),
		Tools:        tools,
		Store:        store,
		Verifier: func(_ context.Context, _ string) (verify.Report, error) {
			verify_calls++
			if verify_calls == 1 {
				return verify.Report{
					Diagnostics: []verify.Diagnostic{{
						Path: "a.go", LineStart: 1, Column: 101,
						Rule:    "line-length-max",
						Message: "line is 110 columns (max 100)",
					}},
				}, nil
			}
			return verify.Report{}, nil
		},
	})

	if err := eng.SendPrompt(context.Background(), "update a.go"); err != nil {
		t.Fatalf("SendPrompt failed: %v", err)
	}
	if len(tools.calls) != 1 || verify_calls != 1 {
		t.Fatalf("expected 1 tool call and 1 verify run, got tools=%d verify=%d",
			len(tools.calls), verify_calls)
	}

	snap := eng.Snapshot()
	if snap.Session.Usage.CostUSD <= 0 || snap.Session.Usage.ContextTokens == 0 {
		t.Fatalf("expected populated usage metrics, got %+v", snap.Session.Usage)
	}

	reloaded, err := store.Load(snap.Session.ID)
	if err != nil {
		t.Fatalf("reload session failed: %v", err)
	}
	found_tool_diff := false
	found_verify := false
	for _, entry := range reloaded.Entries {
		if entry.Kind == EntryTool && entry.Diff != "" && entry.Summary == "edit a.go" {
			found_tool_diff = true
		}
		if entry.Kind == EntryVerify {
			found_verify = true
		}
	}
	if !found_tool_diff || !found_verify {
		t.Fatalf("expected persisted tool diff and verify entry, got %+v", reloaded.Entries)
	}
}

// TestEngineHandoffOnlyStopsRetrying: an over-budget report with nothing else
// wrong ends the turn instead of pushing another round, and the handoff is
// still recorded so the user sees why the turn stopped.
func TestEngineHandoffOnlyStopsRetrying(t *testing.T) {
	verify_calls := 0
	eng := New(Options{
		ProviderName: "fake",
		ModelName:    "luna",
		WorkDir:      t.TempDir(),
		Client:       newFakeEditTurns(),
		Tools:        &stubToolExecutor{},
		Verifier: func(_ context.Context, _ string) (verify.Report, error) {
			verify_calls++
			return verify.Report{
				AddedNonBlankLines: 401,
				Diagnostics: []verify.Diagnostic{{
					Path: ".", LineStart: 1, Column: 1,
					Rule:    verify.RuleDiffAdditionsMax,
					Message: "added 401 non-blank lines (max 300)",
				}},
			}, nil
		},
	})

	if err := eng.SendPrompt(context.Background(), "update a.go"); err != nil {
		t.Fatalf("SendPrompt failed: %v", err)
	}
	if verify_calls != 1 {
		t.Fatalf("expected a single verify run, got %d", verify_calls)
	}

	handoff := ""
	var handoff_entry *Entry
	for idx, entry := range eng.Snapshot().Session.Entries {
		if entry.Kind == EntryVerify {
			handoff = entry.Content
			handoff_entry = &eng.Snapshot().Session.Entries[idx]
		}
	}
	if !strings.Contains(handoff, "hand off the block") {
		t.Fatalf("expected a handoff verify entry, got %q", handoff)
	}
	if !strings.Contains(handoff, verify.RuleDiffAdditionsMax) {
		t.Fatalf("handoff must still name the budget diagnostic: %q", handoff)
	}
	if handoff_entry == nil || !handoff_entry.Handoff {
		t.Fatalf("handoff verify entry must set Handoff: %+v", handoff_entry)
	}
}

// TestEngineStillRetriesWhenOtherRulesFail: the budget diagnostic alongside a
// real defect keeps the normal retry loop, since fixing the defect resolves it.
// The retry pushes one more model round than the handoff path does.
func TestEngineStillRetriesWhenOtherRulesFail(t *testing.T) {
	verify_calls := 0
	client := newFakeEditTurns()
	eng := New(Options{
		ProviderName: "fake",
		ModelName:    "luna",
		WorkDir:      t.TempDir(),
		Client:       client,
		Tools:        &stubToolExecutor{},
		Verifier: func(_ context.Context, _ string) (verify.Report, error) {
			verify_calls++
			return verify.Report{
				AddedNonBlankLines: 401,
				Diagnostics: []verify.Diagnostic{
					{
						Path: ".", LineStart: 1, Column: 1,
						Rule:    verify.RuleDiffAdditionsMax,
						Message: "added 401 non-blank lines (max 300)",
					},
					{
						Path: "a.go", LineStart: 1, Column: 101,
						Rule:    "line-length-max",
						Message: "line is 110 columns (max 100)",
					},
				},
			}, nil
		},
	})

	if err := eng.SendPrompt(context.Background(), "update a.go"); err != nil {
		t.Fatalf("SendPrompt failed: %v", err)
	}
	if verify_calls != 1 {
		t.Fatalf("expected a single verify run, got %d", verify_calls)
	}
	if len(client.Requests) != 3 {
		t.Fatalf("expected the retry to request another round, got %d requests",
			len(client.Requests))
	}
	for _, entry := range eng.Snapshot().Session.Entries {
		if entry.Kind == EntryVerify &&
			!strings.Contains(entry.Content, "Verification found issues") {
			t.Fatalf("expected a normal diagnostics entry, got %q", entry.Content)
		}
		if entry.Kind == EntryVerify && entry.Handoff {
			t.Fatalf("retry entry must not be marked as handoff: %+v", entry)
		}
	}
}

func TestEngineDispatchCommandsAndLayoutFrame(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})

	res, err := eng.DispatchCommand(context.Background(), Command{
		Action: "open_modal",
		Modal:  "sessions",
	})
	if err != nil || !res.OK || res.State.ActiveModal != "sessions" {
		t.Fatalf("open_modal failed: %+v, err=%v", res, err)
	}

	res, err = eng.DispatchCommand(context.Background(), Command{
		Action: "set_layout_frame",
		Layout: &LayoutFrame{
			Sequence: 1,
			Width:    120,
			Height:   40,
			Rects:    []LayoutRect{{Name: "chat", X: 0, Y: 0, Width: 90, Height: 36}},
		},
	})
	if err != nil || res.State.Layout == nil || len(res.State.Layout.Rects) != 1 {
		t.Fatalf("set_layout_frame failed: %+v, err=%v", res, err)
	}

	res, err = eng.DispatchCommand(context.Background(), Command{Action: "close_modal"})
	if err != nil || res.State.ActiveModal != "" {
		t.Fatalf("close_modal failed: %+v, err=%v", res, err)
	}
}

func TestEngineVerifyCommandUpdatesLastVerify(t *testing.T) {
	eng := New(Options{
		ProviderName: "fake",
		ModelName:    "luna",
		WorkDir:      "/tmp/hex-verify-test",
	})

	res, err := eng.DispatchCommand(context.Background(), Command{Action: "verify"})
	if err == nil || res.OK {
		t.Fatalf("expected verify without a verifier to fail, got %+v, err=%v", res, err)
	}

	report := verify.Report{
		AddedNonBlankLines: 7,
		Diagnostics: []verify.Diagnostic{{
			Path:      "main.go",
			LineStart: 2,
			Column:    1,
			Rule:      "blank-line-hygiene",
			Message:   "collapse consecutive blank lines",
		}},
	}
	eng.verifier = func(_ context.Context, work_dir string) (verify.Report, error) {
		if work_dir != "/tmp/hex-verify-test" {
			t.Fatalf("verifier work_dir = %q", work_dir)
		}
		return report, nil
	}

	res, err = eng.DispatchCommand(context.Background(), Command{Action: "verify"})
	if err != nil || !res.OK {
		t.Fatalf("verify command failed: %+v, err=%v", res, err)
	}
	if !strings.Contains(res.Message, "blank-line-hygiene") {
		t.Fatalf("expected diagnostics in message, got %q", res.Message)
	}
	last := eng.LastVerify()
	if last == nil || last.AddedNonBlankLines != 7 || len(last.Diagnostics) != 1 {
		t.Fatalf("expected last_verify populated, got %+v", last)
	}
	if res.State == nil || res.State.LastVerify == nil {
		t.Fatalf("expected snapshot to include last_verify, got %+v", res.State)
	}
}

func TestEngineSwitchModelSessionOnlyAndTodos(t *testing.T) {
	eng := New(Options{
		ProfileName:  "work",
		ProviderName: "google",
		ModelName:    "gemini-neon",
		ModelSwitcher: func(prov string, _ string) (provider.Client, error) {
			if prov == "hyper" {
				return nil, context.DeadlineExceeded
			}
			return &provider.FakeClient{}, nil
		},
	})

	if err := eng.SwitchModel("openai", "sol"); err != nil {
		t.Fatalf("SwitchModel openai/sol failed: %v", err)
	}
	if snap := eng.Snapshot(); snap.Session.Provider != "openai" || snap.Session.Model != "sol" {
		t.Fatalf("unexpected session after switch: %+v", snap.Session)
	}
	if err := eng.SwitchModel("hyper", "claude"); err == nil {
		t.Fatal("expected disallowed provider switch to fail")
	}

	eng.SetTodos([]TodoItem{{ID: "t1", Content: "ship step 7", Status: "pending"}})
	if err := eng.ToggleTodo("t1"); err != nil {
		t.Fatalf("ToggleTodo failed: %v", err)
	}
	if got := eng.Snapshot().Session.Todos[0].Status; got != "completed" {
		t.Fatalf("expected status completed after toggle, got %q", got)
	}
	if err := eng.ToggleTodo("t1"); err != nil {
		t.Fatalf("second ToggleTodo failed: %v", err)
	}
	if got := eng.Snapshot().Session.Todos[0].Status; got != "pending" {
		t.Fatalf("expected status pending after second toggle, got %q", got)
	}
}

func TestEngineSubagentLiveChildUpdates(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	eng.mu.Lock()
	eng.active_tools = []ToolActivity{{
		ID: "sub1", Name: "delegate_subagent", Summary: "delegate_subagent", Status: ToolRunning,
	}}
	eng.mu.Unlock()

	eng.StartSubagent("sub1", "review", "write", "fix bugs")
	snap := eng.Snapshot()
	if len(snap.ActiveTools) != 1 {
		t.Fatalf("expected 1 active tool, got %+v", snap.ActiveTools)
	}
	active := snap.ActiveTools[0]
	if active.Label != "review" || active.Access != "write" || active.Task != "fix bugs" {
		t.Fatalf("unexpected subagent metadata: %+v", active)
	}
	if active.Summary != "subagent review (write)" {
		t.Fatalf("unexpected subagent summary: %q", active.Summary)
	}

	eng.AppendSubagentChild("sub1", Entry{
		Kind: EntryTool, ToolCallID: "c1", ToolName: "read", Summary: "read a.go", Running: true,
	})
	eng.AppendSubagentChild("sub1", Entry{
		Kind: EntryTool, ToolCallID: "c1", ToolName: "read", Summary: "read a.go",
		Diff: "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new",
	})
	snap = eng.Snapshot()
	if len(snap.ActiveTools[0].Children) != 1 {
		t.Fatalf("expected running child replaced in place, got %+v", snap.ActiveTools[0].Children)
	}
	child := snap.ActiveTools[0].Children[0]
	if child.Running || child.Diff == "" {
		t.Fatalf("expected completed child with diff, got %+v", child)
	}
}

func TestEngineSubagentReportReachesProviderAsToolResult(t *testing.T) {
	client := &provider.FakeClient{Turns: []provider.FakeTurn{
		{Events: []provider.Event{{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
			ID: "sub1", Name: "delegate_subagent",
			Arguments: `{"label":"review","task":"check a.go","access":"read"}`,
		}}}},
		{Events: []provider.Event{{Kind: provider.EventTextDelta, Text: "done"}}},
	}}
	eng := New(Options{
		ProviderName: "fake", ModelName: "luna", WorkDir: t.TempDir(),
		Client: client, Tools: &stubToolExecutor{},
	})
	if err := eng.SendPrompt(context.Background(), "review a.go"); err != nil {
		t.Fatalf("SendPrompt failed: %v", err)
	}
	if len(client.Requests) < 2 {
		t.Fatalf("expected two provider rounds, got %d", len(client.Requests))
	}
	matched := false
	for _, msg := range client.Requests[1].Messages {
		if msg.Role == provider.RoleTool && msg.ToolCallID == "sub1" {
			matched = msg.Content == "edited a.go"
		}
	}
	if !matched {
		t.Fatalf("subagent report missing from second request: %+v", client.Requests[1].Messages)
	}
}

// The guard must charge only what the encoders put on the wire: thinking text
// is never replayed, so a transcript full of reasoning must not trip the limit.
func TestContextGuardIgnoresUnreplayedThinking(t *testing.T) {
	client := &provider.FakeClient{Turns: []provider.FakeTurn{{}}}
	eng := New(Options{Client: client, ContextTokensMax: 200_000})
	eng.session.Entries = []Entry{{
		Kind:     EntryAssistant,
		Content:  "short reply",
		Thinking: strings.Repeat("reasoning ", 40_000),
	}}
	if _, err := eng.streamOneRound(context.Background()); err != nil {
		t.Fatalf("thinking text tripped the context guard: %v", err)
	}
	tokens := eng.contextTokensLocked(provider.Request{
		Messages: buildProviderMessages(eng.session.Entries),
	})
	if tokens > 5_000 {
		t.Fatalf("guard charged %d tokens for unreplayed thinking", tokens)
	}
}

// The status bar readout is anchored on the provider's prompt-side count and
// only grows, so it cannot drop when a later request reports fewer tokens.
func TestContextReadoutUsesPromptTokensAndNeverDrops(t *testing.T) {
	eng := New(Options{Client: &provider.FakeClient{Turns: []provider.FakeTurn{{}, {}}}})
	eng.session.Entries = []Entry{
		{Kind: EntryUser, Content: "hello"},
		{Kind: EntryAssistant, Content: "hi"},
	}
	// A provider reporting input+output as total: only the prompt side counts.
	eng.recordUsageLocked(provider.Usage{
		InputTokens: 10_000, OutputTokens: 4_000, TotalTokens: 14_000,
	})
	after_first := eng.session.Usage.ContextTokens
	if after_first < 10_000 {
		t.Fatalf("readout %d did not anchor on prompt tokens 10000", after_first)
	}
	// A later round reporting fewer tokens (a provider that omits reasoning
	// tokens, or a shorter prompt) must not pull the readout back down.
	eng.recordUsageLocked(provider.Usage{
		InputTokens: 8_000, OutputTokens: 100, TotalTokens: 8_100,
	})
	if got := eng.session.Usage.ContextTokens; got < after_first {
		t.Fatalf("readout dropped from %d to %d", after_first, got)
	}
}

// Growing the transcript between rounds must grow the reported context.
func TestContextReadoutGrowsWithTranscript(t *testing.T) {
	eng := New(Options{Client: &provider.FakeClient{Turns: []provider.FakeTurn{{}, {}}}})
	eng.session.Entries = []Entry{{Kind: EntryUser, Content: "hello"}}
	eng.recordUsageLocked(provider.Usage{InputTokens: 5_000, OutputTokens: 100})
	before := eng.session.Usage.ContextTokens

	eng.session.Entries = append(eng.session.Entries, Entry{
		Kind:    EntryTool,
		Content: strings.Repeat("abcd", 4_000),
	})
	eng.recordUsageLocked(provider.Usage{InputTokens: 5_000, OutputTokens: 100})
	after := eng.session.Usage.ContextTokens
	if after <= before {
		t.Fatalf("readout did not grow with the transcript: %d -> %d", before, after)
	}
}

// TestEngineLiveToolOutputFeedsRunningRow: a running tool's streamed tail is
// attached to the active row so the transcript can show what it is printing,
// and a chunk that arrives after the call finished is ignored rather than
// resurrecting a removed row.
func TestEngineLiveToolOutputFeedsRunningRow(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	eng.mu.Lock()
	eng.active_tools = []ToolActivity{{
		ID: "t1", Name: "bash", Summary: "bash make test", Status: ToolRunning,
	}}
	eng.mu.Unlock()

	eng.SetActiveToolOutput("t1", "go build ./...\n")
	if got := eng.Snapshot().ActiveTools[0].Preview; got != "go build ./...\n" {
		t.Fatalf("expected the streamed tail on the row, got %q", got)
	}
	eng.SetActiveToolOutput("t1", "\x1b[31mfail\x1b[0m\n")
	if got := eng.Snapshot().ActiveTools[0].Preview; got != "fail\n" {
		t.Fatalf("expected the tail sanitized on the way in, got %q", got)
	}

	eng.mu.Lock()
	eng.active_tools = removeToolActivity(eng.active_tools, "t1")
	eng.mu.Unlock()
	eng.SetActiveToolOutput("t1", "late chunk")
	if got := len(eng.Snapshot().ActiveTools); got != 0 {
		t.Fatalf("expected a late chunk to be dropped, got %d active tools", got)
	}
}

// TestSnapshotSharesTheTranscriptReadOnly pins the invariant that lets a
// snapshot skip cloning the entry slice. On a 704-entry session that clone was
// 197 KB of a warm TUI frame, and it bought nothing: the transcript is
// append-only, so what a snapshot sees is never rewritten. What the sharing
// does need is the clamp - a snapshot holding the engine's backing array must
// not let anyone append past its length into the engine's spare capacity.
func TestSnapshotSharesTheTranscriptReadOnly(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	eng.mu.Lock()
	// Spare capacity, as a grown transcript has: this is what the clamp is for.
	eng.session.Entries = append(make([]Entry, 0, 8),
		Entry{Kind: EntryUser, Content: "first"},
		Entry{Kind: EntryAssistant, Content: "second"},
	)
	internal_first := &eng.session.Entries[0]
	eng.mu.Unlock()

	before := eng.Snapshot()
	if &before.Session.Entries[0] != internal_first {
		t.Fatal("snapshot cloned the transcript instead of sharing it")
	}
	if cap(before.Session.Entries) != len(before.Session.Entries) {
		t.Fatalf("snapshot transcript is unclamped: len %d, cap %d",
			len(before.Session.Entries), cap(before.Session.Entries))
	}

	// A reader that appends to what it was given must copy, so the engine's
	// next append cannot land on the same slot.
	appended := append(before.Session.Entries, Entry{Kind: EntryUser, Content: "intruder"})
	if len(appended) != 3 || appended[2].Content != "intruder" {
		t.Fatalf("reader append went wrong: %+v", appended)
	}
	eng.mu.Lock()
	eng.appendEntryLocked(Entry{Kind: EntryAssistant, Content: "third"})
	eng.mu.Unlock()

	// The earlier snapshot still describes the transcript it was taken from...
	if len(before.Session.Entries) != 2 || before.Session.Entries[1].Content != "second" {
		t.Fatalf("snapshot moved with the transcript: %+v", before.Session.Entries)
	}
	// ...and neither append reached the other's slot.
	after := eng.Snapshot()
	if len(after.Session.Entries) != 3 || after.Session.Entries[2].Content != "third" {
		t.Fatalf("a reader's append leaked into the transcript: %+v", after.Session.Entries)
	}
	if appended[2].Content != "intruder" {
		t.Fatal("the engine's append overwrote the reader's slice")
	}
}

// TestSnapshotDoesNotCopyTheTranscriptWithLength is the gate for the sharing
// above: a snapshot is taken once per rendered frame, so a copy of the entry
// slice is a per-frame cost proportional to conversation length. Measuring
// bytes rather than allocation count is the point - a clone is one allocation
// whatever the transcript's length, so a count gate would not see it.
func TestSnapshotDoesNotCopyTheTranscriptWithLength(t *testing.T) {
	build := func(n int) *Engine {
		entries := make([]Entry, 0, n)
		for range n {
			entries = append(entries, Entry{
				Kind:    EntryAssistant,
				Content: strings.Repeat("a line of the transcript ", 8),
			})
		}
		eng := New(Options{ProviderName: "fake", ModelName: "luna"})
		eng.mu.Lock()
		eng.session.Entries = entries
		eng.mu.Unlock()
		return eng
	}
	measure := func(eng *Engine) uint64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range 50 {
			eng.Snapshot()
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	short_bytes := measure(build(100))
	long_bytes := measure(build(800))
	// A frame's snapshot allocates a little whatever the transcript holds
	// (the active-tools and layout copies); it must not also copy the
	// transcript, which is 700 entries and ~54 KB more at the long length.
	if long_bytes > short_bytes+2048 {
		t.Fatalf("a snapshot copies the transcript: %d bytes over 50 snapshots at "+
			"100 entries, %d at 800", short_bytes, long_bytes)
	}
}

// TestTranscriptRevisionMovesOnEveryTranscriptWrite pins the contract the TUI's
// warm-frame fast path rests on: the revision changes whenever the transcript
// could render differently, and does not change for writes that cannot.
func TestTranscriptRevisionMovesOnEveryTranscriptWrite(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	rev := func() uint64 { return eng.Snapshot().TranscriptRev }

	at_start := rev()
	eng.mu.Lock()
	eng.appendEntryLocked(Entry{Kind: EntryUser, Content: "hello"})
	eng.mu.Unlock()
	if rev() <= at_start {
		t.Fatalf("appending an entry did not move the revision: %d -> %d",
			at_start, rev())
	}

	// A live-content delta is not transcript state: the streaming block is drawn
	// from the snapshot's own field, so the revision must hold still or every
	// token would invalidate the join the fast path exists to keep.
	before_delta := rev()
	eng.handleStreamEvent(provider.Event{Kind: provider.EventTextDelta, Text: "tok"})
	if rev() != before_delta {
		t.Fatalf("a streaming delta moved the transcript revision: %d -> %d",
			before_delta, rev())
	}

	// A session switch replaces the transcript wholesale.
	before_switch := rev()
	if _, err := eng.cmdNewSession(); err != nil {
		t.Fatalf("new session: %v", err)
	}
	if rev() <= before_switch {
		t.Fatalf("a new session did not move the revision: %d -> %d",
			before_switch, rev())
	}
}

// Restoring a session must bring back the model it last ran on as well as its
// transcript: the client is built from the profile default otherwise, so a
// hyper session would resume against whatever the config now points at.
func TestLoadSessionRestoresProviderClient(t *testing.T) {
	store := NewSessionStore(t.TempDir())
	var switched []string
	options := Options{
		ProviderName: "openai",
		ModelName:    "luna",
		Store:        store,
		ModelSwitcher: func(prov string, model string) (provider.Client, error) {
			switched = append(switched, prov+"/"+model)
			return &provider.FakeClient{}, nil
		},
	}
	eng := New(options)
	eng.session.Provider = "hyper"
	eng.session.Model = "prism-flash"
	eng.session.Profile = "personal"
	eng.persistSession()

	resumed := New(options)
	if _, err := resumed.cmdLoadSession(eng.session.ID); err != nil {
		t.Fatalf("load session: %v", err)
	}
	snap := resumed.Snapshot()
	if snap.Session.Provider != "hyper" || snap.Session.Model != "prism-flash" {
		t.Fatalf("restored session lost its model: %+v", snap.Session)
	}
	if len(switched) != 1 || switched[0] != "hyper/prism-flash" {
		t.Fatalf("expected the provider client rebuilt for the saved model, got %v", switched)
	}
}

// TestEngineCycleProfileMovesSessionAndRollsBack: cycling moves the session's
// profile and model together, and a switch that fails leaves the session on the
// profile it was on rather than a profile it is not running.
func TestEngineCycleProfileMovesSessionAndRollsBack(t *testing.T) {
	eng := New(Options{
		ProfileName:  "personal",
		ProviderName: "hyper",
		ModelName:    "prism-flash",
		ModelSwitcher: func(prov string, _ string) (provider.Client, error) {
			if prov == "broken" {
				return nil, context.DeadlineExceeded
			}
			return &provider.FakeClient{}, nil
		},
		ProfileSwitcher: func(current string, step int) (ResolvedProfileChoice, error) {
			if current != "personal" {
				return ResolvedProfileChoice{}, fmt.Errorf("unknown profile %q", current)
			}
			return ResolvedProfileChoice{Name: "work", Provider: "openai", Model: "luna"}, nil
		},
	})
	if err := eng.CycleProfile(1); err != nil {
		t.Fatalf("CycleProfile failed: %v", err)
	}
	snap := eng.Snapshot()
	if snap.Session.Profile != "work" || snap.Session.Provider != "openai" ||
		snap.Session.Model != "luna" {
		t.Fatalf("unexpected session after cycle: %+v", snap.Session)
	}

	// A switch that fails must not leave the session labelled with a profile it
	// is not running on.
	failing := New(Options{
		ProfileName:  "personal",
		ProviderName: "hyper",
		ModelName:    "prism-flash",
		ModelSwitcher: func(string, string) (provider.Client, error) {
			return nil, context.DeadlineExceeded
		},
		ProfileSwitcher: func(string, int) (ResolvedProfileChoice, error) {
			return ResolvedProfileChoice{Name: "work", Provider: "broken", Model: "luna"}, nil
		},
	})
	if err := failing.CycleProfile(1); err == nil {
		t.Fatal("expected the failed switch to be reported")
	}
	if got := failing.Snapshot().Session.Profile; got != "personal" {
		t.Fatalf("profile should have rolled back to personal, got %q", got)
	}
}

// A profile cycle with no other profile configured says so rather than doing
// nothing silently.
func TestEngineCycleProfileWithoutAConfiguredSwitcher(t *testing.T) {
	eng := New(Options{ProfileName: "personal"})
	if err := eng.CycleProfile(1); err == nil {
		t.Fatal("expected an unconfigured profile switcher to error")
	}
}
