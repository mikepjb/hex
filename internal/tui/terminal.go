package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/term"
)

const (
	ansi_enter_alt_screen = "\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[?1004h"
	ansi_exit_alt_screen  = "\x1b[?1004l\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?25h\x1b[?1049l"
	ansi_sync_start       = "\x1b[?2026h"
	ansi_sync_end         = "\x1b[?2026l"
	ansi_clear_screen     = "\x1b[2J"
	ansi_hide_cursor      = "\x1b[?25l"
	ansi_show_cursor      = "\x1b[?25h"
)

func RunTerminal(ctx context.Context, app *App) error {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return fmt.Errorf("stdin is not a terminal; use 'hex serve' for headless operation")
	}
	old_state, err := term.MakeRaw(fd)
	if err != nil {
		return fmt.Errorf("enter raw terminal mode: %w", err)
	}
	defer func() {
		_, _ = os.Stdout.WriteString(ansi_exit_alt_screen)
		_ = term.Restore(fd, old_state)
	}()

	_, _ = os.Stdout.WriteString(ansi_enter_alt_screen)
	updateTermSize(fd, app)

	updates, unsub := app.engine.Subscribe()
	defer unsub()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	keys := make(chan KeyEvent, 32)
	go readKeyLoop(os.Stdin, keys)

	ticker := time.NewTicker(anim_frame_interval)
	defer ticker.Stop()

	differ := &screenDiffer{}
	dirty := false
	drawScreen(app, differ, true)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-winch:
			updateTermSize(fd, app)
			dirty = false
			drawScreen(app, differ, true)
		case <-updates:
			dirty = true
			if syncSyntheticInput(app, differ, &dirty) {
				return nil
			}
		case <-app.redraw_ch:
			dirty = true
		case <-ticker.C:
			if syncSyntheticInput(app, differ, &dirty) {
				return nil
			}
			tickDraw(app, differ, &dirty)
		case key, ok := <-keys:
			if !ok {
				return nil
			}
			done, force_full := handleTerminalKey(app, key, fd, old_state)
			if done {
				return nil
			}
			dirty = false
			drawScreen(app, differ, force_full)
		}
	}
}

// syncSyntheticInput applies input queued over the control socket, marks the
// frame dirty so the tick redraws it, invalidates the differ when the geometry
// changed, and reports whether the TUI should quit (a synthetic Ctrl+Q ends the
// loop exactly like the real key does). It runs on both the update and the tick
// paths: the update channel is bounded and drops during a streaming flood, which
// would otherwise strand a queued key.
func syncSyntheticInput(app *App, differ *screenDiffer, dirty *bool) bool {
	applied, quit, full_redraw := app.ApplyInput()
	if applied {
		*dirty = true
		if full_redraw {
			differ.reset()
		}
	}
	return quit
}

// tickDraw advances the animation while a turn streams and repaints when
// anything marked the frame dirty since the last draw.
func tickDraw(app *App, differ *screenDiffer, dirty *bool) {
	if app.engine.Snapshot().Streaming {
		app.Tick()
		*dirty = true
	}
	if *dirty {
		*dirty = false
		drawScreen(app, differ, false)
	}
}

func handleTerminalKey(app *App, key KeyEvent, fd int, old_state *term.State) (bool, bool) {
	action := app.HandleKey(key)
	if action == ActionQuit {
		app.engine.Cancel()
		return true, false
	}
	if action == ActionSuspend {
		suspendTerminal(fd, old_state)
		updateTermSize(fd, app)
		return false, true
	}
	return false, false
}

type screenDiffer struct {
	prev_rows       []string
	prev_cursor_row int
	prev_cursor_col int
	prev_cursor_vis bool
	// force_full is set once after a remote resize: the row count can stay
	// identical while the geometry changed, so the length check below would
	// otherwise patch rows over stale backgrounds.
	force_full bool
}

// reset drops the cached frame so the next BuildPatch repaints from scratch.
func (differ *screenDiffer) reset() {
	differ.prev_rows = nil
	differ.force_full = true
}

