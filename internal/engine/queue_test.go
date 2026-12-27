package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"hex/internal/provider"
)

// gatedClient blocks its first Stream call until gate is released so a test
// can queue a prompt while a turn is genuinely in flight. It then serves the
// remaining scripted turns in order.
type gatedClient struct {
	mu       sync.Mutex
	turns    []provider.FakeTurn
	requests []provider.Request
	idx      int
	entered  chan struct{}
	gate     chan struct{}
	once     sync.Once
	// on_request runs before a turn is served, letting a test capture the
	// request of a specific round.
	on_request func(req provider.Request)
}

func (c *gatedClient) ListModels(_ context.Context) ([]string, error) {
	return []string{"luna"}, nil
}

func (c *gatedClient) Stream(
	ctx context.Context,
	req provider.Request,
	on_event func(provider.Event),
) (provider.Result, error) {
	c.mu.Lock()
	turn_idx := c.idx
	if turn_idx < len(c.turns) {
		c.idx++
	}
	c.mu.Unlock()
	if c.on_request != nil {
		c.on_request(req)
	}
	if turn_idx == 0 {
		c.once.Do(func() { close(c.entered) })
		select {
		case <-c.gate:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	if turn_idx >= len(c.turns) {
		return provider.Result{}, nil
	}
	var result provider.Result
	for _, event := range c.turns[turn_idx].Events {
		if err := ctx.Err(); err != nil {
			return provider.Result{}, err
		}
		if on_event != nil {
			on_event(event)
		}
		switch event.Kind {
		case provider.EventTextDelta:
			result.Content += event.Text
		case provider.EventThinkingDelta:
			result.Thinking += event.Text
		case provider.EventToolCall:
			if event.ToolCall != nil {
				result.ToolCalls = append(result.ToolCalls, *event.ToolCall)
			}
		case provider.EventUsage:
			if event.Usage != nil {
				result.Usage = *event.Usage
			}
		}
	}
	return result, c.turns[turn_idx].Err
}

// heldToolExecutor keeps a tool call open so a prompt can be queued while a
// tool round is in progress.
type heldToolExecutor struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *heldToolExecutor) Specs() []provider.ToolSpec {
	return []provider.ToolSpec{{Name: "edit", Description: "edit file"}}
}

// CallSummary names the call from its arguments, the way the real registry
// does, so the engine's plumbing is exercised end to end.
func (h *heldToolExecutor) CallSummary(call provider.ToolCall) string {
	return call.Name + " " + call.Arguments
}

func (h *heldToolExecutor) Execute(_ context.Context, _ provider.ToolCall) ToolExecution {
	h.once.Do(func() { close(h.started) })
	<-h.release
	return ToolExecution{Summary: "edit a.go", Mutated: true}
}

func newGatedClient(turns ...provider.FakeTurn) *gatedClient {
	return &gatedClient{
		turns:   turns,
		entered: make(chan struct{}),
		gate:    make(chan struct{}),
	}
}

func entryTexts(eng *Engine, kind EntryKind) []string {
	var out []string
	for _, entry := range eng.Snapshot().Session.Entries {
		if entry.Kind == kind {
			out = append(out, entry.Content+entry.Summary)
		}
	}
	return out
}

func TestSendPromptQueuesWhileTurnInProgress(t *testing.T) {
	client := newGatedClient(
		provider.FakeTurn{Events: []provider.Event{
			{Kind: provider.EventTextDelta, Text: "first"},
		}},
		provider.FakeTurn{Events: []provider.Event{
			{Kind: provider.EventTextDelta, Text: "second"},
		}},
	)
	eng := New(Options{ProviderName: "fake", ModelName: "luna", Client: client})

	done := make(chan error, 1)
	go func() { done <- eng.SendPrompt(context.Background(), "first prompt") }()
	<-client.entered

	if err := eng.SendPrompt(context.Background(), "second prompt"); err != nil {
		t.Fatalf("queueing prompt while busy failed: %v", err)
	}
	if got := eng.Snapshot().QueuedPrompts; len(got) != 1 || got[0] != "second prompt" {
		t.Fatalf("expected queued prompt in snapshot, got %+v", got)
	}

	close(client.gate)
	if err := <-done; err != nil {
		t.Fatalf("turn failed: %v", err)
	}

	snap := eng.Snapshot()
	if len(snap.QueuedPrompts) != 0 || snap.Streaming {
		t.Fatalf("expected drained queue and finished turn, got %+v", snap)
	}
	users := entryTexts(eng, EntryUser)
	if len(users) != 2 || users[1] != "second prompt" {
		t.Fatalf("expected queued prompt to run as its own turn, got users=%+v", users)
	}
	assistants := entryTexts(eng, EntryAssistant)
	if len(assistants) != 2 || assistants[0] != "first" || assistants[1] != "second" {
		t.Fatalf("expected both turns to produce a reply, got assistants=%+v", assistants)
	}
}

func TestQueuedPromptSteersRunningToolTurn(t *testing.T) {
	client := newGatedClient(
		provider.FakeTurn{Events: []provider.Event{{Kind: provider.EventToolCall,
			ToolCall: &provider.ToolCall{ID: "c1", Name: "edit", Arguments: `{"path":"a.go"}`}}}},
		provider.FakeTurn{Events: []provider.Event{{Kind: provider.EventTextDelta, Text: "done"}}},
	)
	close(client.gate)
	client.on_request = func(req provider.Request) {
		client.mu.Lock()
		client.requests = append(client.requests, req)
		client.mu.Unlock()
	}
	tools := &heldToolExecutor{started: make(chan struct{}), release: make(chan struct{})}
	eng := New(Options{ProviderName: "fake", ModelName: "luna", Client: client, Tools: tools})

	done := make(chan error, 1)
	go func() { done <- eng.SendPrompt(context.Background(), "update a.go") }()
	<-tools.started

	if err := eng.SendPrompt(context.Background(), "also update b.go"); err != nil {
		t.Fatalf("queueing prompt mid-turn failed: %v", err)
	}
	if got := eng.Snapshot().QueuedPrompts; len(got) != 1 {
		t.Fatalf("expected queued prompt visible mid-turn, got %+v", got)
	}
	close(tools.release)
	if err := <-done; err != nil {
		t.Fatalf("turn failed: %v", err)
	}

	snap := eng.Snapshot()
	if len(snap.QueuedPrompts) != 0 {
		t.Fatalf("expected queued prompt folded into the turn, got %+v", snap.QueuedPrompts)
	}
	// Steering means the second model round is part of the same turn, not a
	// fresh turn: two assistant rounds, one tool call, one abort-free finish.
	if got := len(entryTexts(eng, EntryAssistant)); got != 2 {
		t.Fatalf("expected 2 steered rounds, got %d", got)
	}
	client.mu.Lock()
	requests := append([]provider.Request(nil), client.requests...)
	client.mu.Unlock()
	folded := false
	for _, msg := range requests[1].Messages {
		if msg.Role == provider.RoleUser && msg.Content == "also update b.go" {
			folded = true
		}
	}
	if !folded {
		t.Fatalf("expected queued prompt in the steered round's request, got %+v", requests)
	}
}

func TestCancelAndClearQueueDropQueuedPrompts(t *testing.T) {
	client := newGatedClient(provider.FakeTurn{
		Events: []provider.Event{{Kind: provider.EventTextDelta, Text: "first"}},
	})
	eng := New(Options{ProviderName: "fake", ModelName: "luna", Client: client})

	done := make(chan error, 1)
	go func() { done <- eng.SendPrompt(context.Background(), "first prompt") }()
	<-client.entered

	_ = eng.SendPrompt(context.Background(), "drop me")
	if cleared := eng.ClearQueue(); cleared != 1 {
		t.Fatalf("expected 1 cleared prompt, got %d", cleared)
	}
	if !eng.Snapshot().Streaming {
		t.Fatal("ClearQueue must not cancel the active turn")
	}

	_ = eng.SendPrompt(context.Background(), "drop me too")
	eng.Cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected cancel to abort the turn with an error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not stop after cancel")
	}

	snap := eng.Snapshot()
	if len(snap.QueuedPrompts) != 0 {
		t.Fatalf("expected cancel to clear the queue, got %+v", snap.QueuedPrompts)
	}
	for _, content := range entryTexts(eng, EntryUser) {
		if content == "drop me" || content == "drop me too" {
			t.Fatalf("dropped prompt leaked into transcript: %q", content)
		}
	}
}

