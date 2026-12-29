package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"hex/internal/config"
)

var (
	destructive_cmd_patterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+(/(\s|$)|~|\$HOME)`),
		regexp.MustCompile(`(?i)\brm\s+-[a-z]*f[a-z]*r[a-z]*\s+(/(\s|$)|~|\$HOME)`),
		regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`),
		regexp.MustCompile(`(?i)\bdd\b[^\n]*\bof=/dev/`),
		regexp.MustCompile(`(?i)\b(sudo|doas|su)\b`),
		regexp.MustCompile(`:\(\)\s*\{\s*:\|:\s*&\s*\}\s*;\s*:`),
		regexp.MustCompile(`(?i)\b(curl|wget)\b[^\n]*\|\s*(sh|bash|zsh)\b`),
	}
	scrubbed_env_prefixes = []string{
		"OPENAI_API_KEY=",
		"HYPER_API_KEY=",
		"GEMINI_API_KEY=",
		"ANTHROPIC_API_KEY=",
		"HEX_AUTH_",
		"AWS_SECRET_ACCESS_KEY=",
		"AWS_SESSION_TOKEN=",
	}
)

type Policy struct {
	WorkDir     string
	HomeDir     string
	SecretPaths []string
}

func DefaultPolicy(work_dir string) (Policy, error) {
	resolved_work, err := canonicalPath(work_dir)
	if err != nil {
		return Policy{}, fmt.Errorf("resolve work_dir: %w", err)
	}
	home_dir, _ := os.UserHomeDir()
	if home_dir != "" {
		if resolved_home, err := canonicalPath(home_dir); err == nil {
			home_dir = resolved_home
		}
	}
	var secrets []string
	if home_dir != "" {
		secrets = []string{
			filepath.Join(home_dir, ".ssh"),
			filepath.Join(home_dir, ".aws"),
			filepath.Join(home_dir, ".gnupg"),
			filepath.Join(home_dir, ".netrc"),
		}
	}
	// The config dir holds auth.json, so it is secret wherever it lives:
	// XDG_CONFIG_HOME may move it out from under ~/.config/hex.
	if config_dir, err := config.ConfigDir(os.Getenv); err == nil {
		if resolved, err := canonicalPath(config_dir); err == nil {
			config_dir = resolved
		}
		secrets = append(secrets, config_dir)
	}
	return Policy{
		WorkDir:     resolved_work,
		HomeDir:     home_dir,
		SecretPaths: secrets,
	}, nil
}

func (policy Policy) ValidateReadPath(raw_path string) (string, error) {
	resolved, err := policy.resolveTarget(raw_path)
	if err != nil {
		return "", err
	}
	if policy.isSecretPath(resolved) {
		return "", fmt.Errorf("access denied to sensitive path %q", raw_path)
	}
	return resolved, nil
}

func (policy Policy) ValidateWritePath(raw_path string) (string, error) {
	resolved, err := policy.resolveTarget(raw_path)
	if err != nil {
		return "", err
	}
	if policy.isSecretPath(resolved) {
		return "", fmt.Errorf("write denied to sensitive path %q", raw_path)
	}
	if policy.isProtectedGitPath(resolved) {
		return "", fmt.Errorf("write denied to protected git path %q", raw_path)
	}
	if !pathWithin(resolved, policy.WorkDir) {
		return "", fmt.Errorf("write path %q is outside workspace", raw_path)
	}
	return resolved, nil
}

func CheckBashCommand(command string) error {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return errors.New("command cannot be empty")
	}
	for _, pattern := range destructive_cmd_patterns {
		if pattern.MatchString(trimmed) {
			return errors.New("command refused by safety policy")
		}
	}
	return nil
}

func ScrubEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		blocked := false
		for _, prefix := range scrubbed_env_prefixes {
			if strings.HasPrefix(entry, prefix) {
				blocked = true
				break
			}
		}
		if !blocked {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func (policy Policy) resolveTarget(raw_path string) (string, error) {
	trimmed := strings.TrimSpace(raw_path)
	if trimmed == "" {
		return "", errors.New("path cannot be empty")
	}
	if strings.HasPrefix(trimmed, "~/") && policy.HomeDir != "" {
		trimmed = filepath.Join(policy.HomeDir, trimmed[2:])
	}
	if !filepath.IsAbs(trimmed) {
		trimmed = filepath.Join(policy.WorkDir, trimmed)
	}
	return canonicalPath(trimmed)
}

func (policy Policy) isSecretPath(resolved string) bool {
	for _, secret := range policy.SecretPaths {
		if pathWithin(resolved, secret) {
			return true
		}
	}
	return false
}

func (policy Policy) isProtectedGitPath(resolved string) bool {
	git_dir := filepath.Join(policy.WorkDir, ".git")
	if pathWithin(resolved, filepath.Join(git_dir, "hooks")) {
		return true
	}
	return resolved == filepath.Join(git_dir, "config")
}

// canonicalPath resolves symlinks even when the leaf file does not exist yet
// by walking up to the nearest existing ancestor directory.
func canonicalPath(path string) (string, error) {
	cleaned := filepath.Clean(path)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved, nil
	}
	var tail []string
	cur := cleaned
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...), nil
		}
	}
}

func pathWithin(target string, base string) bool {
	if base == "" {
		return false
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}
