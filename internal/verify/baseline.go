package verify

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"

	"hex/internal/config"
)

//go:embed baseline.biome.json
var baseline_files embed.FS

// baseline_config_name is the file name Hex's baseline rule set is materialised
// under. The content hash is folded into the name so an upgraded baseline
// never reuses a stale file.
const baseline_config_name string = "baseline.biome.json"

var (
	baseline_config_once  sync.Once
	baseline_config_path  string
	baseline_config_error error
)

// defaultAdapters is the language check set every Verify call runs beside the
// defaultAdapters is the language check set every Verify call runs beside the
// heuristic rules. Each adapter fails open, so adding one costs nothing on a
// repo without its toolchain.
//
// The project's own test suite is not in this set: it costs seconds to a
// minute, and paying that on every turn would cost more than it finds. It runs
// from endOfPassAdapters instead.
func defaultAdapters() []Adapter {
	settings := configuredVerify()
	return enabledAdapters(builtinAdapters(settings), settings.adapters)
}

// PassAdapters is the set that runs when a pass ends rather than on every turn:
// just the project's own test suite. The per-turn checks already ran, so
// repeating them here would only pay twice for the same answer. An empty slice
// means the project switched the check off.
func PassAdapters() []Adapter {
	return enabledAdapters([]Adapter{&TestScriptAdapter{}}, configuredVerify().adapters)
}

// builtinAdapters assembles the shipped checks before the project's toggles are
// applied, so the two sets above differ only by the test suite.
func builtinAdapters(settings verifySettings) []Adapter {
	adapters := lspAdapters(settings.servers)
	if config_path, err := baselineConfigPath(); err == nil {
		adapters = append(adapters, &BiomeAdapter{ConfigPath: config_path})
	}
	return append(
		adapters,
		&GoFmtAdapter{},
		&GoVetAdapter{},
		&ZigFmtAdapter{},
		&ZigAstCheckAdapter{},
		&JavaFmtAdapter{JarPath: ResolveJavaFormatJar(".")},
		&RuffAdapter{},
		&PyCompileAdapter{},
	)
}

// enabledAdapters applies the project's adapter toggles: a check named false is
// dropped from the set, and one named true (or not named at all) runs as it
// would have. A name that is not in the default set is ignored rather than
// guessed at, so a typo in the config cannot invent a command to run.
func enabledAdapters(adapters []Adapter, enabled map[string]bool) []Adapter {
	if len(enabled) == 0 {
		return adapters
	}
	kept := make([]Adapter, 0, len(adapters))
	for _, adapter := range adapters {
		if switch_on, configured := enabled[adapter.Name()]; configured && !switch_on {
			continue
		}
		kept = append(kept, adapter)
	}
	return kept
}

// lspAdapters builds one adapter per configured language server.
func lspAdapters(settings map[string]config.LSPServer) []Adapter {
	servers := configuredLSPServers(settings)
	adapters := make([]Adapter, 0, len(servers))
	for _, server := range servers {
		adapters = append(adapters, &lspAdapter{server: server})
	}
	return adapters
}

// baselineConfigPath writes the embedded baseline rule set to a content-
// addressed file in the temp dir and returns its path. Doing it once per
// process keeps the per-turn cost at zero.
func baselineConfigPath() (string, error) {
	baseline_config_once.Do(func() {
		baseline_config_path, baseline_config_error = materializeBaselineConfig()
	})
	return baseline_config_path, baseline_config_error
}

func materializeBaselineConfig() (string, error) {
	data, err := baseline_files.ReadFile(baseline_config_name)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	dir := filepath.Join(os.TempDir(), "hex-verify")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, hex.EncodeToString(sum[:8])+"-"+baseline_config_name)
	if existing, read_err := os.ReadFile(path); read_err == nil &&
		string(existing) == string(data) {
		return path, nil
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}
