package provider

import (
	"context"
	"errors"
	"sync"
)

type FakeTurn struct {
	Events []Event
	Err    error
}

type FakeClient struct {
	mu       sync.Mutex
	Models   []string
	Turns    []FakeTurn
	Requests []Request
	turn_idx int
}

func (fake *FakeClient) ListModels(_ context.Context) ([]string, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	copied := make([]string, len(fake.Models))
	copy(copied, fake.Models)
	return copied, nil
}

func (fake *FakeClient) Stream(
	ctx context.Context,
	req Request,
	on_event func(Event),
) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	fake.mu.Lock()
	fake.Requests = append(fake.Requests, req)
	if fake.turn_idx >= len(fake.Turns) {
		fake.mu.Unlock()
		return Result{}, errors.New("fake provider has no remaining scripted turns")
	}
	turn := fake.Turns[fake.turn_idx]
	fake.turn_idx++
	fake.mu.Unlock()

	var result Result
	for _, event := range turn.Events {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		emitEvent(on_event, event)
		switch event.Kind {
		case EventTextDelta:
			result.Content += event.Text
		case EventThinkingDelta:
			result.Thinking += event.Text
		case EventToolCall:
			if event.ToolCall != nil {
				result.ToolCalls = append(result.ToolCalls, *event.ToolCall)
			}
		case EventUsage:
			if event.Usage != nil {
				result.Usage = *event.Usage
			}
		}
	}
	if turn.Err != nil {
		emitEvent(on_event, Event{Kind: EventError, Error: turn.Err.Error()})
		return Result{}, turn.Err
	}
	emitEvent(on_event, Event{Kind: EventDone})
	return result, nil
}
