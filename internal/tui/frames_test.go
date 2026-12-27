package tui

import (
	"testing"

	"hex/internal/engine"
)

func TestFrameRecordingIsOffByDefaultAndRecordsPlainRows(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 24)

	rows, frame := app.RenderRows()
	row, col, visible := app.CursorPosition()
	app.recordFrame(frame, row, col, visible)
	if len(eng.Frames()) != 0 {
		t.Fatalf("expected no frames recorded by default, got %d", len(eng.Frames()))
	}

	app.SetFrameRecording(true)
	app.recordFrame(frame, row, col, visible)
	frames := eng.Frames()
	if len(frames) != 1 {
		t.Fatalf("expected one recorded frame, got %d", len(frames))
	}

	recorded := frames[0]
	if recorded.Width != 80 || recorded.Height != 24 {
		t.Fatalf("unexpected frame geometry: %+v", recorded)
	}
	if len(recorded.Rows) != len(rows) {
		t.Fatalf("expected %d plain rows, got %d", len(rows), len(recorded.Rows))
	}
	if len(recorded.RowVisibleWidths) != len(rows) {
		t.Fatalf("expected %d row widths, got %d", len(rows), len(recorded.RowVisibleWidths))
	}
	for index, row_text := range recorded.Rows {
		if width := recorded.RowVisibleWidths[index]; int(width) != visibleWidth(row_text) {
			t.Fatalf("row %d width mismatch: recorded %d, measured %d",
				index, width, visibleWidth(row_text))
		}
		if width := visibleWidth(row_text); width > 80 {
			t.Fatalf("row %d overflows the terminal width: %d columns", index, width)
		}
	}
	if len(recorded.Rects) == 0 {
		t.Fatal("expected layout rects on the recorded frame")
	}
}
