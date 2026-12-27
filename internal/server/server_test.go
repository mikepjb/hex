package server

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hex/internal/engine"
	"hex/internal/provider"
)

func TestUnixServerStateAndCommands(t *testing.T) {
	temp_dir := t.TempDir()
	socket_path := filepath.Join(temp_dir, "hex.sock")

	fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{{
			Events: []provider.Event{
				{Kind: provider.EventTextDelta, Text: "hello from daemon"},
			},
		}},
	}
	eng := engine.New(engine.Options{
		ProfileName:  "work",
		ProviderName: "fake",
		ModelName:    "luna",
		Client:       fake,
		Store:        engine.NewSessionStore(temp_dir),
	})

	srv := New(eng)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err_ch := make(chan error, 1)
	go func() { err_ch <- srv.ServeUnix(ctx, socket_path) }()

	client := NewUnixClient(socket_path)
	var health HealthResponse
	var err error
	for range 30 {
		health, err = client.Health(ctx)
		if err == nil && health.OK {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || !health.OK || health.DefaultProfile != "work" {
		t.Fatalf("unexpected initial health: %+v, err=%v", health, err)
	}

	cmd_res, err := client.SendCommand(ctx, engine.Command{
		Action: "send_prompt",
		Prompt: "ping",
	})
	if err != nil || !cmd_res.OK || len(cmd_res.State.Session.Entries) != 2 {
		t.Fatalf("send_prompt command failed: %+v, err=%v", cmd_res, err)
	}

	snap, err := client.State(ctx)
	if err != nil || snap.Session.Entries[1].Content != "hello from daemon" {
		t.Fatalf("unexpected state snapshot: %+v, err=%v", snap, err)
	}

	events_resp, err := client.Events(ctx)
	if err != nil {
		t.Fatalf("GET /events failed: %v", err)
	}
	if !hasEventKind(events_resp.Events, "turn_end") {
		t.Fatalf("expected turn_end event, got %+v", events_resp.Events)
	}

	cancel()
	if err := <-err_ch; err != nil {
		t.Fatalf("ServeUnix returned error: %v", err)
	}
}

func hasEventKind(events []engine.EventRecord, kind string) bool {
	for _, event := range events {
		if event.Kind == kind {
			return true
		}
	}
	return false
}

// TestControlSocketServesFramesOnExistingListener mirrors how the interactive
// TUI publishes its control socket: bind first, then serve on the listener, so
// the socket exists before any frame has been recorded.
func TestControlSocketServesFramesOnExistingListener(t *testing.T) {
	socket_path := filepath.Join(t.TempDir(), "hex-tui.sock")
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	eng.RecordFrame(engine.FrameRecord{
		Sequence:         3,
		Width:            100,
		Height:           30,
		Rows:             []string{"hello", "status"},
		RowVisibleWidths: []uint32{5, 6},
		CursorRow:        2,
		CursorCol:        7,
		CursorVisible:    true,
	})

	listener, err := ListenUnix(socket_path)
	if err != nil {
		t.Fatalf("ListenUnix failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err_ch := make(chan error, 1)
	go func() { err_ch <- New(eng).ServeListener(ctx, listener) }()

	client := NewUnixClient(socket_path)
	frames_resp, err := client.Frames(ctx)
	if err != nil {
		t.Fatalf("GET /frames failed: %v", err)
	}
	if len(frames_resp.Frames) != 1 || frames_resp.Frames[0].Sequence != 3 {
		t.Fatalf("unexpected frames payload: %+v", frames_resp.Frames)
	}
	if frames_resp.Frames[0].Rows[1] != "status" || frames_resp.Frames[0].RowVisibleWidths[1] != 6 {
		t.Fatalf("unexpected frame rows: %+v", frames_resp.Frames[0])
	}

	cancel()
	if err := <-err_ch; err != nil {
		t.Fatalf("ServeListener returned error: %v", err)
	}
}

func TestFramesEmptyFromHeadlessEngine(t *testing.T) {
	socket_path := filepath.Join(t.TempDir(), "hex.sock")
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})

	listener, err := ListenUnix(socket_path)
	if err != nil {
		t.Fatalf("ListenUnix failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err_ch := make(chan error, 1)
	go func() { err_ch <- New(eng).ServeListener(ctx, listener) }()

	frames_resp, err := NewUnixClient(socket_path).Frames(ctx)
	if err != nil {
		t.Fatalf("GET /frames failed: %v", err)
	}
	if len(frames_resp.Frames) != 0 {
		t.Fatalf("expected no frames without a TUI, got %+v", frames_resp.Frames)
	}

	cancel()
	if err := <-err_ch; err != nil {
		t.Fatalf("ServeListener returned error: %v", err)
	}
}

func TestValidateLoopbackAddr(t *testing.T) {
	if err := validateLoopbackAddr("127.0.0.1:8080"); err != nil {
		t.Fatalf("expected 127.0.0.1 allowed: %v", err)
	}
	if err := validateLoopbackAddr("localhost:8080"); err != nil {
		t.Fatalf("expected localhost allowed: %v", err)
	}
	if err := validateLoopbackAddr("0.0.0.0:8080"); err == nil {
		t.Fatal("expected 0.0.0.0 to be rejected")
	}
}
