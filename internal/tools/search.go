package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"hex/internal/engine"
)

func (reg *Registry) execGlob(raw_args string) engine.ToolExecution {
	var args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("glob", err)
	}
	if strings.TrimSpace(args.Pattern) == "" {
		return toolError("glob", errors.New("pattern cannot be empty"))
	}
	base := reg.policy.WorkDir
	if strings.TrimSpace(args.Path) != "" {
		resolved, err := reg.policy.ValidateReadPath(args.Path)
		if err != nil {
			return toolError("glob "+args.Pattern, err)
		}
		base = resolved
	}

	var matches []string
	err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, walk_err error) error {
		if walk_err != nil {
			return nil
		}
		if entry.IsDir() {
			name := entry.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rel_err := filepath.Rel(base, path)
		if rel_err != nil {
			return nil
		}
		slashed := filepath.ToSlash(rel)
		if matchGlob(args.Pattern, slashed) {
			matches = append(matches, slashed)
			if uint32(len(matches)) >= glob_results_max {
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return toolError("glob "+args.Pattern, err)
	}
	return engine.ToolExecution{
		Output:  strings.Join(matches, "\n"),
		Summary: fmt.Sprintf("glob %s (%d)", args.Pattern, len(matches)),
	}
}

func matchGlob(pattern string, rel_path string) bool {
	if ok, _ := filepath.Match(pattern, filepath.Base(rel_path)); ok {
		return true
	}
	if ok, _ := filepath.Match(pattern, rel_path); ok {
		return true
	}
	if strings.HasPrefix(pattern, "**/") {
		suffix := strings.TrimPrefix(pattern, "**/")
		if ok, _ := filepath.Match(suffix, filepath.Base(rel_path)); ok {
			return true
		}
		if ok, _ := filepath.Match(suffix, rel_path); ok {
			return true
		}
	}
	return false
}

func (reg *Registry) execGrep(ctx context.Context, raw_args string) engine.ToolExecution {
	var args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Include string `json:"include"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("grep", err)
	}
	if strings.TrimSpace(args.Pattern) == "" {
		return toolError("grep", errors.New("pattern cannot be empty"))
	}
	target := reg.policy.WorkDir
	if strings.TrimSpace(args.Path) != "" {
		resolved, err := reg.policy.ValidateReadPath(args.Path)
		if err != nil {
			return toolError("grep "+args.Pattern, err)
		}
		target = resolved
	}

	run_ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	rg_args := []string{"--line-number", "--no-heading", "--color", "never"}
	if strings.TrimSpace(args.Include) != "" {
		rg_args = append(rg_args, "--glob", args.Include)
	}
	rg_args = append(rg_args, "--", args.Pattern, target)

	cmd := exec.CommandContext(run_ctx, "rg", rg_args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return toolError("grep "+args.Pattern, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return toolError("grep "+args.Pattern, err)
	}
	data, _ := io.ReadAll(io.LimitReader(stdout, grep_output_max))
	wait_err := cmd.Wait()
	// Ripgrep exits with code 1 when zero matches are found.
	if wait_err != nil && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() != 1 {
		return toolError(
			"grep "+args.Pattern,
			fmt.Errorf("%w: %s", wait_err, strings.TrimSpace(stderr.String())),
		)
	}
	return engine.ToolExecution{
		Output:  strings.TrimRight(string(data), "\n"),
		Summary: "grep " + args.Pattern,
	}
}
