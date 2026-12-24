package schedule

import (
	"context"
	"testing"
	"time"
)

func TestStorePersistAndProfileInheritance(t *testing.T) {
	data_dir := t.TempDir()
	store, err := OpenStore(data_dir)
	if err != nil {
		t.Fatal(err)
	}

	secs, err := ParseIntervalSeconds("30m")
	if err != nil || secs != 1800 {
		t.Fatalf("unexpected interval parse: %d, err=%v", secs, err)
	}
	if _, err := ParseIntervalSeconds("10s"); err == nil {
		t.Fatal("expected interval < 60s to fail")
	}

	job_default, err := store.Add(Job{
		Name:         "notes-scan",
		WorkDir:      t.TempDir(),
		Prompt:       "check for new issues",
		EverySeconds: secs,
	})
	if err != nil {
		t.Fatal(err)
	}
	job_custom, err := store.Add(Job{
		Name:         "work-triage",
		WorkDir:      t.TempDir(),
		Prompt:       "summarize open PRs",
		EverySeconds: secs,
		Profile:      "work",
	})
	if err != nil {
		t.Fatal(err)
	}

	reloaded, err := OpenStore(data_dir)
	if err != nil || len(reloaded.List()) != 2 {
		t.Fatalf("expected 2 persisted jobs, got %d (err=%v)", len(reloaded.List()), err)
	}
	if got := job_default.EffectiveProfile("personal"); got != "personal" {
		t.Fatalf("expected inherited server profile 'personal', got %q", got)
	}
	if got := job_custom.EffectiveProfile("personal"); got != "work" {
		t.Fatalf("expected job override profile 'work', got %q", got)
	}

	if err := reloaded.Delete(job_default.ID); err != nil {
		t.Fatal(err)
	}
	if len(reloaded.List()) != 1 {
		t.Fatalf("expected 1 remaining job, got %d", len(reloaded.List()))
	}
}

func TestSchedulerRunNowAndDueTiming(t *testing.T) {
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	job, err := store.Add(Job{
		Name:         "digest",
		WorkDir:      t.TempDir(),
		Prompt:       "summarize activity",
		EverySeconds: 1800,
	})
	if err != nil {
		t.Fatal(err)
	}

	seen_profile := ""
	sched := NewScheduler(store, "personal", func(
		_ context.Context,
		j Job,
		effective_profile string,
	) (string, error) {
		seen_profile = effective_profile
		return "ran " + j.Name, nil
	})
	fixed_now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	sched.now_fn = func() time.Time { return fixed_now }

	summary, err := sched.RunNow(context.Background(), job.ID)
	if err != nil || summary != "ran digest" || seen_profile != "personal" {
		t.Fatalf(
			"unexpected RunNow result: summary=%q profile=%q err=%v",
			summary, seen_profile, err,
		)
	}

	updated, ok := store.Get(job.ID)
	if !ok || updated.LastStatus != "ok" || !updated.LastRunAt.Equal(fixed_now) {
		t.Fatalf("unexpected updated job state: %+v", updated)
	}
}
