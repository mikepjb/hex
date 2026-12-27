package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

type Profile struct {
	Providers    []string      `yaml:"providers,omitempty"`
	Models       []ModelChoice `yaml:"models,omitempty"`
	Orchestrator ModelChoice   `yaml:"orchestrator"`
	Subagent     ModelChoice   `yaml:"subagent,omitempty"`
}

type ProfileSummary struct {
	Name         string
	Orchestrator string
	Subagent     string
	IsDefault    bool
	Models       []ModelChoice
}

type ResolvedProfile struct {
	Name         string
	Providers    []string
	Models       []ModelChoice
	Orchestrator ModelChoice
	Subagent     ModelChoice
}

func ParseModelSpec(spec string) (ModelChoice, error) {
	provider, model, ok := strings.Cut(strings.TrimSpace(spec), "/")
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if !ok || provider == "" || model == "" {
		return ModelChoice{}, fmt.Errorf("model %q must be in 'provider/model' format", spec)
	}
	return ModelChoice{Provider: provider, Model: model}, nil
}

func (profile ResolvedProfile) AllowChoice(
	choice ModelChoice,
	cfg Config,
	hostname string,
) error {
	if err := profile.AllowProfileChoice(choice); err != nil {
		return err
	}
	if !cfg.ProviderAllowed(choice.Provider, hostname) {
		return fmt.Errorf("provider %q is not allowed on host %q", choice.Provider, hostname)
	}
	return nil
}

// AllowProfileChoice applies the profile-level provider and model allowlists
// without the host dimension, so persisted edits stay valid on every host.
func (profile ResolvedProfile) AllowProfileChoice(choice ModelChoice) error {
	if len(profile.Providers) > 0 && !slices.Contains(profile.Providers, choice.Provider) {
		return fmt.Errorf("provider %q is not allowed in this profile", choice.Provider)
	}
	if len(profile.Models) > 0 && !slices.ContainsFunc(profile.Models, choice.SameModel) {
		return fmt.Errorf("model %q is not allowed in this profile", choice.Spec())
	}
	return nil
}

func (cfg Config) ResolveProfile(name string, hostname string) (ResolvedProfile, error) {
	target := strings.TrimSpace(name)
	if len(cfg.Profiles) == 0 {
		if target != "" && target != "default" {
			return ResolvedProfile{}, fmt.Errorf("unknown profile %q", target)
		}
		orch, err := cfg.ResolveModel(hostname, nil)
		if err != nil {
			return ResolvedProfile{}, err
		}
		sub, err := cfg.ResolveSmallModel(hostname, nil)
		if err != nil {
			sub = orch
		}
		return ResolvedProfile{
			Name:         "default",
			Orchestrator: orch,
			Subagent:     sub,
		}, nil
	}

	if target == "" {
		target = strings.TrimSpace(cfg.DefaultProfile)
	}
	if target == "" {
		return ResolvedProfile{}, errors.New("config: default_profile is required")
	}
	profile, ok := cfg.Profiles[target]
	if !ok {
		return ResolvedProfile{}, fmt.Errorf("unknown profile %q", target)
	}
	subagent := profile.Subagent
	if subagent.Provider == "" && subagent.Model == "" {
		subagent = profile.Orchestrator
	}
	resolved := ResolvedProfile{
		Name:         target,
		Providers:    slices.Clone(profile.Providers),
		Models:       slices.Clone(profile.Models),
		Orchestrator: profile.Orchestrator,
		Subagent:     subagent,
	}
	if err := resolved.AllowChoice(resolved.Orchestrator, cfg, hostname); err != nil {
		return ResolvedProfile{}, fmt.Errorf("profile %q orchestrator: %w", target, err)
	}
	if err := resolved.AllowChoice(resolved.Subagent, cfg, hostname); err != nil {
		return ResolvedProfile{}, fmt.Errorf("profile %q subagent: %w", target, err)
	}
	return resolved, nil
}

func (cfg Config) validateProfiles() error {
	if len(cfg.Profiles) == 0 {
		if strings.TrimSpace(cfg.DefaultProfile) != "" {
			return errors.New("config: default_profile set without any profiles")
		}
		return nil
	}
	if def := strings.TrimSpace(cfg.DefaultProfile); def != "" {
		if _, ok := cfg.Profiles[def]; !ok {
			return fmt.Errorf("config: default_profile %q not found in profiles", def)
		}
	}
	for name, profile := range cfg.Profiles {
		if err := validateProfile(name, profile, cfg.Providers); err != nil {
			return err
		}
	}
	return nil
}