func (differ *screenDiffer) BuildPatch(
	rows []string,
	cursor_row int,
	cursor_col int,
	cursor_vis bool,
	force_full bool,
) string {
	full := force_full || differ.force_full || len(differ.prev_rows) != len(rows)
	differ.force_full = false
	var b strings.Builder
	any_row_changed := false
	if full {
		b.WriteString(ansi_sync_start)
		b.WriteString(ansi_hide_cursor)
		b.WriteString(ansi_clear_screen)
		for idx, row := range rows {
			fmt.Fprintf(&b, "\x1b[%d;1H%s", idx+1, row)
		}
		any_row_changed = len(rows) > 0
	} else {
		for idx, row := range rows {
			if differ.prev_rows[idx] == row {
				continue
			}
			if !any_row_changed {
				b.WriteString(ansi_sync_start)
				b.WriteString(ansi_hide_cursor)
				any_row_changed = true
			}
			fmt.Fprintf(&b, "\x1b[%d;1H%s", idx+1, row)
		}
	}

	cursor_changed := full ||
		cursor_vis != differ.prev_cursor_vis ||
		(cursor_vis && (cursor_row != differ.prev_cursor_row ||
			cursor_col != differ.prev_cursor_col))
	if !any_row_changed && !cursor_changed {
		return ""
	}
	if !any_row_changed {
		b.WriteString(ansi_sync_start)
	}
	if cursor_vis {
		fmt.Fprintf(&b, "\x1b[%d;%dH%s", cursor_row, cursor_col, ansi_show_cursor)
	} else {
		b.WriteString(ansi_hide_cursor)
	}
	b.WriteString(ansi_sync_end)

	differ.prev_rows = append(differ.prev_rows[:0], rows...)
	differ.prev_cursor_row = cursor_row
	differ.prev_cursor_col = cursor_col
	differ.prev_cursor_vis = cursor_vis
	return b.String()
}

func drawScreen(app *App, differ *screenDiffer, force_full bool) {
	rows, frame := app.RenderRows()
	row, col, visible := app.CursorPosition()
	app.recordFrame(frame, row, col, visible)
	if patch := differ.BuildPatch(rows, row, col, visible, force_full); patch != "" {
		_, _ = os.Stdout.WriteString(patch)
	}
}

func updateTermSize(fd int, app *App) {
	if width, height, err := term.GetSize(fd); err == nil {
		app.SetSize(width, height)
	}
}

func suspendTerminal(fd int, old_state *term.State) {
	sigcont := make(chan os.Signal, 1)
	signal.Notify(sigcont, syscall.SIGCONT)
	defer signal.Stop(sigcont)

	_, _ = os.Stdout.WriteString(ansi_exit_alt_screen)
	_ = term.Restore(fd, old_state)
	// Signal the process group so the shell stops the job; wait for SIGCONT
	// before re-entering raw mode because Go's multithreaded runtime returns
	// from Kill before the kernel stops all threads.
	_ = syscall.Kill(0, syscall.SIGTSTP)
	<-sigcont

	_, _ = term.MakeRaw(fd)
	_, _ = os.Stdout.WriteString(ansi_enter_alt_screen)
}

func readKeyLoop(file *os.File, out chan<- KeyEvent) {
	defer close(out)
	buf := make([]byte, 256)
	var pending []byte
	for {
		n, err := file.Read(buf)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return
		}
		if n == 0 {
			return
		}
		pending = append(pending, buf[:n]...)
		events, leftover := parseInputChunk(pending)
		pending = leftover
		for _, ev := range events {
			out <- ev
		}
	}
}

// control_key_names maps single-byte control codes to composer key names so the
// byte loop stays a short lookup instead of one case per binding.
var control_key_names = map[byte]string{
	0x01: "ctrl+a",
	0x02: "ctrl+b",
	0x03: "ctrl+c",
	0x04: "ctrl+d",
	0x05: "ctrl+e",
	0x06: "ctrl+f",
	0x0b: "ctrl+k",
	0x0c: "ctrl+l",
	0x0e: "ctrl+n",
	0x0f: "ctrl+o",
	0x10: "ctrl+p",
	0x11: "ctrl+q",
	0x14: "ctrl+t",
	0x15: "ctrl+u",
	0x17: "ctrl+w",
	0x18: "ctrl+x",
	0x19: "ctrl+y",
	0x1a: "ctrl+z",
	0x1f: "ctrl+/",
}

func parseInputBytes(data []byte) []KeyEvent {
	events, _ := parseInputChunk(data)
	return events
}

// parseInputChunk parses complete input events and returns any trailing
// incomplete escape sequence so the next read can finish it instead of
// decoding the remainder as literal characters (e.g. split SGR mouse reports).
func parseInputChunk(data []byte) ([]KeyEvent, []byte) {
	var events []KeyEvent
	for index := 0; index < len(data); {
		b := data[index]
		if b == 0x1b {
			ev, consumed, complete := parseEscapeSeq(data[index:])
			if !complete {
				leftover := make([]byte, len(data)-index)
				copy(leftover, data[index:])
				return events, leftover
			}
			events = append(events, ev)
			index += consumed
			continue
		}
		if name, ok := namedByteKey(b); ok {
			events = append(events, KeyEvent{Name: name})
			index++
			continue
		}
		r, size := utf8.DecodeRune(data[index:])
		if r != utf8.RuneError {
			events = append(events, KeyEvent{Rune: r})
		}
		index += max(1, size)
	}
	return events, nil
}

