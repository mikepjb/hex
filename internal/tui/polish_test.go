package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/verify"
)

func TestSlashCommandsModelSkillAndCopy(t *testing.T) {
	work_dir := t.TempDir()
	skill_dir := filepath.Join(work_dir, ".hex", "skills")
	if err := os.MkdirAll(skill_dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(skill_dir, "review.md"),
		[]byte("Review this diff carefully."),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{{
			Events: []provider.Event{
				{Kind: provider.EventTextDelta, Text: "Here:\n```go\nfmt.Println(42)\n```"},
			},
		}},
	}
	eng := engine.New(engine.Options{
		ProviderName: "google",
		ModelName:    "gemini-neon",
		WorkDir:      work_dir,
		Client:       fake,
		ModelSwitcher: func(_ string, _ string) (provider.Client, error) {
			return fake, nil
		},
	})
	if err := eng.SendPrompt(context.Background(), "show snippet"); err != nil {
		t.Fatal(err)
	}

	app := NewApp(eng, "#78a9ff")
	copied := ""
	app.SetCopyFunc(func(text string) error {
		copied = text
		return nil
	})

	app.composer.InsertString("/copy code")
	app.HandleKey(KeyEvent{Name: "enter"})
	if copied != "fmt.Println(42)" {
		t.Fatalf("expected code block copied, got %q (notice=%q)", copied, app.notice)
	}

	app.composer.InsertString("/model openai/sol")
	app.HandleKey(KeyEvent{Name: "enter"})
	if snap := eng.Snapshot(); snap.Session.Provider != "openai" || snap.Session.Model != "sol" {
		t.Fatalf("expected session model switched to openai/sol, got %+v", snap.Session)
	}

	app.composer.InsertString("/skill review")
	app.HandleKey(KeyEvent{Name: "enter"})
	if app.composer.Value() != "Review this diff carefully." {
		t.Fatalf("expected skill loaded into composer, got %q", app.composer.Value())
	}
}

func TestAtFileMentionPickerAndTabCompletion(t *testing.T) {
	work_dir := t.TempDir()
	for _, rel := range []string{"cmd/main.go", "internal/app.go", "README.md"} {
		full := filepath.Join(work_dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna", WorkDir: work_dir})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 30)

	app.composer.InsertString("check @main")
	_, frame := app.RenderFrame()
	has_popup := false
	for _, rect := range frame.Rects {
		if rect.Name == "popup" {
			has_popup = true
		}
	}
	if !has_popup {
		t.Fatalf("expected popup rect in LayoutFrame for @ mention: %+v", frame.Rects)
	}

	app.HandleKey(KeyEvent{Name: "tab"})
	if app.composer.Value() != "check @cmd/main.go " {
		t.Fatalf("expected tab-completed file mention, got %q", app.composer.Value())
	}
}

func TestMouseDragHighlightCopyAndSGRParsing(t *testing.T) {
	events := parseInputBytes([]byte("\x1b[<0;3;1M\x1b[<0;10;1m\x1b[<64;1;1M"))
	if len(events) != 3 || events[0].Mouse.Kind != "press" ||
		events[1].Mouse.Kind != "release" || events[2].Mouse.Kind != "wheel_up" {
		t.Fatalf("unexpected parsed mouse events: %+v", events)
	}

	ev := provider.Event{Kind: provider.EventTextDelta, Text: "highlight target text"}
	fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{{Events: []provider.Event{ev}}},
	}
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna", Client: fake})
	if err := eng.SendPrompt(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 20)
	copied := ""
	app.SetCopyFunc(func(text string) error {
		copied = text
		return nil
	})
	app.RenderFrame()

	// Drag across row 2 where assistant reply sits.
	app.HandleMouse(MouseEvent{Kind: "press", Col: 1, Row: 2})
	app.HandleMouse(MouseEvent{Kind: "release", Col: 22, Row: 2})
	if !strings.Contains(copied, "highlight target") {
		t.Fatalf("expected dragged text copied, got %q (plain=%q)", copied, app.last_plain[2])
	}
}

func TestSlashVerifyRunsVerifier(t *testing.T) {
	eng := engine.New(engine.Options{
		ProviderName: "fake",
		ModelName:    "luna",
		WorkDir:      t.TempDir(),
		Verifier: func(_ context.Context, _ string) (verify.Report, error) {
			return verify.Report{
				AddedNonBlankLines: 3,
				Diagnostics: []verify.Diagnostic{{
					Path:      "a.go",
					LineStart: 1,
					Column:    1,
					Rule:      "diff-additions-max",
					Message:   "too many lines",
				}},
			}, nil
		},
	})
	app := NewApp(eng, "#78a9ff")
	app.composer.InsertString("/verify")
	app.HandleKey(KeyEvent{Name: "enter"})
	if !strings.Contains(app.notice, "diff-additions-max") {
		t.Fatalf("expected verify diagnostics in notice, got %q", app.notice)
	}
}

// /skill must find a user-wide skill in the config dir Hex actually uses:
// $XDG_CONFIG_HOME/hex/skills when set, ~/.config/hex/skills otherwise.
func TestSkillLoadsFromXDGConfigDir(t *testing.T) {
	work_dir := t.TempDir()
	xdg_dir := t.TempDir()
	skill_dir := filepath.Join(xdg_dir, "hex", "skills")
	if err := os.MkdirAll(skill_dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(skill_dir, "review.md"),
		[]byte("Review from the config dir."),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg_dir)

	eng := engine.New(engine.Options{
		ProviderName: "google",
		ModelName:    "gemini-neon",
		WorkDir:      work_dir,
		Client:       &provider.FakeClient{},
	})
	app := NewApp(eng, "#78a9ff")
	app.composer.InsertString("/skill review")
	app.HandleKey(KeyEvent{Name: "enter"})
	if got := app.composer.Value(); got != "Review from the config dir." {
		t.Fatalf("expected skill from XDG config dir, got %q (notice=%q)", got, app.notice)
	}
}
