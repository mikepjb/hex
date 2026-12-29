package verify

import (
	"fmt"
	"sort"
	"strings"
)

// Preflight is the read-only probe of what verification *would* run. It answers
// an environment question — which external tools are installed here — so that
// the user can fix the answer. It never starts a language server and never
// produces a Diagnostic: a missing linter is not a defect in the code, and the
// model must not be asked to install one.
//
// The reason it exists is that verification fails open. A check whose binary is
// missing becomes a Skipped note, Report.HasDiagnostics ignores that note, and
// so `hex verify` on a repo with no linters installed exits 0 and reads as a
// clean bill of health for checks that never ran.

// KindCore is a tool without which Hex's own verification cannot work at all:
// git to diff against, ripgrep to find the files that import a change.
const KindCore = "core"

// KindAdapter is one per-language check. Missing means that language goes
// unchecked every turn, silently.
const KindAdapter = "adapter"

// PreflightItem is the state of one external tool.
type PreflightItem struct {
	// Name is what the report and the config call the check, so the same
	// string appears in Report.Skipped and in verify.adapters.
	Name string `json:"name"`
	// Kind is KindCore or KindAdapter.
	Kind string `json:"kind"`
	// Present reports whether the tool could run here.
	Present bool `json:"present"`
	// Where is the resolved binary or install directory, empty when the tool
	// is missing or is not a plain binary.
	Where string `json:"where,omitempty"`
	// Hint says how to install a missing tool. It is aimed at the user, so it
	// is only ever printed by a command the user runs.
	Hint string `json:"hint,omitempty"`
	// Languages lists the file extensions the check would cover.
	Languages []string `json:"languages,omitempty"`
}

// PreflightReport is one probe's result for one directory.
type PreflightReport struct {
	WorkDir string          `json:"work_dir"`
	Items   []PreflightItem `json:"items"`
}

// adapterTools maps a check's name to the tool it needs. The map is keyed by
// adapter name rather than carried by the Adapter interface because one check
// needs a jar and a JDK instead of a binary, and a language server needs an
// install directory; an interface method returning one string would have to
// lie about at least one of them.
var adapterTools = map[string]string{
	"biome":                      "biome",
	"gofmt":                      "gofmt",
	"go vet":                     "go",
	"zig fmt":                    "zig",
	"zig ast-check":              "zig",
	"google-java-format":         "google-java-format",
	"ruff":                       "ruff",
	"py_compile":                 "python3",
	"typescript-language-server": "typescript-language-server",
	"jdtls":                      "jdtls",
}

// toolHints is how to install each tool Hex probes for. Kept to one line each:
// the point is a pointer, not a manual.
var toolHints = map[string]string{
	"biome": "npm install -g @biomejs/biome, or add it to the project's dev dependencies",
	"gofmt": "install the Go toolchain, https://go.dev/dl (gofmt ships with it)",
	"go":    "install the Go toolchain, https://go.dev/dl",
	"zig":   "install Zig, https://ziglang.org/download",
	"google-java-format": "fetch google-java-format-<version>-all-deps.jar and point " +
		"verify.java_format_jar at it (also needs java on PATH)",
	"java":                       "install a JDK",
	"ruff":                       "pipx install ruff, uv tool install ruff, or brew install ruff",
	"python3":                    "install Python 3",
	"typescript-language-server": "npm install -g typescript-language-server typescript",
	"jdtls": "unpack jdt-language-server from download.eclipse.org/jdtls and point " +
		"lsp.jdtls.home at it (also needs JDK 21 or newer)",
	"rg":  "install ripgrep — Hex finds the files that import a change with rg",
	"git": "install git — verification is diff-scoped, so there is nothing to check without it",
}

// hintFor is the install hint for one tool, generic when the tool is one Hex
// has no opinion about.
func hintFor(tool string) string {
	if hint, ok := toolHints[tool]; ok {
		return hint
	}
	return "install " + tool + ", or disable the check with verify.adapters"
}

