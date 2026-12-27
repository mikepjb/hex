package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hex/internal/config"
)

// A project can silence a check that does not suit it. Everything it does not
// name keeps running, so one false in hex.yaml is the whole of opting out.
func TestEnabledAdaptersDropsOnlyWhatIsSwitchedOff(t *testing.T) {
	adapters := []Adapter{
		&BiomeAdapter{ConfigPath: "/tmp/baseline.biome.json"},
		&GoFmtAdapter{},
		&GoVetAdapter{},
	}
	kept := enabledAdapters(adapters, map[string]bool{"biome": false})
	if len(kept) != 2 {
		t.Fatalf("expected biome dropped, got %+v", kept)
	}
	for _, adapter := range kept {
		if adapter.Name() == "biome" {
			t.Fatal("a check switched off must not run")
		}
	}
	// A name that is not a check is ignored, not guessed at.
	unchanged := enabledAdapters(adapters, map[string]bool{"no-such-check": false})
	if len(unchanged) != len(adapters) {
		t.Fatalf("an unknown name must change nothing, got %+v", unchanged)
	}
	// No toggles at all is the default set, untouched.
	if len(enabledAdapters(adapters, nil)) != len(adapters) {
		t.Fatal("no configuration must leave the set alone")
	}
}

// An entry naming a built-in server overrides it in place: the table still
// supplies whatever the entry omits.
func TestConfiguredLSPServersOverridesABuiltInServer(t *testing.T) {
	servers := configuredLSPServers(map[string]config.LSPServer{
		"typescript-language-server": {Args: []string{"--stdio", "--log-level", "4"}},
	})
	found := lspServerByName(servers, "typescript-language-server")
	if found == nil {
		t.Fatalf("the overridden server must still be in the table: %+v", servers)
	}
	if found.Command != "typescript-language-server" {
		t.Fatalf("an omitted command must keep the built-in one, got %+v", found)
	}
	if strings.Join(found.Args, " ") != "--stdio --log-level 4" {
		t.Fatalf("expected the configured args, got %v", found.Args)
	}
	if len(found.Extensions) == 0 {
		t.Fatal("omitted extensions must keep the built-in ones")
	}
}

func TestConfiguredLSPServersDisablesAServer(t *testing.T) {
	servers := configuredLSPServers(map[string]config.LSPServer{
		"jdtls": {Disabled: true},
	})
	if lspServerByName(servers, "jdtls") != nil {
		t.Fatalf("a disabled server must not be started: %+v", servers)
	}
	if lspServerByName(servers, "typescript-language-server") == nil {
		t.Fatal("disabling one server must not drop the others")
	}
}

// A server Hex does not ship is added from the config alone, so a project can
// bring its own without a code change.
func TestConfiguredLSPServersAddsAnUnknownServer(t *testing.T) {
	servers := configuredLSPServers(map[string]config.LSPServer{
		"pyright": {
			Command:    "pyright-langserver",
			Args:       []string{"--stdio"},
			Extensions: []string{".py"},
		},
		// A server with nothing to run is not a server: the config parser
		// cannot tell an override from an addition, so this is where it is.
		"ghost": {Extensions: []string{".rb"}},
	})
	pyright := lspServerByName(servers, "pyright")
	if pyright == nil || pyright.Command != "pyright-langserver" ||
		len(pyright.Extensions) != 1 || pyright.Extensions[0] != ".py" {
		t.Fatalf("expected the added server, got %+v", pyright)
	}
	if lspServerByName(servers, "ghost") != nil {
		t.Fatal("an entry with no command must not add a server to start")
	}
}

