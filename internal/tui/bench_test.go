package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"hex/internal/engine"
)

// The benchmarks below measure one rendered frame at a fixed terminal size as
// the conversation grows, which is the shape of the reported slowdown: every
// keystroke and every streamed token repaints the whole transcript.
//
// Run with:
//
//	go test ./internal/tui -run '^$' -bench Benchmark -benchtime 20x
//
// Point HEX_BENCH_SESSION at a session JSON under
// <data_dir>/sessions to replay a real transcript through
// BenchmarkFrameRealSession.
const (
	bench_width   int = 120
	bench_height  int = 40
	bench_chat_in int = bench_width - 2*chat_margin_cols
)

// bench_prose is a realistic assistant turn: paragraphs, inline code, a list,
// long enough that the wrap path is exercised rather than skipped.
const bench_prose = "The renderer walks every entry in the transcript on each " +
	"frame. It splits the markdown into lines, styles inline `code` spans, " +
	"wraps prose to the viewport width, and then pushes the result through " +
	"fitVisible before the rows reach the terminal differ.\n\n" +
	"- one bullet with `inline code` in it\n" +
	"- a second bullet long enough to wrap past the viewport width\n\n" +
	"The **fast path** only helps when the cache hits, and the cache key is " +
	"the whole block text, so a streaming block misses on every token."

const bench_code = "```go\n" +
	"func (app *App) renderTranscriptLines(snap engine.StateSnapshot, w int) []string {\n" +
	"\tlines, _ := app.appendEntryLines(snap.Session.Entries, w)\n" +
	"\treturn lines\n" +
	"}\n" +
	"```"

const bench_diff = "diff --git a/x.go b/x.go\n" +
	"--- a/x.go\n+++ b/x.go\n@@ -1,4 +1,4 @@\n" +
	" context line\n-removed line\n+added line\n context line\n" +
	"@@ -20,4 +20,4 @@\n context\n-older\n+newer\n context\n"

// bench_tableRows builds a pipe table of the given body row count.
func bench_tableRows(rows int) string {
	var b strings.Builder
	b.WriteString("| a | b | c | d |\n| --- | --- | --- | --- |\n")
	for row := range rows {
		fmt.Fprintf(&b, "| row %d | `code %d` | a longer cell that clips | %d |\n",
			row, row, row)
	}
	return b.String()
}

// benchEntries builds a transcript of n entries in the mix a long session has:
// assistant prose, tool calls with diffs, code fences, tables and verify
// reports.
func benchEntries(n int) []engine.Entry {
	base := time.Now().UTC().Add(-time.Hour)
	entries := make([]engine.Entry, 0, n)
	for index := range n {
		stamp := base.Add(time.Duration(index) * time.Second)
		entry := engine.Entry{Timestamp: stamp}
		switch index % 6 {
		case 0:
			entry.Kind = engine.EntryUser
			entry.Content = fmt.Sprintf("prompt %d: look at the renderer again", index)
		case 1:
			entry.Kind = engine.EntryAssistant
			entry.Content = fmt.Sprintf("turn %d\n\n%s", index, bench_prose)
		case 2:
			entry.Kind = engine.EntryTool
			entry.Summary = fmt.Sprintf("edit internal/tui/app.go (%d)", index)
			entry.Content = strings.Repeat("tool output line\n", 12)
			entry.Diff = bench_diff
		case 3:
			entry.Kind = engine.EntryAssistant
			entry.Content = fmt.Sprintf("turn %d\n\n%s", index, bench_code)
		case 4:
			entry.Kind = engine.EntryTool
			entry.Summary = fmt.Sprintf("write internal/tui/table.go (%d)", index)
			entry.Content = bench_tableRows(12)
		case 5:
			entry.Kind = engine.EntryVerify
			entry.Content = "verify: 2 diagnostics\n" +
				strings.Repeat("line too long (12>10)\n", 8)
		}
		entries = append(entries, entry)
	}
	return entries
}