// Preflight probes the directory every check would run in. The adapters are
// passed in rather than read from the default set so that a caller sees exactly
// the set a Verify call would use — a check the project disabled through
// verify.adapters is not missing, it is off.
func Preflight(work_dir string, adapters []Adapter) PreflightReport {
	report := PreflightReport{WorkDir: work_dir}
	for _, tool := range coreTools {
		report.Items = append(report.Items, coreItem(tool, work_dir))
	}
	for _, adapter := range adapters {
		report.Items = append(report.Items, adapterItem(adapter, work_dir))
	}
	return report
}

// coreTools are the binaries Hex itself shells out to.
var coreTools = []string{"git", "rg"}

// coreItem probes one of them.
func coreItem(tool string, work_dir string) PreflightItem {
	found := probeBinary(work_dir, tool)
	return PreflightItem{
		Name:    tool,
		Kind:    KindCore,
		Present: found != "",
		Where:   found,
		Hint:    hintFor(tool),
	}
}

// adapterItem asks the adapter itself whether it could run, so a check with a
// multi-part requirement — a jar plus a JVM, a server plus an install tree —
// reports what it actually needs rather than what a PATH lookup finds.
func adapterItem(adapter Adapter, work_dir string) PreflightItem {
	tool, known := adapterTools[adapter.Name()]
	if !known {
		// A language server added through lsp: names itself after its command.
		tool = adapter.Name()
	}
	item := PreflightItem{
		Name:      adapter.Name(),
		Kind:      KindAdapter,
		Present:   adapter.Available(work_dir),
		Languages: adapter.Languages(),
	}
	if !item.Present {
		item.Hint = hintFor(tool)
	}
	item.Where = whereFor(tool, work_dir)
	return item
}

// whereFor resolves what a present check is running against: the install
// directory for a server that is a tree of bundles, otherwise the binary.
func whereFor(tool string, work_dir string) string {
	switch tool {
	case "jdtls":
		return resolveJDTLSHome()
	case "google-java-format":
		return ResolveJavaFormatJar(work_dir)
	}
	return probeBinary(work_dir, tool)
}

// Missing lists the checks that could not run.
func (report PreflightReport) Missing() []PreflightItem {
	var missing []PreflightItem
	for _, item := range report.Items {
		if !item.Present {
			missing = append(missing, item)
		}
	}
	return missing
}

// Complete reports whether every probe could run, which is what `hex doctor`'s
// exit code reflects.
func (report PreflightReport) Complete() bool {
	return len(report.Missing()) == 0
}

// FormatText renders the probe for a terminal: every check, present or not, so
// the listing doubles as "what is Hex actually going to run in this repo". The
// ones that are missing come first, since they are the reason it was asked.
func (report PreflightReport) FormatText() string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "hex doctor: %s\n", report.WorkDir)
	for _, item := range report.SortedByPresence() {
		builder.WriteString(item.line())
		builder.WriteString("\n")
	}
	missing := report.Missing()
	if len(missing) == 0 {
		builder.WriteString("hex doctor: every check has its tool")
		return builder.String()
	}
	fmt.Fprintf(&builder,
		"hex doctor: %d of %d checks have no tool; hex verify will report them as Skipped",
		len(missing), len(report.Items))
	return builder.String()
}

// line renders one probe result.
func (item PreflightItem) line() string {
	status := "missing"
	if item.Present {
		status = "ok     "
	}
	languages := ""
	if len(item.Languages) > 0 {
		languages = " " + strings.Join(item.Languages, " ")
	}
	if item.Present {
		return fmt.Sprintf("  %-7s %-7s %s%s %s",
			status, item.Kind, item.Name, languages, inParens(item.Where))
	}
	return fmt.Sprintf("  %-7s %-7s %s%s\n           install: %s",
		status, item.Kind, item.Name, languages, item.Hint)
}

func inParens(text string) string {
	if text == "" {
		return ""
	}
	return "(" + text + ")"
}

// SortedByPresence names the checks that matter most first: anything that is
// missing, then core tools, then by name so the listing is stable across runs.
func (report PreflightReport) SortedByPresence() []PreflightItem {
	sorted := append([]PreflightItem{}, report.Items...)
	sort.SliceStable(sorted, func(i, j int) bool {
		left, right := sorted[i], sorted[j]
		if left.Present != right.Present {
			return !left.Present
		}
		if left.Kind != right.Kind {
			return left.Kind == KindCore
		}
		return left.Name < right.Name
	})
	return sorted
}
