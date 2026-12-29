package tui

import (
	"fmt"
	"slices"
)

// Profile wizard steps: pick a profile, its orchestrator model, then its
// subagent model, which persists both to config.yaml.
const (
	profile_step_list int = iota
	profile_step_orchestrator
	profile_step_subagent
)

type profileWizardState struct {
	step     int
	profile  string
	models   []ModelOption
	selected ModelOption
	current  string
	subagent string
}

// resetProfileWizard drops any in-flight edit so closing the modal or opening
// another one never leaks a half-finished selection.
func (app *App) resetProfileWizard() {
	app.profile_wizard = profileWizardState{}
}

func (app *App) startProfileWizard() {
	app.openModal(ModalProfiles)
	app.profile_wizard = profileWizardState{step: profile_step_list}
}

// activateProfileWizardStep advances one step. The modal index only applies to
// the current step, so each transition reseats it on the active model.
func (app *App) activateProfileWizardStep() {
	switch app.profile_wizard.step {
	case profile_step_list:
		app.selectWizardProfile()
	case profile_step_orchestrator:
		app.advanceWizardToSubagent()
	default:
		app.saveWizardSubagent()
	}
}

func (app *App) selectWizardProfile() {
	profiles := app.getModalInfo().Profiles
	if len(profiles) == 0 {
		app.closeModal()
		return
	}
	chosen := profiles[min(app.modal_idx, len(profiles)-1)]
	if len(chosen.Models) == 0 {
		app.notice = fmt.Sprintf("profile %q has no allowed models on this host", chosen.Name)
		app.closeModal()
		return
	}
	models := slices.Clone(chosen.Models)
	app.profile_wizard = profileWizardState{
		step:     profile_step_orchestrator,
		profile:  chosen.Name,
		models:   models,
		current:  chosen.Orchestrator,
		subagent: chosen.Subagent,
	}
	app.modal_idx = indexOfModelOption(models, chosen.Orchestrator)
}

func (app *App) advanceWizardToSubagent() {
	state := &app.profile_wizard
	if len(state.models) == 0 {
		app.closeModal()
		return
	}
	state.selected = state.models[min(app.modal_idx, len(state.models)-1)]
	state.step = profile_step_subagent
	app.modal_idx = indexOfModelOption(state.models, state.subagent)
}

func (app *App) saveWizardSubagent() {
	state := app.profile_wizard
	if len(state.models) == 0 {
		app.closeModal()
		return
	}
	subagent := state.models[min(app.modal_idx, len(state.models)-1)]
	app.closeModal()

	info := app.getModalInfo()
	if info.SaveProfileModels == nil {
		app.notice = "profile editing is unavailable in this session"
		return
	}
	if err := info.SaveProfileModels(state.profile, state.selected, subagent); err != nil {
		app.notice = "profile update failed: " + err.Error()
		return
	}
	if info.RefreshModalInfo != nil {
		app.SetModalInfo(info.RefreshModalInfo())
	}
	app.notice = fmt.Sprintf(
		"profile %s: orchestrator %s · subagent %s/%s",
		state.profile,
		modelSpec(state.selected),
		subagent.Provider,
		subagent.Model,
	)
}

// profileWizardBack steps one screen back; it returns false on the first step
// so the modal can close instead.
func (app *App) profileWizardBack() bool {
	state := &app.profile_wizard
	switch state.step {
	case profile_step_subagent:
		state.step = profile_step_orchestrator
		app.modal_idx = indexOfModelOption(state.models, state.current)
		return true
	case profile_step_orchestrator:
		state.step = profile_step_list
		app.modal_idx = 0
		return true
	}
	return false
}

func indexOfModelOption(options []ModelOption, spec string) int {
	idx := slices.IndexFunc(options, func(option ModelOption) bool {
		return modelSpec(option) == spec
	})
	if idx < 0 {
		return 0
	}
	return idx
}

func modelSpec(option ModelOption) string {
	return option.Provider + "/" + option.Model
}

// profileModalContent renders the current wizard step as a selectable list.
func (app *App) profileModalContent() (string, []string, int) {
	state := &app.profile_wizard
	if state.step == profile_step_list {
		profiles := app.getModalInfo().Profiles
		if len(profiles) == 0 {
			return "Profiles",
				[]string{"No profiles configured (add 'profiles:' to config.yaml)."}, 0
		}
		sel := app.seatModalIndex(len(profiles))
		lines := make([]string, len(profiles))
		for idx, profile := range profiles {
			default_tag := ""
			if profile.IsDefault {
				default_tag = " (default)"
			}
			lines[idx] = fmt.Sprintf(
				"%s%s%s · orch %s · sub %s",
				markerFor(idx, sel),
				profile.Name,
				default_tag,
				profile.Orchestrator,
				profile.Subagent,
			)
		}
		return "Profiles", lines, sel
	}
	if len(state.models) == 0 {
		return "Orchestrator Model", []string{"No allowed models."}, 0
	}
	title := "Orchestrator Model"
	active := state.current
	if state.step == profile_step_subagent {
		title = "Subagent Model"
		active = state.subagent
	}
	sel := app.seatModalIndex(len(state.models))
	lines := make([]string, len(state.models))
	for idx, option := range state.models {
		current_tag := ""
		if modelSpec(option) == active {
			current_tag = " (current)"
		}
		lines[idx] = markerFor(idx, sel) + modelSpec(option) + current_tag
	}
	return fmt.Sprintf("%s · %s", title, state.profile), lines, sel
}

// seatModalIndex clamps the cursor into a list so navigation past the end can
// never index out of bounds.
func (app *App) seatModalIndex(count int) int {
	app.modal_idx = min(app.modal_idx, count-1)
	return app.modal_idx
}

func markerFor(idx int, selected int) string {
	if idx == selected {
		return "› "
	}
	return "  "
}

// modalHint returns the key hint shown under the active modal content.
func (app *App) modalHint(active string) string {
	if modalHasFilter(active) {
		return "Type to filter (Ctrl+A/E, Ctrl+W) · Up/Down select · " +
			"Enter confirm · Esc close"
	}
	if active == ModalProfiles && app.profile_wizard.step != profile_step_list {
		return "Up/Down select · Enter confirm · Esc back"
	}
	if active == ModalUsage {
		// Nothing in the allowance list can be activated: it is a read-out.
		return "Esc close"
	}
	return "Up/Down select · Enter confirm · Esc close"
}
