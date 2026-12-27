package engine

import (
	"fmt"
	"strings"
	"time"

	"hex/internal/verify"
)

const (
	event_ring_cap_default uint32 = 256
	event_detail_chars_max int    = 160
)

// EventRecord is one observable engine event (provider, tool, verify, turn)
// captured for debugging over the JSON API without vision.
type EventRecord struct {
	Sequence uint64    `json:"sequence"`
	Time     time.Time `json:"time"`
	Kind     string    `json:"kind"`
	Detail   string    `json:"detail,omitempty"`
}

// eventRing keeps the newest records in a fixed window so event history never
// grows without bound on long-running server sessions.
type eventRing struct {
	records []EventRecord
	start   int
}

func (ring *eventRing) append(record EventRecord) {
	capacity := int(event_ring_cap_default)
	if len(ring.records) < capacity {
		ring.records = append(ring.records, record)
		return
	}
	ring.records[ring.start] = record
	ring.start = (ring.start + 1) % len(ring.records)
}

func (ring *eventRing) snapshot() []EventRecord {
	if len(ring.records) == 0 {
		return nil
	}
	out := make([]EventRecord, 0, len(ring.records))
	out = append(out, ring.records[ring.start:]...)
	return append(out, ring.records[:ring.start]...)
}

// Events returns recorded engine events oldest-first.
func (eng *Engine) Events() []EventRecord {
	eng.mu.RLock()
	defer eng.mu.RUnlock()
	return eng.events.snapshot()
}

// LastVerify returns the most recent post-turn verification report, if any.
func (eng *Engine) LastVerify() *verify.Report {
	eng.mu.RLock()
	defer eng.mu.RUnlock()
	return cloneVerifyReport(eng.last_verify)
}

func cloneVerifyReport(report *verify.Report) *verify.Report {
	if report == nil {
		return nil
	}
	copied := *report
	copied.Diagnostics = append([]verify.Diagnostic(nil), report.Diagnostics...)
	return &copied
}

// recordEventLocked appends an event for every state transition. Streaming
// deltas are skipped: they fire per token and would flush the whole window.
func (eng *Engine) recordEventLocked(kind string) {
	if kind == "thinking_delta" || kind == "text_delta" || kind == "tool_output" {
		return
	}
	eng.next_event_seq++
	eng.events.append(EventRecord{
		Sequence: eng.next_event_seq,
		Time:     time.Now().UTC(),
		Kind:     kind,
		Detail:   eng.eventDetailLocked(kind),
	})
}

func (eng *Engine) eventDetailLocked(kind string) string {
	switch kind {
	case "error":
		return truncateEventDetail(eng.last_error)
	case "tool_start":
		if len(eng.active_tools) > 0 {
			tool := eng.active_tools[len(eng.active_tools)-1]
			return truncateEventDetail(tool.Name + " " + tool.Summary)
		}
	case "tool_done", "assistant_entry", "verify_feedback":
		if len(eng.session.Entries) > 0 {
			return truncateEventDetail(entryDetail(eng.session.Entries[len(eng.session.Entries)-1]))
		}
	case "model":
		return truncateEventDetail(eng.session.Provider + " " + eng.session.Model)
	case "verify":
		if eng.last_verify != nil {
			detail := fmt.Sprintf("%d diagnostics (%d added lines)",
				len(eng.last_verify.Diagnostics), eng.last_verify.AddedNonBlankLines)
			if eng.last_verify.HandoffOnly() {
				detail += ", block over budget: handoff"
			} else if eng.last_verify.Advisory != "" {
				detail += ", approaching the block budget"
			}
			return detail
		}
		return "verification failed"
	}
	return ""
}

func entryDetail(entry Entry) string {
	if entry.Summary != "" {
		return entry.Summary
	}
	if entry.Content == "" {
		return ""
	}
	line, _, _ := strings.Cut(entry.Content, "\n")
	return strings.TrimSpace(line)
}

func truncateEventDetail(detail string) string {
	detail = strings.TrimSpace(detail)
	runes := []rune(detail)
	if len(runes) <= event_detail_chars_max {
		return detail
	}
	return string(runes[:event_detail_chars_max]) + "…"
}
