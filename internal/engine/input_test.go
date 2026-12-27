package engine

import (
	"context"
	"strings"
	"testing"
)

func TestSendKeyAndTypeTextQueueInputEvents(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})

	res, err := eng.DispatchCommand(
		context.Background(),
		Command{Action: "send_key", Key: "enter"},
	)
	if err != nil || !res.OK {
		t.Fatalf("send_key failed: %+v, err=%v", res, err)
	}
	res, err = eng.DispatchCommand(
		context.Background(),
		Command{Action: "type_text", Text: "hi there"},
	)
	if err != nil || !res.OK {
		t.Fatalf("type_text failed: %+v, err=%v", res, err)
	}
	res, err = eng.DispatchCommand(context.Background(), Command{
		Action: "resize",
		Width:  120,
		Height: 40,
	})
	if err != nil || !res.OK {
		t.Fatalf("resize failed: %+v, err=%v", res, err)
	}

	events := eng.DrainInput()
	if len(events) != 3 {
		t.Fatalf("expected 3 queued inputs, got %d: %+v", len(events), events)
	}
	if events[0].Kind != InputKey || events[0].Key != "enter" {
		t.Fatalf("unexpected key event: %+v", events[0])
	}
	if events[1].Kind != InputKey || events[1].Text != "hi there" {
		t.Fatalf("unexpected text event: %+v", events[1])
	}
	if events[2].Kind != InputResize || events[2].Width != 120 || events[2].Height != 40 {
		t.Fatalf("unexpected resize event: %+v", events[2])
	}
	if remaining := eng.DrainInput(); len(remaining) != 0 {
		t.Fatalf("drain should empty the queue, got %+v", remaining)
	}
}

func TestInputCommandsValidateArguments(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	invalid := []Command{
		{Action: "send_key"},
		{Action: "send_key", Key: "ctrl+shift+q"},
		{Action: "type_text"},
		{Action: "resize", Width: 80},
	}
	for _, cmd := range invalid {
		res, err := eng.DispatchCommand(context.Background(), cmd)
		if err == nil || res.OK {
			t.Fatalf("expected %+v to be rejected, got %+v, err=%v", cmd, res, err)
		}
	}
	if queued := eng.DrainInput(); len(queued) != 0 {
		t.Fatalf("rejected commands must not queue input, got %+v", queued)
	}
}

// TestInputQueueRejectsOverflow keeps a runaway caller from building an
// unbounded backlog the TUI would replay long after it stopped driving.
func TestInputQueueRejectsOverflow(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	event := InputEvent{Kind: InputKey, Key: "tab"}
	fill := func() {
		for range int(input_queue_max) {
			_ = eng.QueueInput(event)
		}
	}
	fill()
	if len(eng.DrainInput()) != int(input_queue_max) {
		t.Fatalf("expected the queue to hold %d events", input_queue_max)
	}
	fill()
	if eng.QueueInput(InputEvent{Kind: InputKey, Key: "tab"}) {
		t.Fatal("expected the queue to reject input past the cap")
	}
	res, err := eng.DispatchCommand(context.Background(), Command{Action: "send_key", Key: "tab"})
	if err == nil || res.OK || !strings.Contains(res.Message, "queue is full") {
		t.Fatalf("expected a queue-full rejection, got %+v, err=%v", res, err)
	}
}

// TestQueueInputNotifiesSubscribers covers the wake-up path: the TUI loop only
// drains the queue when an update arrives, so queueing must notify.
func TestQueueInputNotifiesSubscribers(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	updates, unsub := eng.Subscribe()
	defer unsub()

	eng.QueueInput(InputEvent{Kind: InputKey, Key: "tab"})
	select {
	case update := <-updates:
		if update.Kind != "input" {
			t.Fatalf("expected an input update, got %q", update.Kind)
		}
	default:
		t.Fatal("expected queueing input to notify subscribers")
	}
}
