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
