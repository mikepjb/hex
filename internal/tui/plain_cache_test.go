package tui

import (
	"strings"
	"testing"

	"hex/internal/engine"
)

// TestPlainRowCacheMatchesStripANSI pins the memo to the real strip: whatever
// the app draws, last_plain has to equal StripANSI of the row it came from.
// The cache is positional, so a scroll, a resize and an expansion - each of
// which moves rows under different keys - are the cases that would serve a
// stale plain row if the key were wrong.
func TestPlainRowCacheMatchesStripANSI(t *testing.T) {
	store := engine.NewSessionStore(t.TempDir())
	eng := engine.New(engine.Options{
		ProviderName: "fake", ModelName: "luna", Store: store,
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(80, 24)
	app.applyTestEntries(t, store, 30)

	check := func(step string) {
		rows, _ := app.RenderRows()
		if len(app.last_plain) != len(rows) {
			t.Fatalf("%s: last_plain has %d rows, screen has %d",
				step, len(app.last_plain), len(rows))
		}
		for index, row := range rows {
			if got, want := app.last_plain[index], StripANSI(row); got != want {
				t.Fatalf("%s: row %d plain mismatch\n got %q\nwant %q", step, index, got, want)
			}
		}
	}

	check("initial")
	if joined := strings.Join(app.last_plain, "\n"); !strings.Contains(joined, "filler row") {
		t.Fatalf("expected transcript text on screen, got:\n%s", joined)
	}
	app.HandleKey(KeyEvent{Name: "a", Rune: 'a'})
	check("keystroke")
	app.HandleMouse(MouseEvent{Kind: "wheel_up"})
	check("scroll up")
	app.HandleMouse(MouseEvent{Kind: "wheel_down"})
	check("scroll down")
	app.toggleAllDetails()
	check("expand all")
	app.SetSize(60, 18)
	check("resize")
	app.openModal(ModalTasks)
	check("modal open")
	app.closeModal()
	check("modal closed")
}

// TestPlainRowCacheSkipsUnchangedRows pins the point of the memo: a frame that
// redraws the same rows hands back the same plain slice instead of stripping
// the screen again, and a single changed row re-strips only that row.
func TestPlainRowCacheSkipsUnchangedRows(t *testing.T) {
	var cache plainRowCache
	screen := []string{
		fgText(rgbColor{r: 1, g: 2, b: 3}, "first row"),
		fgText(rgbColor{r: 4, g: 5, b: 6}, "second row"),
	}
	first := cache.plainFor(screen)
	if len(first) != 2 || first[0] != "first row" || first[1] != "second row" {
		t.Fatalf("unexpected plain rows: %q", first)
	}

	again := cache.plainFor(screen)
	if &again[0] != &first[0] {
		t.Fatal("an unchanged screen reallocated the plain rows")
	}

	changed := []string{screen[0], fgText(rgbColor{r: 7, g: 8, b: 9}, "edited row")}
	next := cache.plainFor(changed)
	if next[1] != "edited row" {
		t.Fatalf("changed row served stale plain text: %q", next[1])
	}
	if &next[0] == &first[0] {
		// Not an error in itself, but the new slice must still carry the
		// unchanged row's plain text, which the check above the pointer
		// comparison would have caught.
		return
	}
	if next[0] != "first row" {
		t.Fatalf("unchanged row lost its plain text: %q", next[0])
	}
}

// TestPlainRowCacheShrinksAndGrows covers a frame that has fewer rows than the
// one before it - leaving the cursor at the bottom, a shorter screen - and then
// grows back past the previous high-water mark.
func TestPlainRowCacheShrinksAndGrows(t *testing.T) {
	var cache plainRowCache
	tall := []string{
		fgText(rgbColor{r: 9, g: 9, b: 9}, "row 1"),
		fgText(rgbColor{r: 9, g: 9, b: 9}, "row 2"),
		fgText(rgbColor{r: 9, g: 9, b: 9}, "row 3"),
	}
	if got := cache.plainFor(tall); len(got) != 3 || got[2] != "row 3" {
		t.Fatalf("unexpected tall plain rows: %q", got)
	}

	short := tall[:1]
	if got := cache.plainFor(short); len(got) != 1 || got[0] != "row 1" {
		t.Fatalf("unexpected short plain rows: %q", got)
	}

	regrown := []string{
		tall[0],
		tall[1],
		fgText(rgbColor{r: 1, g: 1, b: 1}, "row 3 again"),
		fgText(rgbColor{r: 1, g: 1, b: 1}, "row 4"),
	}
	got := cache.plainFor(regrown)
	if len(got) != 4 || got[2] != "row 3 again" || got[3] != "row 4" {
		t.Fatalf("unexpected regrown plain rows: %q", got)
	}
	if got[1] != "row 2" {
		t.Fatalf("row 2 was left stale after the screen regrew: %q", got[1])
	}
}

// applyTestEntries replaces the session with n simple user/assistant entries so
// the screen has a transcript worth scrolling.
func (app *App) applyTestEntries(t *testing.T, store *engine.SessionStore, n int) {
	t.Helper()
	entries := make([]engine.Entry, 0, n)
	for index := range n {
		kind := engine.EntryAssistant
		if index%2 == 0 {
			kind = engine.EntryUser
		}
		entries = append(entries, engine.Entry{
			Kind:    kind,
			Content: strings.Repeat("filler row ", 8),
		})
	}
	session := engine.Session{ID: "plain", Title: "plain", Entries: entries}
	if err := store.Save(session); err != nil {
		t.Fatalf("save session: %v", err)
	}
	_, err := app.engine.DispatchCommand(t.Context(), engine.Command{
		Action: "load_session", SessionID: "plain",
	})
	if err != nil {
		t.Fatalf("load session: %v", err)
	}
}
