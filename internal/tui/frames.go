package tui

import (
	"hex/internal/engine"
)

// SetFrameRecording turns retention of rendered frames on or off. Frames are
// only kept when a control socket can serve them, so ordinary interactive
// sessions pay nothing for the ring.
func (app *App) SetFrameRecording(recording bool) {
	app.frame_recording = recording
}

// recordFrame stores the frame just drawn so an external harness can inspect
// live TUI output as plain text plus per-row visible widths. RenderRows has
// already stripped the styled screen into app.last_plain, so the plain rows and
// the cursor position both describe the frame being drawn right now.
func (app *App) recordFrame(
	frame engine.LayoutFrame,
	cursor_row int,
	cursor_col int,
	cursor_visible bool,
) {
	if !app.frame_recording {
		return
	}
	plain_rows := make([]string, len(app.last_plain))
	copy(plain_rows, app.last_plain)
	widths := make([]uint32, len(plain_rows))
	for index, row := range plain_rows {
		widths[index] = uint32(visibleWidth(row))
	}

	snap := app.engine.Snapshot()
	app.engine.RecordFrame(engine.FrameRecord{
		Sequence:         frame.Sequence,
		Width:            frame.Width,
		Height:           frame.Height,
		Rects:            frame.Rects,
		Rows:             plain_rows,
		RowVisibleWidths: widths,
		CursorRow:        uint32(max(0, cursor_row)),
		CursorCol:        uint32(max(0, cursor_col)),
		CursorVisible:    cursor_visible,
		Streaming:        snap.Streaming,
		ActiveModal:      snap.ActiveModal,
	})
}
