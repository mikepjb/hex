package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"hex/internal/engine"
	"hex/internal/provider"
)

func TestSparkAnimSmoothCrystalCycle(t *testing.T) {
	anim := NewSparkAnim(42, "#78a9ff")
	seen_center := map[rune]bool{}
	for step := range 36 {
		out := anim.Render(time.Duration(step) * 50 * time.Millisecond)
		if visibleWidth(out) < anim_width {
			t.Fatalf("frame %d rendered too narrow: %q", step, out)
		}
		glyph, _ := anim.cell(anim_center_col)
		seen_center[glyph] = true
		anim.Advance()
	}
	if !seen_center['✦'] || !seen_center['◆'] || !seen_center['◇'] {
		t.Fatalf("expected smooth crystal glyph progression, saw %+v", seen_center)
	}
}

func TestAppLayoutStabilityAndSidebarToggle(t *testing.T) {
	eng := engine.New(engine.Options{
		ProviderName: "openai",
		ModelName:    "luna",
		WorkDir:      t.TempDir(),
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(120, 30)

	screen_a, frame_a := app.RenderFrame()
	screen_b, frame_b := app.RenderFrame()
	if len(strings.Split(screen_a, "\r\n")) != 30 || len(strings.Split(screen_b, "\r\n")) != 30 {
		t.Fatalf("expected 30 rendered rows")
	}
	if frame_a.Rects[0].Width != 120 || frame_b.Rects[0].Width != 120 {
		t.Fatalf("chat width drifted between frames: %+v vs %+v", frame_a.Rects, frame_b.Rects)
	}

	// Ctrl+O toggles sidebar and splits width cleanly without jank.
	app.HandleKey(KeyEvent{Name: "ctrl+o"})
	_, frame_side := app.RenderFrame()
	var chat_w, side_w uint32
	for _, rect := range frame_side.Rects {
		switch rect.Name {
		case "chat":
			chat_w = rect.Width
		case "sidebar":
			side_w = rect.Width
		}
	}
	if side_w != uint32(sidebar_width_default) || chat_w+side_w != 120 {
		t.Fatalf("unexpected sidebar split: chat=%d sidebar=%d", chat_w, side_w)
	}

	// Engine snapshot must expose the published layout frame for JSON self-verification.
	snap := eng.Snapshot()
	if snap.Layout == nil || snap.Layout.Sequence != frame_side.Sequence {
		t.Fatalf("engine snapshot missing latest layout frame: %+v", snap.Layout)
	}
}

func TestAppThinkingMarginToolSummaryDiffAndStatusStats(t *testing.T) {
	fake := &provider.FakeClient{
		Turns: []provider.FakeTurn{{
			Events: []provider.Event{
				{Kind: provider.EventThinkingDelta, Text: "considering edge cases"},
				{Kind: provider.EventTextDelta, Text: "Here is `code` and **bold**."},
				{Kind: provider.EventUsage, Usage: &provider.Usage{
					InputTokens: 1200, OutputTokens: 300, TotalTokens: 1500, CostUSD: 0.012,
				}},
			},
		}},
	}
	eng := engine.New(engine.Options{
		ProviderName: "openai",
		ModelName:    "luna",
		Client:       fake,
	})
	if err := eng.SendPrompt(context.Background(), "explain"); err != nil {
		t.Fatal(err)
	}

	app := NewApp(eng, "#78a9ff")
	app.SetSize(100, 28)
	screen, _ := app.RenderFrame()

	// Thinking stays in history, real token stats appear in status bar.
	if !strings.Contains(screen, "considering edge cases") {
		t.Fatal("expected thinking block retained in history")
	}
	if !strings.Contains(screen, "1.5k / 200.0k $0.012") {
		t.Fatalf("expected real token stats in status bar, screen=%q", screen)
	}

	// Diff rendering uses green/red background escape codes.
	diff := "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old := 1\n+new := 2"
	diff_lines := RenderDiffLines(diff, 60, app.palette)
	joined := strings.Join(diff_lines, "\n")
	if !strings.Contains(joined, bgSeq(app.palette.DiffAddBg)) ||
		!strings.Contains(joined, bgSeq(app.palette.DiffRemoveBg)) {
		t.Fatal("expected green and red diff background sequences")
	}
}

func TestComposerKeybindingsAndSuspend(t *testing.T) {
	eng := engine.New(engine.Options{ProviderName: "fake", ModelName: "luna"})
	app := NewApp(eng, "#78a9ff")

	for _, r := range "hello" {
		app.HandleKey(KeyEvent{Rune: r})
	}
	app.HandleKey(KeyEvent{Name: "ctrl+a"})
	app.HandleKey(KeyEvent{Rune: 'X'})
	app.HandleKey(KeyEvent{Name: "ctrl+e"})
	app.HandleKey(KeyEvent{Rune: '!'})
	if app.composer.Value() != "Xhello!" {
		t.Fatalf("expected 'Xhello!', got %q", app.composer.Value())
	}
	if action := app.HandleKey(KeyEvent{Name: "ctrl+z"}); action != ActionSuspend {
		t.Fatalf("expected ActionSuspend for ctrl+z, got %v", action)
	}
}
