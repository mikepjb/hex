package verify

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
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
// heuristic rules. Each adapter fails open, so adding one costs nothing on a
// repo without its toolchain.
func defaultAdapters() []Adapter {
	adapters := lspAdapters()
	if config_path, err := baselineConfigPath(); err == nil {
		adapters = append(adapters, &BiomeAdapter{ConfigPath: config_path})
	}
	adapters = append(
		adapters,
		&GoFmtAdapter{},
		&GoVetAdapter{},
		&ZigFmtAdapter{},
		&ZigAstCheckAdapter{},
		&JavaFmtAdapter{JarPath: ResolveJavaFormatJar(".")},
	)
	return adapters
}

// lspAdapters builds one adapter per configured language server.
func lspAdapters() []Adapter {
	servers := defaultLSPServers()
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
