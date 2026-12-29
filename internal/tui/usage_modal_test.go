package tui

import (
	"strings"
	"testing"
	"time"

	"hex/internal/engine"
	"hex/internal/usage"
)

func usageModalApp(t *testing.T) *App {
	t.Helper()
	eng := engine.New(engine.Options{
		ProviderName: "hyper",
		ModelName:    "prism-flash",
		WorkDir:      t.TempDir(),
	})
	app := NewApp(eng, "#78a9ff")
	app.SetSize(120, 30)
	return app
}

// /usage opens the allowance modal, and the background read lands in it. The
// fetch is a func on ModalInfo precisely so this can be a stub in a test.
func TestUsageModalShowsAllowances(t *testing.T) {
	app := usageModalApp(t)
	app.SetModalInfo(ModalInfo{
		FetchUsage: func() ([]usage.Account, error) {
			return []usage.Account{
				{
					Provider: "hyper",
					Meters: []usage.Meter{
						{Provider: "hyper", Label: "hypercredits", Left: 1234},
					},
				},
				{Provider: "acme", Problem: "not signed in"},
			}, nil
		},
	})

	app.executeSlashCommand("/usage")
	if app.engine.ActiveModal() != ModalUsage {
		t.Fatalf("expected /usage to open the usage modal, got %q", app.engine.ActiveModal())
	}
	// The fetch lands asynchronously; wait for the state it publishes.
	waitForUsage(t, app)
	title, lines, selected := app.modalContent(app.engine.Snapshot())
	if title != "Allowance & Usage" || selected != 0 {
		t.Fatalf("unexpected header %q / selection %d", title, selected)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "hyper · hypercredits: 1234 left") {
		t.Fatalf("expected the hyper balance, got:\n%s", joined)
	}
	if !strings.Contains(joined, "acme: not signed in") {
		t.Fatalf("expected the unsigned provider's line, got:\n%s", joined)
	}
	if !strings.Contains(joined, "this session:") {
		t.Fatalf("expected the session usage line, got:\n%s", joined)
	}
}

// Before the read returns the modal says it is reading, not that there is
// nothing to show: the two mean different things.
func TestUsageModalShowsLoadingBeforeFetchLands(t *testing.T) {
	app := usageModalApp(t)
	app.SetModalInfo(ModalInfo{
		FetchUsage: func() ([]usage.Account, error) { return nil, nil },
	})
	app.openModal(ModalUsage)
	_, lines, _ := app.modalContent(app.engine.Snapshot())
	if len(lines) == 0 || !strings.Contains(lines[0], "Reading allowances") {
		t.Fatalf("expected a loading line, got %v", lines)
	}
}

func TestUsageModalShowsEmptyState(t *testing.T) {
	app := usageModalApp(t)
	app.openModal(ModalUsage)
	app.setUsageState(usageModalState{Loaded: true})
	_, lines, _ := app.modalContent(app.engine.Snapshot())
	if !strings.Contains(strings.Join(lines, "\n"), "No provider publishes") {
		t.Fatalf("expected the empty-allowance line, got %v", lines)
	}
}

// A modal with no fetch wired at all is an empty list rather than a spinner
// that never resolves.
func TestUsageModalWithoutFetchIsNotLoading(t *testing.T) {
	app := usageModalApp(t)
	app.openModal(ModalUsage)
	_, lines, _ := app.modalContent(app.engine.Snapshot())
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "Reading allowances") {
		t.Fatalf("a modal with no fetch must not claim to be loading:\n%s", joined)
	}
	if !strings.Contains(joined, "No provider publishes") {
		t.Fatalf("expected the empty state, got:\n%s", joined)
	}
}

func TestSessionUsageLineRendersTokensAndCost(t *testing.T) {
	line := sessionUsageLine(engine.SessionUsage{
		TotalInputTokens:  12000,
		TotalOutputTokens: 3400,
		CostUSD:           0.42,
		ContextTokens:     9000,
		ContextWindow:     256000,
	})
	for _, want := range []string{"12.0k in", "3.4k out", "$0.42", "context 9.0k/256.0k"} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected %q in %q", want, line)
		}
	}
	bare := sessionUsageLine(engine.SessionUsage{})
	if strings.Contains(bare, "$") || strings.Contains(bare, "context") {
		t.Fatalf("a session with no cost or window must not print them: %q", bare)
	}
}

// Esc closes the modal, which is the only navigation a read-out modal has.
func TestUsageModalClosesOnEsc(t *testing.T) {
	app := usageModalApp(t)
	app.openModal(ModalUsage)
	app.handleModalKey(ModalUsage, KeyEvent{Name: "esc"})
	if app.engine.ActiveModal() != "" {
		t.Fatalf("expected esc to close the modal, got %q", app.engine.ActiveModal())
	}
}

// waitForUsage spins until the background fetch has published its state.
func waitForUsage(t *testing.T, app *App) {
	t.Helper()
	for range 200 {
		if app.usageState().Loaded {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the allowance fetch never landed")
}