// benchApp builds an app with the given transcript already in its session. It
// saves then loads the session so the entries reach the engine through the
// public path, without adding a test hook to the engine.
func benchApp(b testing.TB, entries []engine.Entry) *App {
	b.Helper()
	if len(entries) > 0 {
		store := engine.NewSessionStore(b.TempDir())
		session := engine.Session{ID: "bench", Title: "bench", Entries: entries}
		if err := store.Save(session); err != nil {
			b.Fatalf("save bench session: %v", err)
		}
		eng := engine.New(engine.Options{
			ProviderName: "fake", ModelName: "luna", WorkDir: "/tmp", Store: store,
		})
		_, err := eng.DispatchCommand(context.Background(), engine.Command{
			Action: "load_session", SessionID: "bench",
		})
		if err != nil {
			b.Fatalf("load bench session: %v", err)
		}
		if got := len(eng.Snapshot().Session.Entries); got != len(entries) {
			b.Fatalf("bench transcript has %d entries, want %d", got, len(entries))
		}
		app := NewApp(eng, "#78a9ff")
		app.SetSize(bench_width, bench_height)
		return app
	}
	app := NewApp(engine.New(engine.Options{ProviderName: "fake"}), "#78a9ff")
	app.SetSize(bench_width, bench_height)
	return app
}

// BenchmarkFrameTranscript is the headline number: one rendered frame against a
// transcript of n entries, with no streaming text appended. Caches are warmed
// first so the number is the steady state a typing user actually sees.
func BenchmarkFrameTranscript(b *testing.B) {
	for _, n := range []int{10, 50, 100, 200, 400, 800} {
		app := benchApp(b, benchEntries(n))
		app.RenderRows()
		b.Run(fmt.Sprintf("entries=%d", n), func(b *testing.B) {
			for range b.N {
				app.RenderRows()
			}
		})
	}
}

// BenchmarkFrameTranscriptExpanded is the same frame with every tool result and
// subagent block expanded (Ctrl+X), which is what a user browsing a long
// session does.
func BenchmarkFrameTranscriptExpanded(b *testing.B) {
	for _, n := range []int{100, 400} {
		app := benchApp(b, benchEntries(n))
		app.toggleAllDetails()
		app.RenderRows()
		b.Run(fmt.Sprintf("entries=%d", n), func(b *testing.B) {
			for range b.N {
				app.RenderRows()
			}
		})
	}
}

// BenchmarkFrameKeystroke measures the composer path a keystroke takes: the
// input is handled and the frame redrawn, with the transcript unchanged.
func BenchmarkFrameKeystroke(b *testing.B) {
	for _, n := range []int{100, 400} {
		app := benchApp(b, benchEntries(n))
		app.RenderRows()
		b.Run(fmt.Sprintf("entries=%d", n), func(b *testing.B) {
			for iter := range b.N {
				app.HandleKey(KeyEvent{Name: "a", Rune: 'a' + rune(iter%26)})
				app.RenderRows()
			}
		})
	}
}

// BenchmarkRenderTranscriptLines isolates the transcript render from the
// snapshot clone, the row fitting and the terminal patch, so a regression can
// be attributed to the right layer.
func BenchmarkRenderTranscriptLines(b *testing.B) {
	for _, n := range []int{100, 400} {
		app := benchApp(b, benchEntries(n))
		snap := app.engine.Snapshot()
		b.Run(fmt.Sprintf("entries=%d", n), func(b *testing.B) {
			for range b.N {
				app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
			}
		})
	}
}

// BenchmarkRenderLiveBlock measures the streaming reply's markdown block. The
// live block is a new string on every token, so its cache key misses every
// time and the whole block re-renders per frame.
func BenchmarkRenderLiveBlock(b *testing.B) {
	live := []struct {
		name string
		body string
	}{
		{name: "prose", body: bench_prose},
		{name: "code", body: bench_code},
		{name: "table12", body: bench_tableRows(12)},
		{name: "table64", body: bench_tableRows(64)},
		{name: "prose_x8", body: strings.Repeat(bench_prose+"\n\n", 8)},
	}
	app := benchApp(b, nil)
	for _, item := range live {
		b.Run(item.name, func(b *testing.B) {
			for iter := range b.N {
				// Every iteration appends a token, exactly like streaming does.
				app.markdown.RenderLive(item.body+strings.Repeat(".", iter%64), bench_chat_in)
			}
		})
	}
}