// Repointing a launched server at another command has to drop its launcher, or
// the launcher would go on building the old command line and the override would
// be quietly ignored.
func TestConfiguredLSPServersRepointingDropsTheLauncher(t *testing.T) {
	servers := configuredLSPServers(map[string]config.LSPServer{
		"jdtls": {Command: "/opt/jdtls/bin/jdtls", Args: []string{"-data", "/tmp/w"}},
	})
	jdtls := lspServerByName(servers, "jdtls")
	if jdtls == nil {
		t.Fatalf("expected jdtls in the table: %+v", servers)
	}
	if jdtls.Launch != nil {
		t.Fatal("a repointed server must not keep the launcher it replaced")
	}
	if jdtls.Command != "/opt/jdtls/bin/jdtls" || len(jdtls.Args) != 2 {
		t.Fatalf("expected the configured command line, got %+v", jdtls)
	}
}

// lspServerByName is the table lookup these tests read through.
func lspServerByName(servers []lspServer, name string) *lspServer {
	for index := range servers {
		if servers[index].Name == name {
			return &servers[index]
		}
	}
	return nil
}

// A monorepo package is inside the workspace its markers name. A server started
// at the package rather than at the root indexes only that package, and a
// change in one package is then invisible to a file in another.
func TestServerRootWalksUpToTheMarker(t *testing.T) {
	root := t.TempDir()
	writeAt(t, filepath.Join(root, "tsconfig.json"), "{}")
	nested := filepath.Join(root, "packages", "app", "src")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := serverRoot(nested, []string{"tsconfig.json", "package.json"}); got != root {
		t.Fatalf("expected the workspace root %q, got %q", root, got)
	}
	// A nearer marker wins: a nested package with its own tsconfig is its own
	// workspace, which is what the server would have read it as anyway.
	writeAt(t, filepath.Join(root, "packages", "app", "tsconfig.json"), "{}")
	app := filepath.Join(root, "packages", "app")
	if got := serverRoot(nested, []string{"tsconfig.json"}); got != app {
		t.Fatalf("expected the nearest root %q, got %q", app, got)
	}
	// No marker anywhere, and no markers configured, both mean "stay put": a
	// project without a tsconfig is still a project.
	alone := t.TempDir()
	if got := serverRoot(alone, []string{"tsconfig.json"}); got != alone {
		t.Fatalf("no marker must leave the directory alone, got %q", got)
	}
	if got := serverRoot(alone, nil); got != alone {
		t.Fatalf("no markers must leave the directory alone, got %q", got)
	}
}

// The configured root is what the handshake reports, so the server indexes the
// workspace rather than the package.
func TestLSPInitializeReportsTheConfiguredRoot(t *testing.T) {
	params := initializeParams(lspStart{root: "/repo", initOption: map[string]any{
		"typescript": map[string]any{"inlayHints": true},
	}})
	if params["rootUri"] != "file:///repo" {
		t.Fatalf("expected the workspace root as rootUri, got %v", params["rootUri"])
	}
	folders, ok := params["workspaceFolders"].([]map[string]any)
	if !ok || len(folders) != 1 || folders[0]["name"] != "repo" {
		t.Fatalf("expected one workspace folder named after the root, got %v",
			params["workspaceFolders"])
	}
	if _, present := params["initializationOptions"]; !present {
		t.Fatal("configured init_options must be sent")
	}
	// With none configured the key is absent, not an empty map: a server reads
	// an empty object as a setting.
	if bare := initializeParams(lspStart{root: "/repo"}); bare["initializationOptions"] != nil {
		t.Fatalf("no init_options must not send the key, got %v",
			bare["initializationOptions"])
	}
}

// A server's extra environment is merged over Hex's own, and rendered in a
// stable order so the child sees the same environment every run.
func TestEnvPairsSortKeys(t *testing.T) {
	pairs := envPairs(map[string]string{"ZED": "1", "ALPHA": "2"})
	if strings.Join(pairs, " ") != "ALPHA=2 ZED=1" {
		t.Fatalf("expected sorted KEY=VALUE pairs, got %v", pairs)
	}
}