// TestRunningToolShowsDerivedCallSummary: while a tool runs, the snapshot's
// active tool must already name the work from the call's arguments, not just
// the tool name, so the transcript is not reduced to "bash" for the whole run.
func TestRunningToolShowsDerivedCallSummary(t *testing.T) {
	client := newGatedClient(
		provider.FakeTurn{Events: []provider.Event{{Kind: provider.EventToolCall,
			ToolCall: &provider.ToolCall{
				ID:        "c1",
				Name:      "bash",
				Arguments: `{"command":"make test"}`,
			}}}},
		provider.FakeTurn{Events: []provider.Event{{Kind: provider.EventTextDelta, Text: "done"}}},
	)
	close(client.gate)
	tools := &heldToolExecutor{started: make(chan struct{}), release: make(chan struct{})}
	eng := New(Options{ProviderName: "fake", ModelName: "luna", Client: client, Tools: tools})

	done := make(chan error, 1)
	go func() { done <- eng.SendPrompt(context.Background(), "run tests") }()
	<-tools.started

	active := eng.Snapshot().ActiveTools
	if len(active) != 1 {
		t.Fatalf("expected one running tool, got %+v", active)
	}
	if active[0].Summary != `bash {"command":"make test"}` {
		t.Fatalf("expected the derived call summary, got %q", active[0].Summary)
	}
	close(tools.release)
	if err := <-done; err != nil {
		t.Fatalf("turn failed: %v", err)
	}
	// Executors that cannot summarise fall back to the tool name.
	plain := New(Options{
		ProviderName: "fake", ModelName: "luna", Client: client,
		Tools: &stubToolExecutor{},
	})
	unsummarised := provider.ToolCall{Name: "edit", Arguments: `{"path":"a.go"}`}
	if got := plain.callSummary(unsummarised); got != "edit" {
		t.Fatalf("expected the tool name as fallback, got %q", got)
	}
}
