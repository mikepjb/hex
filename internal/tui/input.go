package tui

import (
	"unicode/utf8"

	"hex/internal/engine"
)

// ApplyInput drains synthetic input queued through POST /command and applies it
// on the render goroutine, which is the goroutine that owns the composer, the
// scroll offset, and the terminal geometry. It reports whether anything was
// applied, whether the caller should quit, and whether the frame needs a full
// redraw (a resize invalidates every cached row).
func (app *App) ApplyInput() (applied bool, quit bool, full_redraw bool) {
	events := app.engine.DrainInput()
	for _, event := range events {
		applied = true
		if event.Kind == engine.InputResize {
			app.SetSize(int(event.Width), int(event.Height))
			full_redraw = true
			continue
		}
		for _, key := range inputKeyEvents(event) {
			if action := app.HandleKey(key); action == ActionQuit {
				quit = true
			}
		}
	}
	return applied, quit, full_redraw
}

// inputKeyEvents expands one queued key event. A named key becomes a single
// KeyEvent, while typed text becomes one rune per printable character so the
// composer sees exactly what the byte parser would have produced.
func inputKeyEvents(event engine.InputEvent) []KeyEvent {
	if event.Key != "" {
		key, ok := namedKeyEvent(event.Key)
		if !ok {
			return nil
		}
		return []KeyEvent{key}
	}
	events := make([]KeyEvent, 0, len(event.Text))
	for _, r := range event.Text {
		switch {
		case r == '\n':
			events = append(events, KeyEvent{Name: "ctrl+j"})
		case r == '\t':
			events = append(events, KeyEvent{Name: "tab"})
		case r >= 32 && r != utf8.RuneError:
			events = append(events, KeyEvent{Rune: r})
		}
	}
	return events
}

// namedKeyEvent maps a validated key name to the same KeyEvent the terminal byte
// parser would have decoded, so a synthetic key and a real keystroke are
// indistinguishable to the key handlers. A single printable character arrives as
// a rune event, exactly like typed input does.
func namedKeyEvent(name string) (KeyEvent, bool) {
	if engine.NamedInputKeys[name] {
		return KeyEvent{Name: name}, true
	}
	r, size := utf8.DecodeRuneInString(name)
	if r == utf8.RuneError || size != len(name) {
		return KeyEvent{}, false
	}
	return KeyEvent{Rune: r}, r >= 32
}