// The new lsp: fields fold into a built-in server the same way the old ones do,
// and an added server gets them too.
func TestConfiguredLSPServersCarriesTheNewFields(t *testing.T) {
	servers := configuredLSPServers(map[string]config.LSPServer{
		"typescript-language-server": {
			RootMarkers: []string{"tsconfig.json"},
			Env:         map[string]string{"NODE_OPTIONS": "--max-old-space-size=4096"},
			InitOptions: map[string]any{"typescript": map[string]any{"tsserver": map[string]any{
				"maxTsServerMemory": 4096,
			}}},
			TimeoutMs: 30_000,
		},
		"pyright": {
			Command:     "pyright-langserver",
			Args:        []string{"--stdio"},
			Extensions:  []string{".py"},
			RootMarkers: []string{"pyproject.toml"},
			TimeoutMs:   20_000,
		},
	})
	ts := lspServerByName(servers, "typescript-language-server")
	if ts == nil {
		t.Fatalf("expected the overridden server: %+v", servers)
	}
	if len(ts.RootMarkers) != 1 || ts.RootMarkers[0] != "tsconfig.json" {
		t.Fatalf("expected the configured markers, got %v", ts.RootMarkers)
	}
	if ts.Env["NODE_OPTIONS"] == "" || ts.InitOptions["typescript"] == nil {
		t.Fatalf("expected env and init options, got %+v", ts)
	}
	if ts.Timeout != 30*time.Second {
		t.Fatalf("expected the configured timeout, got %v", ts.Timeout)
	}
	pyright := lspServerByName(servers, "pyright")
	if pyright == nil || pyright.Timeout != 20*time.Second ||
		len(pyright.RootMarkers) != 1 {
		t.Fatalf("an added server must get its configured fields, got %+v", pyright)
	}
}

// A project whose language or style a heuristic reads badly can switch that one
// rule off by name. The budget rule is the workflow boundary: a project cannot
// opt out of it, and the config validator rejects the attempt.
func TestDisabledRulesSwitchesOffOnlyWhatIsNamed(t *testing.T) {
	options := DefaultOptions(".")
	options.DisabledRules = disabledRules(map[string]bool{
		RuleFunctionLengthMax:    false,
		RuleHoistLoopInvariantIf: false,
		RuleLineLengthMax:        true,
		// The budget rule is the workflow boundary, so a name that is not a
		// switchable rule is ignored however it is written.
		RuleDiffAdditionsMax: false,
		"no-such-rule":       false,
	})
	for name, want := range map[string]bool{
		RuleFunctionLengthMax:    true,
		RuleHoistLoopInvariantIf: true,
		RuleLineLengthMax:        false,
		RuleDiffAdditionsMax:     false,
	} {
		if options.DisabledRules[name] != want {
			t.Fatalf("expected %q disabled=%v, got %v",
				name, want, options.DisabledRules)
		}
	}
	if options.DisabledRules["no-such-rule"] {
		t.Fatal("an unknown rule name must not be recorded as a rule")
	}
	if disabledRules(map[string]bool{RuleLineLengthMax: true}) != nil {
		t.Fatal("naming a rule true must leave the disabled set empty")
	}
}

// A rule that is switched off produces no diagnostics, and the rules beside it
// are unaffected: the filter is per rule, not per file.
func TestCheckFileDropsADisabledRule(t *testing.T) {
	body := "package demo\n\nfunc Long() int {\n" +
		strings.Repeat("\tx := 1\n", 80) +
		"\treturn x\n}\n"
	ranges := []LineRange{{Start: 1, End: 90}}
	found := CheckFile("demo.go", body, ranges, DefaultOptions("."))
	if !hasRule(found, RuleFunctionLengthMax) {
		t.Fatalf("expected the rule to fire when it is on: %+v", found)
	}
	options := DefaultOptions(".")
	options.DisabledRules = map[string]bool{RuleFunctionLengthMax: true}
	quiet := CheckFile("demo.go", body, ranges, options)
	if hasRule(quiet, RuleFunctionLengthMax) {
		t.Fatalf("a switched-off rule must not fire: %+v", quiet)
	}
}

// hasRule reports whether a set of diagnostics includes one from a named rule.
func hasRule(diagnostics []Diagnostic, rule string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Rule == rule {
			return true
		}
	}
	return false
}
