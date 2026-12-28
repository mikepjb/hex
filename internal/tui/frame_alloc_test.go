package tui

import "testing"

// TestWarmFrameAllocationsDoNotGrowWithTranscript is the regression gate for
// the frame path.
//
// The frame is cached per entry, so a warm redraw is not supposed to touch the
// transcript at all beyond comparing each entry it came from. What regressed
// silently before - twice - was work that was per *entry* rather than per
// changed entry: an expansion key built for every tool row, a whole-transcript
// row copy, a strip of every screen row. None of those moved the correctness
// tests, and the timing benchmarks only showed up in a noise band.
//
// Allocations are the signal that catches it: they scale with the number of
// entries a frame walks, so a per-entry allocation shows up as a slope between
// two transcript lengths, and it is stable run to run in a way a microsecond
// reading on a shared machine is not.
func TestWarmFrameAllocationsDoNotGrowWithTranscript(t *testing.T) {
	short := benchApp(t, benchEntries(100))
	short.RenderRows()
	long := benchApp(t, benchEntries(800))
	long.RenderRows()

	// 100 vs 800 entries is an 8x longer transcript. A frame that allocates per
	// entry grows by roughly 700 between the two; the budget leaves room for the
	// handful of allocations a screen's worth of rows still costs.
	per_entry_budget := 0.25
	short_allocs := testing.AllocsPerRun(10, func() { short.RenderRows() })
	long_allocs := testing.AllocsPerRun(10, func() { long.RenderRows() })
	allowed := short_allocs + per_entry_budget*700
	if long_allocs > allowed {
		t.Fatalf("a warm frame allocates with transcript length: "+
			"%.0f allocations at 100 entries, %.0f at 800 (budget %.0f)",
			short_allocs, long_allocs, allowed)
	}
}

// TestKeystrokeAllocationsDoNotGrowWithTranscript is the same gate for the
// interactive path, where the user is typing in a long session: the key press
// itself plus the redraw it triggers.
func TestKeystrokeAllocationsDoNotGrowWithTranscript(t *testing.T) {
	short := benchApp(t, benchEntries(100))
	short.RenderRows()
	long := benchApp(t, benchEntries(800))
	long.RenderRows()

	press := func(app *App) func() {
		return func() {
			app.HandleKey(KeyEvent{Name: "a", Rune: 'a'})
			app.RenderRows()
		}
	}
	per_entry_budget := 0.25
	short_allocs := testing.AllocsPerRun(10, press(short))
	long_allocs := testing.AllocsPerRun(10, press(long))
	allowed := short_allocs + per_entry_budget*700
	if long_allocs > allowed {
		t.Fatalf("a keystroke allocates with transcript length: "+
			"%.0f allocations at 100 entries, %.0f at 800 (budget %.0f)",
			short_allocs, long_allocs, allowed)
	}
}