func validateProfile(name string, profile Profile, providers map[string]Provider) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("config: profile name cannot be empty")
	}
	for _, provider_name := range profile.Providers {
		if _, ok := providers[provider_name]; !ok {
			return fmt.Errorf(
				"config: profile %q references unknown provider %q",
				name,
				provider_name,
			)
		}
	}
	if err := validateChoices("profile "+name+" models", profile.Models, providers); err != nil {
		return err
	}
	if profile.Orchestrator.Provider == "" || profile.Orchestrator.Model == "" {
		return fmt.Errorf("config: profile %q requires orchestrator model", name)
	}
	if err := validateChoices(
		"profile "+name+" orchestrator",
		[]ModelChoice{profile.Orchestrator},
		providers,
	); err != nil {
		return err
	}
	if profile.Subagent.Provider != "" || profile.Subagent.Model != "" {
		if err := validateChoices(
			"profile "+name+" subagent",
			[]ModelChoice{profile.Subagent},
			providers,
		); err != nil {
			return err
		}
	}
	return nil
}

// Save validates and atomically writes the config, so a profile edit can never
// leave an unloadable config.yaml behind.
//
// A symlinked config (e.g. a dotfiles checkout) is resolved first: the atomic
// rename then replaces the file the link points at, keeping the link intact
// instead of swapping it for a regular file.
func Save(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	return writeFileAtomic(resolveSaveTarget(path), data, config_file_mode)
}

// resolveSaveTarget returns the path an atomic write should replace. When path
// is a symlink to an existing file, that file is returned so rename(2) does not
// clobber the link. Dangling links are followed by hand so the target gets
// created behind the link.
func resolveSaveTarget(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	target := path
	// Bounded so a symlink loop cannot spin: unresolved links only.
	for range 8 {
		info, err := os.Lstat(target)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return target
		}
		link, err := os.Readlink(target)
		if err != nil {
			return target
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(target), link)
		}
		target = filepath.Clean(link)
	}
	return target
}

// WithProfileModels returns a copy of the config with one profile's
// orchestrator and subagent models replaced. The receiver is untouched, and
// choices the profile itself forbids are rejected before anything is written.
func (cfg Config) WithProfileModels(
	profile_name string,
	orchestrator ModelChoice,
	subagent ModelChoice,
) (Config, error) {
	profile, ok := cfg.Profiles[profile_name]
	if !ok {
		return Config{}, fmt.Errorf("unknown profile %q", profile_name)
	}
	allowed := ResolvedProfile{Providers: profile.Providers, Models: profile.Models}
	for _, choice := range []ModelChoice{orchestrator, subagent} {
		if choice.Spec() == "" || allowed.AllowProfileChoice(choice) != nil {
			return Config{}, fmt.Errorf(
				"model %q is not allowed in profile %q",
				choice.Spec(),
				profile_name,
			)
		}
	}
	updated := make(map[string]Profile, len(cfg.Profiles))
	for name, item := range cfg.Profiles {
		updated[name] = item
	}
	// The wizard picks models, never efforts: carry over whatever effort the
	// profile already had on the same model so an edit does not reset it.
	for _, choice := range []*ModelChoice{&orchestrator, &subagent} {
		choice.ReasoningEffort = profileEffortFor(cfg, profile_name, *choice)
	}
	profile.Orchestrator = orchestrator
	profile.Subagent = subagent
	updated[profile_name] = profile
	result := cfg
	result.Profiles = updated
	return result, result.Validate()
}

// profileEffortFor reports the effort already configured for one model in a
// profile, whether it was declared on the role or on the profile's model list.
func profileEffortFor(cfg Config, profile_name string, choice ModelChoice) string {
	profile, ok := cfg.Profiles[profile_name]
	if !ok {
		return ""
	}
	for _, candidate := range profileChoices(profile) {
		if candidate.SameModel(choice) && candidate.ReasoningEffort != "" {
			return candidate.ReasoningEffort
		}
	}
	return ""
}

// Catalog lists each profile with the models it uses now and every model it may
// pick on this host, so pickers never offer a choice that cannot resolve.
func (cfg Config) Catalog(hostname string) []ProfileSummary {
	summaries := make([]ProfileSummary, 0, len(cfg.Profiles))
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		profile := cfg.Profiles[name]
		subagent := profile.Subagent
		if subagent.Spec() == "" {
			subagent = profile.Orchestrator
		}
		candidates := []ModelChoice{profile.Orchestrator, subagent}
		if len(profile.Models) > 0 {
			candidates = append(candidates, profile.Models...)
		} else {
			candidates = append(candidates, cfg.Models...)
		}
		resolved := ResolvedProfile{Providers: profile.Providers, Models: profile.Models}
		models := make([]ModelChoice, 0, len(candidates))
		seen := make(map[string]bool, len(candidates))
		for _, choice := range candidates {
			if seen[choice.Spec()] || choice.Spec() == "" {
				continue
			}
			if resolved.AllowChoice(choice, cfg, hostname) != nil {
				continue
			}
			seen[choice.Spec()] = true
			models = append(models, choice)
		}
		summaries = append(summaries, ProfileSummary{
			Name:         name,
			Orchestrator: profile.Orchestrator.Spec(),
			Subagent:     subagent.Spec(),
			IsDefault:    cfg.DefaultProfile == name,
			Models:       models,
		})
	}
	return summaries
}