// namedByteKey resolves control bytes and common ASCII keys to key names.
func namedByteKey(b byte) (string, bool) {
	if name, ok := control_key_names[b]; ok {
		return name, true
	}
	switch b {
	case '\t':
		return "tab", true
	case '\r':
		return "enter", true
	case '\n':
		return "ctrl+j", true
	case 0x7f, 0x08:
		return "backspace", true
	}
	return "", false
}

func parseEscapeSeq(seq []byte) (KeyEvent, int, bool) {
	if len(seq) == 1 {
		return KeyEvent{Name: "esc"}, 1, true
	}
	if seq[1] == '\r' || seq[1] == '\n' {
		return KeyEvent{Name: "alt+enter"}, 2, true
	}
	if seq[1] == 0x7f || seq[1] == 0x08 {
		return KeyEvent{Name: "alt+backspace"}, 2, true
	}
	if name, ok := parseAltLetter(seq[1]); ok {
		return KeyEvent{Name: name}, 2, true
	}
	if seq[1] == '[' {
		return parseCSI(seq)
	}
	return KeyEvent{Name: "esc"}, 1, true
}

func parseCSI(seq []byte) (KeyEvent, int, bool) {
	if len(seq) < 3 {
		return KeyEvent{}, 0, false
	}
	if seq[2] == '<' {
		ev, consumed, parsed, complete := parseSGRMouse(seq)
		if !complete {
			return KeyEvent{}, 0, false
		}
		if parsed {
			return ev, consumed, true
		}
		return KeyEvent{Name: "esc"}, 1, true
	}
	if name, ok := csiKeyName(seq[2]); ok {
		return KeyEvent{Name: name}, 3, true
	}
	if seq[2] == '3' || seq[2] == '5' || seq[2] == '6' {
		if len(seq) < 4 {
			return KeyEvent{}, 0, false
		}
		if seq[3] == '~' {
			return KeyEvent{Name: tildeKeyName(seq[2])}, 4, true
		}
	}
	return KeyEvent{Name: "esc"}, 1, true
}

func csiKeyName(final byte) (string, bool) {
	switch final {
	case 'I':
		return "focus_in", true
	case 'O':
		return "focus_out", true
	case 'A':
		return "up", true
	case 'B':
		return "down", true
	case 'D':
		return "left", true
	case 'C':
		return "right", true
	}
	return "", false
}

func tildeKeyName(code byte) string {
	switch code {
	case '3':
		return "delete"
	case '5':
		return "pgup"
	case '6':
		return "pgdown"
	}
	return "esc"
}

// parseAltLetter maps ESC-prefixed letters to "alt+<letter>" bindings so
// readline-style word moves (Alt+B, Alt+F, Alt+D) work without modifiers.
func parseAltLetter(b byte) (string, bool) {
	switch b {
	case 'b', 'B':
		return "alt+b", true
	case 'f', 'F':
		return "alt+f", true
	case 'd', 'D':
		return "alt+d", true
	case 'c', 'C':
		return "alt+c", true
	case 'm', 'M':
		return "alt+m", true
	case 's', 'S':
		return "alt+s", true
	case 'h', 'H':
		return "alt+h", true
	}
	return "", false
}

func parseSGRMouse(seq []byte) (KeyEvent, int, bool, bool) {
	end := -1
	for idx := 3; idx < len(seq); idx++ {
		if seq[idx] == 'M' || seq[idx] == 'm' {
			end = idx
			break
		}
	}
	if end < 0 {
		return KeyEvent{}, 0, false, false
	}
	parts := strings.Split(string(seq[3:end]), ";")
	if len(parts) != 3 {
		return KeyEvent{}, 0, false, true
	}
	btn, err1 := strconv.Atoi(parts[0])
	col, err2 := strconv.Atoi(parts[1])
	row, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return KeyEvent{}, 0, false, true
	}
	kind := "press"
	button := btn &^ 0x1c
	switch {
	case button == 64:
		kind = "wheel_up"
	case button == 65:
		kind = "wheel_down"
	case seq[end] == 'm':
		kind = "release"
	case btn&32 != 0:
		kind = "drag"
	}
	return KeyEvent{
		Mouse: &MouseEvent{Kind: kind, Col: max(0, col-1), Row: max(0, row-1)},
	}, end + 1, true, true
}
