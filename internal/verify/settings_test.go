package verify

import (
	"strings"
	"testing"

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
