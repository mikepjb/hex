package engine

import (
	"slices"
	"testing"
)

func TestFrameRingKeepsNewestFramesAndBoundedRows(t *testing.T) {
	eng := New(Options{ProviderName: "fake", ModelName: "luna"})

	total := int(frame_ring_cap_default) + 5
	for index := range total {
		eng.RecordFrame(FrameRecord{
			Sequence:         uint64(index + 1),
			Rows:             []string{"row-a", "row-b"},
			RowVisibleWidths: []uint32{5, 5},
			Rects:            []LayoutRect{{Name: "chat", Width: 80, Height: 20}},
		})
	}
	frames := eng.Frames()
	if len(frames) != int(frame_ring_cap_default) {
		t.Fatalf("expected %d retained frames, got %d", frame_ring_cap_default, len(frames))
	}
	if frames[0].Sequence != 6 || frames[len(frames)-1].Sequence != uint64(total) {
		t.Fatalf("expected frames oldest-first from sequence 6, got %+v", frames)
	}
	if frames[0].Time.IsZero() {
		t.Fatal("expected RecordFrame to stamp a time when the record has none")
	}

	too_many_rows := make([]string, int(frame_rows_max)+10)
	too_many_widths := make([]uint32, int(frame_rows_max)+10)
	for index := range too_many_rows {
		too_many_rows[index] = "row"
		too_many_widths[index] = 3
	}
	eng.RecordFrame(FrameRecord{Rows: too_many_rows, RowVisibleWidths: too_many_widths})
	latest := eng.Frames()[len(eng.Frames())-1]
	if len(latest.Rows) != int(frame_rows_max) {
		t.Fatalf("expected rows clamped to %d, got %d", frame_rows_max, len(latest.Rows))
	}
	if len(latest.RowVisibleWidths) != int(frame_rows_max) {
		t.Fatalf("expected widths clamped to %d, got %d",
			frame_rows_max, len(latest.RowVisibleWidths))
	}

	// A caller mutating the slice it passed in must not corrupt retained frames.
	mutable := []string{"row-a"}
	eng.RecordFrame(FrameRecord{Rows: mutable})
	mutable[0] = "mutated"
	retained := eng.Frames()
	if retained[len(retained)-1].Rows[0] != "row-a" {
		t.Fatalf("expected retained rows to be copied, got %+v", retained[len(retained)-1].Rows)
	}

	expected := []uint32{5, 5}
	if !slices.Equal(frames[0].RowVisibleWidths, expected) {
		t.Fatalf("expected widths %v, got %v", expected, frames[0].RowVisibleWidths)
	}
}
