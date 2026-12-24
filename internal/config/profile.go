package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Profile struct {
	Providers    []string      `yaml:"providers,omitempty"`
	Models       []ModelChoice `yaml:"models,omitempty"`
	Orchestrator ModelChoice   `yaml:"orchestrator"`
	Subagent     ModelChoice   `yaml:"subagent,omitempty"`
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
	if !cfg.ProviderAllowed(choice.Provider, hostname) {
		return fmt.Errorf(
			"provider %q is not allowed on host %q",
			choice.Provider,
			hostname,
		)
	}
	if len(profile.Providers) > 0 && !slices.Contains(profile.Providers, choice.Provider) {
		return fmt.Errorf(
			"provider %q is not allowed in profile %q",
			choice.Provider,
			profile.Name,
		)
	}
	if len(profile.Models) > 0 && !slices.Contains(profile.Models, choice) {
		return fmt.Errorf(
			"model %q/%q is not allowed in profile %q",
			choice.Provider,
			choice.Model,
			profile.Name,
		)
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
