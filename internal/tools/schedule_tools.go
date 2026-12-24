package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/schedule"
)

func scheduleToolSpecs() []provider.ToolSpec {
	return []provider.ToolSpec{
		{
			Name:        "schedule_create",
			Description: "Create a recurring background job scoped to a directory.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"name":{"type":"string"},` +
					`"work_dir":{"type":"string"},"prompt":{"type":"string"},` +
					`"every":{"type":"string","description":"interval like 30m, 1h, 24h"},` +
					`"profile":{"type":"string"}},"required":["name","prompt","every"]}`,
			),
		},
		{
			Name:        "schedule_list",
			Description: "List configured background scheduled jobs.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
		},
		{
			Name:        "schedule_delete",
			Description: "Delete a scheduled background job by ID.",
			Parameters: json.RawMessage(
				`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`,
			),
		},
	}
}

func (reg *Registry) execScheduleCreate(raw_args string) engine.ToolExecution {
	store := reg.scheduleStore()
	if store == nil {
		return toolError("schedule_create", errors.New("schedule store is not configured"))
	}
	var args struct {
		Name    string `json:"name"`
		WorkDir string `json:"work_dir"`
		Prompt  string `json:"prompt"`
		Every   string `json:"every"`
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("schedule_create", err)
	}
	secs, err := schedule.ParseIntervalSeconds(args.Every)
	if err != nil {
		return toolError("schedule_create", err)
	}
	work_dir := strings.TrimSpace(args.WorkDir)
	if work_dir == "" {
		work_dir = reg.policy.WorkDir
	}
	job, err := store.Add(schedule.Job{
		Name:         args.Name,
		WorkDir:      work_dir,
		Prompt:       args.Prompt,
		EverySeconds: secs,
		Profile:      args.Profile,
	})
	if err != nil {
		return toolError("schedule_create", err)
	}
	return engine.ToolExecution{
		Output: fmt.Sprintf(
			"created %s (%s, every %ds in %s)",
			job.ID, job.Name, job.EverySeconds, job.WorkDir,
		),
		Summary: "schedule_create " + job.Name,
	}
}

func (reg *Registry) execScheduleList() engine.ToolExecution {
	store := reg.scheduleStore()
	if store == nil {
		return toolError("schedule_list", errors.New("schedule store is not configured"))
	}
	_ = store.Reload()
	jobs := store.List()
	if len(jobs) == 0 {
		return engine.ToolExecution{Output: "no scheduled jobs", Summary: "schedule_list (0)"}
	}
	raw, err := json.MarshalIndent(jobs, "", "  ")
	if err != nil {
		return toolError("schedule_list", err)
	}
	return engine.ToolExecution{
		Output:  string(raw),
		Summary: fmt.Sprintf("schedule_list (%d)", len(jobs)),
	}
}

func (reg *Registry) execScheduleDelete(raw_args string) engine.ToolExecution {
	store := reg.scheduleStore()
	if store == nil {
		return toolError("schedule_delete", errors.New("schedule store is not configured"))
	}
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(raw_args), &args); err != nil {
		return toolError("schedule_delete", err)
	}
	if err := store.Delete(strings.TrimSpace(args.ID)); err != nil {
		return toolError("schedule_delete", err)
	}
	return engine.ToolExecution{
		Output:  "deleted " + args.ID,
		Summary: "schedule_delete " + args.ID,
	}
}