// BenchmarkParseTable measures the table block scanner directly.
func BenchmarkParseTable(b *testing.B) {
	for _, rows := range []int{4, 24, 64} {
		lines := strings.Split(strings.TrimRight(bench_tableRows(rows), "\n"), "\n")
		b.Run(fmt.Sprintf("rows=%d", rows), func(b *testing.B) {
			for range b.N {
				parseTable(lines, 0)
			}
		})
	}
}

// BenchmarkRenderDiffLines measures diff rendering. RenderDiffLines is called
// once per diff-bearing transcript entry per frame and renders the whole diff
// even though the caller keeps only a handful of rows, and pickDiffLexer calls
// chroma's lexers.Match, which compiles every lexer on each call.
func BenchmarkRenderDiffLines(b *testing.B) {
	palette := PaletteFor("#78a9ff")
	for _, lines := range []int{8, 64, 256} {
		diff := strings.Repeat(" context line\n-removed line\n+added line\n", lines/3)
		b.Run(fmt.Sprintf("lines=%d", lines), func(b *testing.B) {
			for range b.N {
				RenderDiffLines(diff, bench_chat_in, palette)
			}
		})
	}
}

// BenchmarkSnapshot measures the per-frame engine snapshot, which clones the
// whole entry slice on every call whether or not anything changed. RenderRows,
// CursorPosition and recordFrame each take one, so a frame takes several.
func BenchmarkSnapshot(b *testing.B) {
	for _, n := range []int{100, 400, 1600} {
		eng := benchApp(b, benchEntries(n)).engine
		b.Run(fmt.Sprintf("entries=%d", n), func(b *testing.B) {
			for range b.N {
				eng.Snapshot()
			}
		})
	}
}

// BenchmarkFitVisibleRows measures the per-row fit on a screen of already
// rendered rows, isolated from markdown rendering.
func BenchmarkFitVisibleRows(b *testing.B) {
	palette := PaletteFor("#78a9ff")
	lines := make([]string, bench_height)
	for index := range lines {
		lines[index] = fgText(palette.Text, strings.Repeat("styled transcript row ", 8))
	}
	b.Run("rows=40", func(b *testing.B) {
		for range b.N {
			for _, line := range lines {
				fitVisible(" "+line+" ", bench_width)
			}
		}
	})
}

// BenchmarkFrameRealSession replays a real session JSON named by
// HEX_BENCH_SESSION, frame by frame: the reported case.
func BenchmarkFrameRealSession(b *testing.B) {
	path := os.Getenv("HEX_BENCH_SESSION")
	if path == "" {
		b.Skip("HEX_BENCH_SESSION not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		b.Fatalf("read bench session: %v", err)
	}
	var session engine.Session
	if err := json.Unmarshal(raw, &session); err != nil {
		b.Fatalf("decode bench session: %v", err)
	}
	b.Logf("real session: %d entries", len(session.Entries))
	app := benchApp(b, session.Entries)
	app.RenderRows()
	b.Run("warm", func(b *testing.B) {
		for range b.N {
			app.RenderRows()
		}
	})
	b.Run("keystroke", func(b *testing.B) {
		for iter := range b.N {
			app.HandleKey(KeyEvent{Name: "a", Rune: 'a' + rune(iter%26)})
			app.RenderRows()
		}
	})
	b.Run("live_block", func(b *testing.B) {
		snap := app.engine.Snapshot()
		for iter := range b.N {
			snap.LiveContent = bench_prose + strings.Repeat(".", iter%128)
			app.renderTranscriptLinesWithMeta(snap, bench_chat_in)
		}
	})
}
