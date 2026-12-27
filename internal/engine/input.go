package engine

import (
	"fmt"
	"strings"
)

// QueueInput appends one synthetic TUI input event and wakes the render loop.
// It returns false when the queue is full, so a harness driving the TUI faster
// than the loop can drain it gets a clear rejection instead of silent backlog.
func (eng *Engine) QueueInput(event InputEvent) bool {
	eng.mu.Lock()
	if len(eng.input_queue) >= int(input_queue_max) {
		eng.mu.Unlock()
		return false
	}
	eng.input_queue = append(eng.input_queue, event)
	eng.notifyLocked("input")
	eng.mu.Unlock()
	return true
}

// DrainInput removes and returns the queued inputs oldest-first. Only the TUI
// render loop calls it, which is what keeps composer and geometry mutations on
// the goroutine that owns them.
func (eng *Engine) DrainInput() []InputEvent {
	eng.mu.Lock()
	defer eng.mu.Unlock()
	events := eng.input_queue
	eng.input_queue = nil
	return events
}

// cmdInput turns a drive-the-TUI command into a queued input event.
func (eng *Engine) cmdInput(cmd Command) (CommandResult, error) {
	event, err := inputEventFromCommand(cmd)
	if err != nil {
		return eng.resultWithState(err)
	}
	if !eng.QueueInput(event) {
		return eng.resultWithState(fmt.Errorf("input queue is full (%d events)", input_queue_max))
	}
	return eng.resultWithState(nil)
}

// named_input_keys is the key vocabulary send_key accepts: the same names the
// terminal byte parser produces, so a synthetic key and a real keystroke reach
// the key handlers identically.
const named_input_keys = `
	enter esc tab backspace delete up down left right pgup pgdown
	ctrl+a ctrl+b ctrl+c ctrl+d ctrl+e ctrl+f ctrl+j ctrl+k ctrl+l
	ctrl+n ctrl+o ctrl+p ctrl+q ctrl+t ctrl+u ctrl+w ctrl+x ctrl+y ctrl+z ctrl+/
	alt+enter alt+backspace alt+b alt+c alt+d alt+f alt+h alt+m alt+s
	focus_in focus_out`

// NamedInputKeys is the key vocabulary send_key accepts, built from the list
// above so the engine and the TUI cannot drift apart.
var NamedInputKeys = newKeySet(named_input_keys)

func newKeySet(names string) map[string]bool {
	set := make(map[string]bool)
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

// sendKeyEvent validates a key name and turns it into a key input event. A
// single printable rune is allowed so a harness can send individual characters.
func sendKeyEvent(name string) (InputEvent, error) {
	if name == "" {
		return InputEvent{}, fmt.Errorf("send_key needs a key name")
	}
	if NamedInputKeys[name] {
		return InputEvent{Kind: InputKey, Key: name}, nil
	}
	if runes := []rune(name); len(runes) == 1 && runes[0] >= 32 {
		return InputEvent{Kind: InputKey, Key: name}, nil
	}
	return InputEvent{}, fmt.Errorf("unknown key name %q", name)
}

func inputEventFromCommand(cmd Command) (InputEvent, error) {
	switch cmd.Action {
	case "send_key":
		return sendKeyEvent(cmd.Key)
	case "type_text":
		if cmd.Text == "" {
			return InputEvent{}, fmt.Errorf("type_text needs text")
		}
		return InputEvent{Kind: InputKey, Text: cmd.Text}, nil
	case "resize":
		if cmd.Width == 0 || cmd.Height == 0 {
			return InputEvent{}, fmt.Errorf("resize needs width and height")
		}
		return InputEvent{Kind: InputResize, Width: cmd.Width, Height: cmd.Height}, nil
	}
	return InputEvent{}, fmt.Errorf("unknown input action %q", cmd.Action)
}
