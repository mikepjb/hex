package verify

import (
	"context"
	"strings"
	"testing"
)

// preflightAdapter is a check with a known name and a canned availability, so
// the probe's classification can be tested without a toolchain installed.
type preflightAdapter struct {
	name      string
	available bool
}

func (adapter *preflightAdapter) Name() string          { return adapter.name }
func (adapter *preflightAdapter) Languages() []string   { return []string{".py"} }
func (adapter *preflightAdapter) Gate() Gate            { return GateLint }
func (adapter *preflightAdapter) Available(string) bool { return adapter.available }
func (adapter *preflightAdapter) Run(
	context.Context,
	Request,
) ([]Diagnostic, error) {
	return nil, nil
}

func TestPreflightListsCoreToolsThenAdapters(t *testing.T) {
	adapters := []Adapter{
		&preflightAdapter{name: "ruff", available: true},
		&preflightAdapter{name: "ghost-check", available: false},
	}
	report := Preflight(t.TempDir(), adapters)
	if len(report.Items) != len(coreTools)+len(adapters) {
		t.Fatalf("expected the core tools and both adapters, got %+v", report.Items)
	}
	for _, tool := range coreTools {
		if indexOfItem(report, tool) < 0 {
			t.Fatalf("expected a core item named %q, got %+v", tool, report.Items)
		}
	}
	if indexOfItem(report, "ruff") < 0 || indexOfItem(report, "ghost-check") < 0 {
		t.Fatalf("expected both adapters, got %+v", report.Items)
	}
	for _, item := range report.Items[:len(coreTools)] {
		if item.Kind != KindCore {
			t.Fatalf("the first %d items are the core tools, got %+v", len(coreTools), item)
		}
	}
}

func TestPreflightMissingItemCarriesAnInstallHint(t *testing.T) {
	// A name the tool table knows gets the real instruction; one it does not
	// gets a generic one rather than a silent blank.
	report := Preflight(t.TempDir(), []Adapter{
		&preflightAdapter{name: "ruff", available: false},
		&preflightAdapter{name: "made-up", available: false},
	})
	missing := report.Missing()
	if len(missing) != 2 {
		t.Fatalf("expected both checks missing, got %+v", missing)
	}
	ruff := itemByName(report, "ruff")
	if !strings.Contains(ruff.Hint, "ruff") {
		t.Fatalf("expected a named install hint, got %q", ruff.Hint)
	}
	made_up := itemByName(report, "made-up")
	if !strings.Contains(made_up.Hint, "made-up") ||
		!strings.Contains(made_up.Hint, "verify.adapters") {
		t.Fatalf("expected a generic hint naming the tool and the toggle, got %q",
			made_up.Hint)
	}
	// A present check needs no hint: there is nothing to tell the user.
	present := Preflight(t.TempDir(), []Adapter{
		&preflightAdapter{name: "ruff", available: true},
	})
	if got := itemByName(present, "ruff"); got.Hint != "" {
		t.Fatalf("a present check must not carry a hint, got %q", got.Hint)
	}
	if !present.Complete() {
		t.Fatalf("a report whose only adapter is present is complete: %+v", present.Items)
	}
}

func TestPreflightAsksTheAdapterNotJustPath(t *testing.T) {
	// google-java-format needs a jar as well as a JVM, and jdtls needs an
	// install tree. Both answer that themselves through Available, so the probe
	// must not second-guess them with a binary lookup.
	report := Preflight(t.TempDir(), []Adapter{
		&JavaFmtAdapter{},
		&lspAdapter{server: lspServer{Name: "jdtls", Launch: jdtlsLaunch}},
		&lspAdapter{server: lspServer{Name: "gopls", Command: "gopls"}},
	})
	for _, name := range []string{"google-java-format", "jdtls", "gopls"} {
		item := itemByName(report, name)
		if item.Kind != KindAdapter {
			t.Fatalf("%s must be classified as an adapter check, got %+v", name, item)
		}
	}
	text := report.FormatText()
	for _, name := range []string{"google-java-format", "jdtls", "gopls"} {
		if !strings.Contains(text, name) {
			t.Fatalf("the listing must name every check, missing %q:\n%s", name, text)
		}
	}
}

func TestPreflightUnknownServerHintsItsOwnCommand(t *testing.T) {
	// A server added through lsp: names itself after its command, so the hint
	// tells the user what to install even though Hex ships no entry for it.
	report := Preflight(t.TempDir(), []Adapter{
		&lspAdapter{server: lspServer{Name: "pyright", Command: "pyright"}},
	})
	item := itemByName(report, "pyright")
	if !strings.Contains(item.Hint, "pyright") {
		t.Fatalf("expected the hint to name the command, got %q", item.Hint)
	}
}

func TestPreflightSortsMissingFirst(t *testing.T) {
	report := Preflight(t.TempDir(), []Adapter{
		&preflightAdapter{name: "biome", available: true},
		&preflightAdapter{name: "ruff", available: false},
	})
	sorted := report.SortedByPresence()
	if sorted[0].Name == "biome" {
		t.Fatalf("the missing check must lead the listing, got %+v", sorted)
	}
	// The report's own order is unchanged: the sort is for display.
	if report.Items[len(coreTools)].Name != "biome" {
		t.Fatalf("Preflight must keep the caller's adapter order, got %+v", report.Items)
	}
}

func TestPreflightTextSaysWhatIsIncomplete(t *testing.T) {
	report := Preflight(t.TempDir(), []Adapter{
		&preflightAdapter{name: "ruff", available: false},
	})
	text := report.FormatText()
	if !strings.Contains(text, "install:") {
		t.Fatalf("expected an install line for the missing check:\n%s", text)
	}
	if !strings.Contains(text, "Skipped") {
		t.Fatalf("expected the text to say what the gap means for hex verify:\n%s", text)
	}
	if !strings.Contains(text, ".py") {
		t.Fatalf("expected the listing to show what the check covers:\n%s", text)
	}
	complete := Preflight(t.TempDir(), []Adapter{
		&preflightAdapter{name: "ruff", available: true},
	})
	if !strings.Contains(complete.FormatText(), "every check has its tool") {
		t.Fatalf("a complete probe should say so:\n%s", complete.FormatText())
	}
}

// indexOfItem finds a probe result by name, or -1.
func indexOfItem(report PreflightReport, name string) int {
	for index, item := range report.Items {
		if item.Name == name {
			return index
		}
	}
	return -1
}

func itemByName(report PreflightReport, name string) PreflightItem {
	if index := indexOfItem(report, name); index >= 0 {
		return report.Items[index]
	}
	return PreflightItem{}
}
