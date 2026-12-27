package verify

import (
	"os"
	"strings"
	"sync"
	"time"

	"hex/internal/config"
)

// verify_settings_once memoises the read of hex.yaml. The verification surface
// a project pins cannot change while Hex runs, and defaultAdapters is called
// once per Verify, so it is read once per process the way the baseline config
// and the binary probes are.
var (
	verify_settings_once sync.Once
	verify_settings      verifySettings
)

// verifySettings is the verification surface a project can pin in hex.yaml.
type verifySettings struct {
	// adapters toggles a built-in check by name: false drops it from the set.
	adapters map[string]bool
	// rules names the heuristic rules the project switched off.
	rules map[string]bool
	// servers overrides or adds a language server, keyed by server name.
	servers map[string]config.LSPServer
	// java_format_jar is the configured google-java-format jar, if any.
	java_format_jar string
}

// configuredVerify reads the verification settings out of the user config. A
// config that is missing or unreadable is not an error here: verification fails
// open on everything else, and a project with no hex.yaml gets the default set.
func configuredVerify() verifySettings {
	verify_settings_once.Do(func() {
		path, err := config.Path(os.Getenv)
		if err != nil {
			return
		}
		cfg, err := config.Load(path)
		if err != nil {
			return
		}
		verify_settings = verifySettings{
			adapters:        cfg.Verify.Adapters,
			rules:           disabledRules(cfg.Verify.Rules),
			servers:         cfg.LSP,
			java_format_jar: cfg.Verify.JavaFormatJar,
		}
	})
	return verify_settings
}

// configuredLSPServers applies the config's lsp: block to the built-in server
// table: an entry naming a built-in server overrides it (including disabling
// it), and an entry naming anything else adds a server the table does not ship.
func configuredLSPServers(settings map[string]config.LSPServer) []lspServer {
	servers := defaultLSPServers()
	if len(settings) == 0 {
		return servers
	}
	kept := make([]lspServer, 0, len(servers))
	known := map[string]bool{}
	for _, server := range servers {
		known[server.Name] = true
		override, configured := settings[server.Name]
		if !configured {
			kept = append(kept, server)
			continue
		}
		if override.Disabled {
			continue
		}
		kept = append(kept, overrideLSPServer(server, override))
	}
	for name, override := range settings {
		if known[name] || override.Disabled || override.Command == "" {
			continue
		}
		kept = append(kept, overrideLSPServer(lspServer{Name: name}, override))
	}
	return kept
}

// overrideLSPServer folds one config entry into a built-in server. An omitted
// field keeps the built-in value, so `lsp: {jdtls: {disabled: true}}` needs no
// other key and `{command: ...}` alone repoints a server.
func overrideLSPServer(server lspServer, override config.LSPServer) lspServer {
	if override.Command != "" {
		server.Command = override.Command
		// A launcher builds its own command line, so a config that repoints the
		// server has to drop it or the override would be ignored.
		server.Launch = nil
	}
	if len(override.Args) > 0 {
		server.Args = override.Args
	}
	if len(override.Extensions) > 0 {
		server.Extensions = override.Extensions
	}
	if len(override.RootMarkers) > 0 {
		server.RootMarkers = override.RootMarkers
	}
	if len(override.Env) > 0 {
		server.Env = override.Env
	}
	if len(override.InitOptions) > 0 {
		server.InitOptions = override.InitOptions
	}
	if override.TimeoutMs > 0 {
		server.Timeout = time.Duration(override.TimeoutMs) * time.Millisecond
	}
	return server
}

// disabledRules inverts the config's rule map into the "off" set the options
// carry. A rule named true is already the default, so only a false switches one
// off; a name that is not a rule is ignored rather than guessed at, the same
// way an unknown adapter name is.
func disabledRules(rules map[string]bool) map[string]bool {
	disabled := map[string]bool{}
	for name, switch_on := range rules {
		if !switch_on && knownRule(name) {
			disabled[name] = true
		}
	}
	if len(disabled) == 0 {
		return nil
	}
	return disabled
}

// knownRule reports whether a name is a heuristic rule a project may switch
// off. The budget rule is deliberately absent: it is the workflow boundary.
func knownRule(name string) bool {
	switch name {
	case RuleLineLengthMax, RuleBlankLineHygiene, RuleEqualLengthPairedNames,
		RuleFunctionLengthMax, RuleHoistLoopInvariantIf:
		return true
	default:
		return false
	}
}

// configuredJDTLSHome is the jdtls install directory a config entry names. It
// is read through the same lsp: block that can repoint any other server, so
// there is one place to say where a language server install lives.
func configuredJDTLSHome() string {
	return strings.TrimSpace(configuredVerify().servers["jdtls"].Home)
}

// configuredJavaFormatJar is the google-java-format jar a config entry names.
func configuredJavaFormatJar() string {
	return strings.TrimSpace(configuredVerify().java_format_jar)
}
