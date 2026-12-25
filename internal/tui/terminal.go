package tui

import (
	"context"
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
		case <-app.redraw_ch:
			dirty = true
		case <-ticker.C:
			if app.engine.Snapshot().Streaming {
				app.Tick()
				dirty = true
			}
			if dirty {
				dirty = false
				drawScreen(app, differ, false)
			}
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
}

func (differ *screenDiffer) BuildPatch(
	rows []string,
	cursor_row int,
	cursor_col int,
	cursor_vis bool,
	force_full bool,
) string {
	full := force_full || len(differ.prev_rows) != len(rows)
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
	rows, _ := app.RenderRows()
	row, col, visible := app.CursorPosition()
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
	_, _ = os.Stdout.WriteString(ansi_exit_alt_screen)
	_ = term.Restore(fd, old_state)
	_ = syscall.Kill(syscall.Getpid(), syscall.SIGTSTP)
	// Execution resumes here after the shell sends SIGCONT.
	_, _ = term.MakeRaw(fd)
	_, _ = os.Stdout.WriteString(ansi_enter_alt_screen)
}

func readKeyLoop(file *os.File, out chan<- KeyEvent) {
	defer close(out)
	buf := make([]byte, 32)
	for {
		n, err := file.Read(buf)
		if err != nil || n == 0 {
			return
		}
		for _, ev := range parseInputBytes(buf[:n]) {
			out <- ev
		}
	}
}

func parseInputBytes(data []byte) []KeyEvent {
	var events []KeyEvent
	for index := 0; index < len(data); {
		b := data[index]
		switch b {
		case 0x1b:
			ev, consumed := parseEscapeSeq(data[index:])
			events = append(events, ev)
			index += consumed
		case 0x03:
			events = append(events, KeyEvent{Name: "ctrl+c"})
			index++
		case 0x11:
			events = append(events, KeyEvent{Name: "ctrl+q"})
			index++
		case 0x1a:
			events = append(events, KeyEvent{Name: "ctrl+z"})
			index++
		case 0x0f:
			events = append(events, KeyEvent{Name: "ctrl+o"})
			index++
		case 0x01:
			events = append(events, KeyEvent{Name: "ctrl+a"})
			index++
		case 0x05:
			events = append(events, KeyEvent{Name: "ctrl+e"})
			index++
		case 0x0e:
			events = append(events, KeyEvent{Name: "ctrl+n"})
			index++
		case 0x10:
			events = append(events, KeyEvent{Name: "ctrl+p"})
			index++
		case 0x15:
			events = append(events, KeyEvent{Name: "ctrl+u"})
			index++
		case 0x1f:
			events = append(events, KeyEvent{Name: "ctrl+/"})
			index++
		case '\t':
			events = append(events, KeyEvent{Name: "tab"})
			index++
		case '\r':
			events = append(events, KeyEvent{Name: "enter"})
			index++
		case '\n':
			events = append(events, KeyEvent{Name: "ctrl+j"})
			index++
		case 0x7f, 0x08:
			events = append(events, KeyEvent{Name: "backspace"})
			index++
		default:
			r, size := utf8.DecodeRune(data[index:])
			if r != utf8.RuneError {
				events = append(events, KeyEvent{Rune: r})
			}
			index += max(1, size)
		}
	}
	return events
}

func parseEscapeSeq(seq []byte) (KeyEvent, int) {
	if len(seq) == 1 {
		return KeyEvent{Name: "esc"}, 1
	}
	if seq[1] == '\r' || seq[1] == '\n' {
		return KeyEvent{Name: "alt+enter"}, 2
	}
	if seq[1] == 'm' || seq[1] == 'M' {
		return KeyEvent{Name: "alt+m"}, 2
	}
	if seq[1] == 's' || seq[1] == 'S' {
		return KeyEvent{Name: "alt+s"}, 2
	}
	if seq[1] == 'h' || seq[1] == 'H' {
		return KeyEvent{Name: "alt+h"}, 2
	}
	if seq[1] == '[' && len(seq) >= 3 {
		if seq[2] == '<' {
			if ev, consumed, ok := parseSGRMouse(seq); ok {
				return ev, consumed
			}
		}
		switch seq[2] {
		case 'I':
			return KeyEvent{Name: "focus_in"}, 3
		case 'O':
			return KeyEvent{Name: "focus_out"}, 3
		case 'A':
			return KeyEvent{Name: "up"}, 3
		case 'B':
			return KeyEvent{Name: "down"}, 3
		case 'D':
			return KeyEvent{Name: "left"}, 3
		case 'C':
			return KeyEvent{Name: "right"}, 3
		case '3':
			if len(seq) >= 4 && seq[3] == '~' {
				return KeyEvent{Name: "delete"}, 4
			}
		case '5':
			if len(seq) >= 4 && seq[3] == '~' {
				return KeyEvent{Name: "pgup"}, 4
			}
		case '6':
			if len(seq) >= 4 && seq[3] == '~' {
				return KeyEvent{Name: "pgdown"}, 4
			}
		}
	}
	return KeyEvent{Name: "esc"}, 1
}

func parseSGRMouse(seq []byte) (KeyEvent, int, bool) {
	end := -1
	for idx := 3; idx < len(seq); idx++ {
		if seq[idx] == 'M' || seq[idx] == 'm' {
			end = idx
			break
		}
	}
	if end < 0 {
		return KeyEvent{}, 0, false
	}
	parts := strings.Split(string(seq[3:end]), ";")
	if len(parts) != 3 {
		return KeyEvent{}, 0, false
	}
	btn, err1 := strconv.Atoi(parts[0])
	col, err2 := strconv.Atoi(parts[1])
	row, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return KeyEvent{}, 0, false
	}
	kind := "press"
	switch {
	case btn == 64:
		kind = "wheel_up"
	case btn == 65:
		kind = "wheel_down"
	case seq[end] == 'm':
		kind = "release"
	case btn&32 != 0:
		kind = "drag"
	}
	return KeyEvent{
		Mouse: &MouseEvent{Kind: kind, Col: max(0, col-1), Row: max(0, row-1)},
	}, end + 1, true
}
