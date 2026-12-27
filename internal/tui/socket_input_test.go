package tui

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hex/internal/engine"
	"hex/internal/server"
)

// TestControlSocketInputRoundTrip drives a live TUI the way an external harness
// does: POST /command over the unix socket, the render loop drains and redraws,
// and GET /frames reads the result back. It is the end-to-end check that a
// synthetic key reaches the same handlers a real keystroke uses, which no single
// package test can cover because the queue, the drain, and the HTTP layer each
// own only one leg of it.
func TestControlSocketInputRoundTrip(t *testing.T) {
	socket_path := filepath.Join(t.TempDir(), "hex-tui.sock")
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 24)
	app.SetFrameRecording(true)

	listener, err := server.ListenUnix(socket_path)
	if err != nil {
		t.Fatalf("ListenUnix failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serve_done := make(chan error, 1)
	go func() { serve_done <- server.New(eng).ServeListener(ctx, listener) }()

	client := server.NewUnixClient(socket_path)
	waitForHealth(t, ctx, client)

	postCommand(t, ctx, client, engine.Command{Action: "type_text", Text: "/tasks"})
	postCommand(t, ctx, client, engine.Command{Action: "send_key", Key: "enter"})
	postCommand(t, ctx, client, engine.Command{Action: "resize", Width: 120, Height: 30})
	drainRender(t, app)

	frame := latestFrame(t, ctx, client)
	if frame.Width != 120 || frame.Height != 30 {
		t.Fatalf("expected the resize to reach the frame geometry, got %dx%d",
			frame.Width, frame.Height)
	}
	if frame.ActiveModal != ModalTasks {
		t.Fatalf("expected typed /tasks + enter to open the tasks modal, got %q",
			frame.ActiveModal)
	}
	if app.composer.Value() != "" {
		t.Fatalf("expected submit to clear the composer, got %q", app.composer.Value())
	}
	if !containsFrameRow(frame.Rows, "Session Tasks") {
		t.Fatalf("expected the modal title in the recorded rows, got %q", frame.Rows)
	}
	if !containsFrameRow(frame.Rows, "No tasks in this session yet.") {
		t.Fatalf("expected the empty-task modal body in the recorded rows, got %q", frame.Rows)
	}

	// A rejected command must not touch the queue, so a later drain stays clean.
	bad_key := engine.Command{Action: "send_key", Key: "no-such-key"}
	if _, err := client.SendCommand(ctx, bad_key); err == nil {
		t.Fatal("expected an unknown key name to be rejected over the socket")
	}
	if queued := eng.DrainInput(); len(queued) != 0 {
		t.Fatalf("a rejected command must not queue input, got %+v", queued)
	}

	cancel()
	if err := <-serve_done; err != nil {
		t.Fatalf("ServeListener returned error: %v", err)
	}
}

// waitForHealth blocks until the socket answers, so the test never races the
// serve goroutine on the first command.
func waitForHealth(t *testing.T, ctx context.Context, client *server.Client) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); ; {
		if _, err := client.Health(ctx); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("control socket never became reachable")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// postCommand asserts the engine accepted the command and returned a snapshot.
func postCommand(t *testing.T, ctx context.Context, client *server.Client, cmd engine.Command) {
	t.Helper()
	result, err := client.SendCommand(ctx, cmd)
	if err != nil {
		t.Fatalf("POST /command %+v failed: %v", cmd, err)
	}
	if !result.OK {
		t.Fatalf("POST /command %+v rejected: %s", cmd, result.Message)
	}
	if result.State == nil {
		t.Fatalf("POST /command %+v returned no state snapshot", cmd)
	}
}

// drainRender replays one render loop iteration: drain the queued input through
// the same path the loop uses, then record the frame the loop would have drawn.
// Every command posted before it is already queued, so one pass is enough.
func drainRender(t *testing.T, app *App) {
	t.Helper()
	applied, quit, _ := app.ApplyInput()
	if quit {
		t.Fatal("the test queued an unexpected quit")
	}
	if !applied {
		t.Fatal("expected the queued commands to apply on the drain pass")
	}
	if queued := app.engine.DrainInput(); len(queued) != 0 {
		t.Fatalf("the drain pass left input queued: %+v", queued)
	}
	_, frame := app.RenderRows()
	row, col, visible := app.CursorPosition()
	app.recordFrame(frame, row, col, visible)
}

// latestFrame reads back the newest recorded frame over the socket.
func latestFrame(t *testing.T, ctx context.Context, client *server.Client) engine.FrameRecord {
	t.Helper()
	response, err := client.Frames(ctx)
	if err != nil {
		t.Fatalf("GET /frames failed: %v", err)
	}
	if len(response.Frames) == 0 {
		t.Fatal("expected at least one recorded frame")
	}
	return response.Frames[len(response.Frames)-1]
}

func containsFrameRow(rows []string, needle string) bool {
	for _, row := range rows {
		if strings.Contains(row, needle) {
			return true
		}
	}
	return false
}
