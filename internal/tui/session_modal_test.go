package tui

import (
	"strings"
	"testing"
	"time"

	"hex/internal/engine"
	"hex/internal/provider"
)

func sessionPickerApp(t *testing.T, saved []engine.Session) *App {
	t.Helper()
	store := engine.NewSessionStore(t.TempDir())
	for _, session := range saved {
		if err := store.Save(session); err != nil {
			t.Fatal(err)
		}
	}
	eng := engine.New(engine.Options{
		ProviderName: "hyper",
		ModelName:    "prism-flash",
		WorkDir:      t.TempDir(),
		Store:        store,
		ModelSwitcher: func(_ string, _ string) (provider.Client, error) {
			return &provider.FakeClient{}, nil
		},
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(120, 30)
	return app
}

// /sessions opens the picker, the fuzzy query narrows it, and Enter restores
// the chosen transcript without leaving the modal on screen.
func TestSessionsModalFiltersAndRestores(t *testing.T) {
	now := time.Now().UTC()
	saved := []engine.Session{
		{
			ID: "aaa111", Title: "fix the parser", Provider: "hyper", Model: "prism-flash",
			WorkDir: t.TempDir(), UpdatedAt: now.Add(-2 * time.Hour),
			Entries: []engine.Entry{{Kind: engine.EntryUser, Content: "old prompt"}},
		},
		{
			ID: "bbb222", Title: "add session restore", Provider: "openai", Model: "luna",
			WorkDir: t.TempDir(), UpdatedAt: now.Add(-time.Minute),
			Entries: []engine.Entry{{Kind: engine.EntryUser, Content: "newer prompt"}},
		},
	}
	app := sessionPickerApp(t, saved)

	app.executeSlashCommand("/sessions")
	if app.engine.ActiveModal() != ModalSessions {
		t.Fatalf("expected /sessions to open the picker, got %q", app.engine.ActiveModal())
	}
	_, lines, _ := app.modalContent(app.engine.Snapshot())
	if len(lines) != 2 || !strings.Contains(lines[0], "bbb222") {
		t.Fatalf("expected the most recent session first, got %v", lines)
	}
	if !strings.Contains(lines[0], "add session restore") {
		t.Fatalf("expected the row to carry the title, got %q", lines[0])
	}
	if age := sessionAge(now.Add(-time.Hour)); age != "1h" {
		t.Fatalf("unexpected age label %q", age)
	}

	// The query matches a title word, not just the id.
	app.modal_filter.InsertString("parser")
	visible := app.visibleSessionOptions()
	if len(visible) != 1 || visible[0].ID != "aaa111" {
		t.Fatalf("expected the title match to winnow the list, got %+v", visible)
	}

	app.HandleKey(KeyEvent{Name: "enter"})
	snap := app.engine.Snapshot()
	if snap.ActiveModal != "" {
		t.Fatalf("expected the modal to close after restore, got %q", snap.ActiveModal)
	}
	if snap.Session.ID != "aaa111" || len(snap.Session.Entries) != 1 ||
		snap.Session.Entries[0].Content != "old prompt" {
		t.Fatalf("expected the aaa111 transcript restored, got %+v", snap.Session)
	}
}

// /load on its own is the picker too: the id is the thing nobody has to hand.
func TestLoadWithoutIDOpensPicker(t *testing.T) {
	app := sessionPickerApp(t, nil)
	app.executeSlashCommand("/load")
	if app.engine.ActiveModal() != ModalSessions {
		t.Fatalf("expected /load with no id to open the picker, got %q", app.engine.ActiveModal())
	}
	_, lines, _ := app.modalContent(app.engine.Snapshot())
	if len(lines) != 1 || !strings.Contains(lines[0], "No saved sessions") {
		t.Fatalf("expected an empty-store message, got %v", lines)
	}
}
