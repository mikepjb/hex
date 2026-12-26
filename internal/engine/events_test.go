package engine

import (
	"context"
	"strings"
	"testing"

	"hex/internal/verify"
)

func TestEventRingWrapsAtCapacity(t *testing.T) {
	var ring eventRing
	total := uint64(event_ring_cap_default) + 10
	for seq := uint64(1); seq <= total; seq++ {
		ring.append(EventRecord{Sequence: seq, Kind: "tool_start"})
	}
	records := ring.snapshot()
	if uint64(len(records)) != uint64(event_ring_cap_default) {
		t.Fatalf("expected %d records, got %d", event_ring_cap_default, len(records))
	}
	if records[0].Sequence != 11 || records[len(records)-1].Sequence != total {
		t.Fatalf("expected oldest=11 newest=%d, got %d..%d",
			total, records[0].Sequence, records[len(records)-1].Sequence)
	}
}

// newVerifyEventEngine fails verification exactly once so the tool loop runs
// one verify pass that reports a diagnostic.
func newVerifyEventEngine(work_dir string) *Engine {
	verify_calls := 0
	return New(Options{
		ProviderName: "fake",
		ModelName:    "luna",
		WorkDir:      work_dir,
		Client:       newFakeEditTurns(),
		Tools:        &stubToolExecutor{},
		Verifier: func(_ context.Context, _ string) (verify.Report, error) {
			verify_calls++
			if verify_calls > 1 {
				return verify.Report{}, nil
			}
			return verify.Report{
				AddedNonBlankLines: 12,
				Diagnostics: []verify.Diagnostic{{
					Path: "a.go", LineStart: 1, Column: 101,
					Rule:    "line-length-max",
					Message: "line is 110 columns (max 100)",
				}},
			}, nil
		},
	})
}

func TestEngineRecordsEvents(t *testing.T) {
	eng := newVerifyEventEngine(t.TempDir())
	if err := eng.SendPrompt(context.Background(), "update a.go"); err != nil {
		t.Fatalf("SendPrompt failed: %v", err)
	}
	events := eng.Events()
	if len(events) == 0 {
		t.Fatal("expected recorded events")
	}
	kinds := map[string]bool{}
	for idx, event := range events {
		kinds[event.Kind] = true
		if event.Sequence != uint64(idx+1) || event.Time.IsZero() {
			t.Fatalf("event %d invalid: %+v", idx, event)
		}
	}
	for _, want := range []string{"tool_start", "tool_done", "verify", "assistant_entry"} {
		if !kinds[want] {
			t.Fatalf("expected %q event, got kinds=%v", want, kinds)
		}
	}
	for _, noisy := range []string{"thinking_delta", "text_delta"} {
		if kinds[noisy] {
			t.Fatalf("expected streaming %q to be skipped", noisy)
		}
	}
	if detail := eventDetailFor(events, "tool_done"); !strings.Contains(detail, "edit a.go") {
		t.Fatalf("expected tool detail summary, got %q", detail)
	}
	if detail := eventDetailFor(events, "verify"); !strings.Contains(detail, "1 diagnostics") {
		t.Fatalf("expected verify event detail, got %q", detail)
	}
	if snap := eng.Snapshot(); snap.LastVerify == nil ||
		snap.LastVerify.AddedNonBlankLines != 12 {
		t.Fatalf("expected verify report in snapshot, got %+v", snap.LastVerify)
	}
}

func eventDetailFor(events []EventRecord, kind string) string {
	for _, event := range events {
		if event.Kind == kind {
			return event.Detail
		}
	}
	return ""
}

// TestVerifyEventDetailAnnouncesHandoff: the event ring is the no-vision debug
// surface, so an over-budget block must read as a handoff there too.
func TestVerifyEventDetailAnnouncesHandoff(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	eng.mu.Lock()
	eng.last_verify = &verify.Report{
		AddedNonBlankLines: 401,
		Diagnostics: []verify.Diagnostic{{
			Path: ".", Rule: verify.RuleDiffAdditionsMax,
			Message: "added 401 non-blank lines (max 300)",
		}},
	}
	eng.mu.Unlock()
	if detail := eng.eventDetailLocked("verify"); !strings.Contains(detail, "handoff") {
		t.Fatalf("expected handoff detail, got %q", detail)
	}

	eng.mu.Lock()
	eng.last_verify = &verify.Report{
		AddedNonBlankLines: 250,
		Advisory:           "approaching the block budget (250/300)",
	}
	eng.mu.Unlock()
	if detail := eng.eventDetailLocked("verify"); !strings.Contains(detail, "approaching") {
		t.Fatalf("expected advisory detail, got %q", detail)
	}
}

func TestEngineSnapshotVerifyReportIsIsolated(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})
	eng.mu.Lock()
	eng.last_verify = &verify.Report{Diagnostics: []verify.Diagnostic{{Path: "a.go"}}}
	eng.mu.Unlock()

	first := eng.Snapshot()
	first.LastVerify.Diagnostics[0].Path = "mutated.go"
	if second := eng.Snapshot(); second.LastVerify.Diagnostics[0].Path != "a.go" {
		t.Fatalf("snapshot leaked internal verify state: %+v", second.LastVerify)
	}
}
