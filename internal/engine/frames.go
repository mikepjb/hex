package engine

import (
	"slices"
	"time"
)

// frameRing keeps the newest rendered frames in a fixed window, the same way
// eventRing bounds event history, so long sessions never accumulate frames.
type frameRing struct {
	records []FrameRecord
	start   int
}

func (ring *frameRing) append(record FrameRecord) {
	capacity := int(frame_ring_cap_default)
	if len(ring.records) < capacity {
		ring.records = append(ring.records, record)
		return
	}
	ring.records[ring.start] = record
	ring.start = (ring.start + 1) % len(ring.records)
}

func (ring *frameRing) snapshot() []FrameRecord {
	if len(ring.records) == 0 {
		return nil
	}
	out := make([]FrameRecord, 0, len(ring.records))
	out = append(out, ring.records[ring.start:]...)
	return append(out, ring.records[:ring.start]...)
}

// RecordFrame stores one rendered TUI frame for debugging over the JSON API.
// Rows, widths, and rects are copied and bounded, so a caller cannot mutate the
// stored record through the slices it passed in.
func (eng *Engine) RecordFrame(record FrameRecord) {
	rows_max := min(len(record.Rows), int(frame_rows_max))
	record.Rows = slices.Clone(record.Rows[:rows_max])
	widths_max := min(len(record.RowVisibleWidths), rows_max)
	record.RowVisibleWidths = slices.Clone(record.RowVisibleWidths[:widths_max])
	rects_max := min(len(record.Rects), int(frame_rows_max))
	record.Rects = slices.Clone(record.Rects[:rects_max])
	if record.Time.IsZero() {
		record.Time = time.Now().UTC()
	}

	eng.mu.Lock()
	eng.frames.append(record)
	eng.mu.Unlock()
}

// Frames returns the retained rendered frames oldest-first.
func (eng *Engine) Frames() []FrameRecord {
	eng.mu.RLock()
	defer eng.mu.RUnlock()
	return eng.frames.snapshot()
}
