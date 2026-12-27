package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestToolOutputSpill(t *testing.T) {
	store := NewSessionStore(t.TempDir())
	output := "start" + strings.Repeat("🦀", int(tool_output_inline_bytes_max)/4) + "end"
	preview := boundToolOutput(store, "session", output)
	if int64(len(preview)) > tool_output_preview_bytes_max || !utf8.ValidString(preview) ||
		!strings.HasPrefix(preview, "start") || !strings.HasSuffix(preview, "end") {
		t.Fatal("expected a bounded UTF-8 head and tail")
	}
	paths, err := filepath.Glob(filepath.Join(store.dir, "tool-output", "session", "*.txt"))
	if err != nil || len(paths) != 1 || !strings.Contains(preview, paths[0]) {
		t.Fatalf("expected preview to reference one spill file; got %v, %v", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil || string(data) != output {
		t.Fatalf("spill did not preserve output: %v", err)
	}
	if got := boundToolOutput(store, "session", "short"); got != "short" {
		t.Fatalf("short output changed: %q", got)
	}
}

// TestSanitizeToolPreviewDropsEscapeSequences: a command writes whatever bytes
// it likes, so its streaming tail can carry escape sequences that would move
// the cursor or repaint cells the renderer already counted.
func TestSanitizeToolPreviewDropsEscapeSequences(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"sgr colour", "\x1b[31mred\x1b[0m", "red"},
		{"cursor move", "ok\x1b[2A\x1b[Kdone", "okdone"},
		{"osc title", "a\x1b]0;evil title\ab", "ab"},
		{"osc string terminated", "a\x1b]0;title\x1b\\b", "ab"},
		{"lone esc", "a\x1b", "a"},
		{"bell and backspace", "a\ab\bc", "abc"},
		{"progress bar rewrite", "10%\r20%\r30%", "10%\n20%\n30%"},
		{"crlf kept as one break", "a\r\nb", "a\nb"},
		{"c1 control", "a\u0085b", "ab"},
		{"newline and tab kept", "a\n\tb", "a\n\tb"},
	}
	for _, test_case := range cases {
		if got := sanitizeToolPreview(test_case.in); got != test_case.want {
			t.Fatalf("%s: want %q, got %q", test_case.name, test_case.want, got)
		}
	}
}
