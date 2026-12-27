package tui

import (
	"testing"

	"hex/internal/engine"
)

func TestApplyInputTypesTextAndNamedKeys(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 24)

	eng.QueueInput(engine.InputEvent{Kind: engine.InputKey, Text: "hello"})
	eng.QueueInput(engine.InputEvent{Kind: engine.InputKey, Key: "left"})
	eng.QueueInput(engine.InputEvent{Kind: engine.InputKey, Key: "X"})
	applied, quit, _ := app.ApplyInput()
	if !applied || quit {
		t.Fatalf("unexpected ApplyInput result: applied=%v quit=%v", applied, quit)
	}
	if got := app.composer.Value(); got != "hellXo" {
		t.Fatalf("expected typed text with the cursor moved, got %q", got)
	}
	if queued := eng.DrainInput(); len(queued) != 0 {
		t.Fatalf("ApplyInput should drain the queue, left %+v", queued)
	}
}

// TestApplyInputEnterSubmitsSlashCommand covers a full round trip: a synthetic
// Enter runs the same submit path a real keystroke uses.
func TestApplyInputEnterSubmitsSlashCommand(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 24)

	eng.QueueInput(engine.InputEvent{Kind: engine.InputKey, Text: "/tasks"})
	eng.QueueInput(engine.InputEvent{Kind: engine.InputKey, Key: "enter"})
	app.ApplyInput()
	if app.composer.Value() != "" {
		t.Fatalf("expected the composer to clear after submit, got %q", app.composer.Value())
	}
	if modal := eng.Snapshot().ActiveModal; modal == "" {
		t.Fatal("expected /tasks to open the tasks modal")
	}
}

func TestApplyInputResizeChangesFrameGeometry(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 24)

	eng.QueueInput(engine.InputEvent{Kind: engine.InputResize, Width: 120, Height: 40})
	applied, quit, full_redraw := app.ApplyInput()
	if !applied || quit || !full_redraw {
		t.Fatalf("expected an applied resize needing a full redraw (applied=%v quit=%v redraw=%v)",
			applied, quit, full_redraw)
	}
	_, frame := app.RenderRows()
	if frame.Width != 120 || frame.Height != 40 {
		t.Fatalf("expected a 120x40 frame after resize, got %dx%d", frame.Width, frame.Height)
	}
	rows, _ := app.RenderRows()
	for index, row := range rows {
		if width := visibleWidth(row); width > 120 {
			t.Fatalf("row %d overflows the resized width: %d columns", index, width)
		}
	}
}

// TestApplyInputReportsQuit keeps a synthetic Ctrl+Q from being swallowed: it
// must end the render loop exactly like the real key does.
func TestApplyInputReportsQuit(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")

	eng.QueueInput(engine.InputEvent{Kind: engine.InputKey, Key: "ctrl+q"})
	_, quit, _ := app.ApplyInput()
	if !quit {
		t.Fatal("expected a synthetic ctrl+q to request a quit")
	}
}

func TestInputKeyEventsExpandsTypedText(t *testing.T) {
	events := inputKeyEvents(engine.InputEvent{Kind: engine.InputKey, Text: "a\nb\x00c"})
	if len(events) != 4 {
		t.Fatalf("expected 4 events for a, newline, b, c, got %d: %+v", len(events), events)
	}
	if events[1].Name != "ctrl+j" {
		t.Fatalf("expected a newline to arrive as ctrl+j, got %+v", events[1])
	}
	var runes []rune
	for _, ev := range events {
		if ev.Rune != 0 {
			runes = append(runes, ev.Rune)
		}
	}
	// Control bytes are dropped, so only the printable runes reach the composer.
	if got := string(runes); got != "abc" {
		t.Fatalf("expected printable runes to survive, got %q", got)
	}
}
