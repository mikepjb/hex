package verify

import (
	"context"
	"encoding/json"
	"strings"
)

// BiomeAdapter runs biome's linter with Hex's own baseline rule set. Biome is
// the independent layer: it needs no project config, starts in ~15 ms, and
// reports through a stable JSON shape, so the same rules apply to every repo
// regardless of what the project's own lint enforces.
type BiomeAdapter struct {
	// ConfigPath is the baseline config shipped with Hex.
	ConfigPath string
}

func (adapter *BiomeAdapter) Name() string {
	return "biome"
}

func (adapter *BiomeAdapter) Languages() []string {
	return []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx"}
}

func (adapter *BiomeAdapter) Gate() Gate {
	return GateLint
}

func (adapter *BiomeAdapter) Available(work_dir string) bool {
	return adapter.ConfigPath != "" && probeBinary(work_dir, "biome") != ""
}

func (adapter *BiomeAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	paths := request.pathsFor(adapter.Languages())
	if len(paths) == 0 {
		return nil, nil
	}
	binary := resolveBinary(request.WorkDir, "biome")
	args := []string{
		"lint",
		"--reporter=json",
		"--max-diagnostics=none",
		"--config-path=" + adapter.ConfigPath,
		"--",
	}
	args = append(args, paths...)
	result, err := runCommandBounded(
		ctx, request.WorkDir, adapter_bytes_max, binary, args...,
	)
	if err != nil {
		return nil, err
	}
	// biome exits non-zero whenever it reports a finding, so only an empty
	// payload means there was nothing to parse.
	if len(result.Stdout) == 0 {
		return nil, nil
	}
	return parseBiomeReport(result.Stdout, request.WorkDir)
}

type biomeReport struct {
	Diagnostics []biomeDiagnostic `json:"diagnostics"`
}

type biomeDiagnostic struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Message  string `json:"message"`
	Location struct {
		Path  string `json:"path"`
		Start struct {
			Line   uint32 `json:"line"`
			Column uint32 `json:"column"`
		} `json:"start"`
		End struct {
			Line   uint32 `json:"line"`
			Column uint32 `json:"column"`
		} `json:"end"`
	} `json:"location"`
}

func parseBiomeReport(data []byte, work_dir string) ([]Diagnostic, error) {
	var report biomeReport
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, err
	}
	var diagnostics []Diagnostic
	for _, finding := range report.Diagnostics {
		// A parse error is biome saying it could not read the file, not a
		// judgement about it; surfacing it would fail a turn over tooling.
		if finding.Category == "parse" || finding.Category == "" {
			continue
		}
		diagnostics = append(diagnostics, Diagnostic{
			Path:      relativePath(finding.Location.Path, work_dir),
			LineStart: finding.Location.Start.Line,
			LineEnd:   finding.Location.End.Line,
			Column:    finding.Location.Start.Column,
			Rule:      finding.Category,
			Message:   finding.Message,
			Gate:      GateLint,
		})
	}
	return diagnostics, nil
}

// relativePath normalises a tool-reported path to the work-dir-relative form
// the rest of the report uses.
func relativePath(path string, work_dir string) string {
	slash_path := filepathToSlash(path)
	slash_dir := strings.TrimSuffix(filepathToSlash(work_dir), "/") + "/"
	return strings.TrimPrefix(slash_path, slash_dir)
}

func filepathToSlash(path string) string {
	return strings.ReplaceAll(path, "\\", "/")
}
