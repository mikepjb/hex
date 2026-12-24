package schedule

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const tick_interval_default = 15 * time.Second

type JobExecutor func(ctx context.Context, job Job, effective_profile string) (string, error)

type Scheduler struct {
	store           *Store
	default_profile string
	executor        JobExecutor
	tick_interval   time.Duration
	now_fn          func() time.Time
	mu              sync.Mutex
	running         map[string]bool
}

func NewScheduler(
	store *Store,
	default_profile string,
	executor JobExecutor,
) *Scheduler {
	return &Scheduler{
		store:           store,
		default_profile: default_profile,
		executor:        executor,
		tick_interval:   tick_interval_default,
		now_fn:          time.Now,
		running:         make(map[string]bool),
	}
}

func (sched *Scheduler) Start(ctx context.Context) {
	ticker := time.NewTicker(sched.tick_interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sched.RunDue(ctx)
		}
	}
}

func (sched *Scheduler) RunDue(ctx context.Context) {
	// Reload from disk so CLI or chat tool edits take effect without daemon restart.
	_ = sched.store.Reload()
	now := sched.now_fn().UTC()
	for _, job := range sched.store.List() {
		if !job.Enabled {
			continue
		}
		interval := time.Duration(job.EverySeconds) * time.Second
		if !job.LastRunAt.IsZero() && now.Sub(job.LastRunAt) < interval {
			continue
		}
		go func(target Job) {
			_, _ = sched.executeJob(ctx, target)
		}(job)
	}
}

func (sched *Scheduler) RunNow(ctx context.Context, job_id string) (string, error) {
	_ = sched.store.Reload()
	job, ok := sched.store.Get(job_id)
	if !ok {
		return "", fmt.Errorf("scheduled job %q not found", job_id)
	}
	return sched.executeJob(ctx, job)
}

func (sched *Scheduler) executeJob(ctx context.Context, job Job) (string, error) {
	if sched.executor == nil {
		return "", errors.New("scheduler has no executor configured")
	}
	sched.mu.Lock()
	if sched.running[job.ID] {
		sched.mu.Unlock()
		return "", fmt.Errorf("job %q is already running", job.ID)
	}
	sched.running[job.ID] = true
	sched.mu.Unlock()

	defer func() {
		sched.mu.Lock()
		delete(sched.running, job.ID)
		sched.mu.Unlock()
	}()

	effective := job.EffectiveProfile(sched.default_profile)
	summary, err := sched.executor(ctx, job, effective)
	run_at := sched.now_fn().UTC()
	if err != nil {
		_ = sched.store.RecordRun(job.ID, run_at, "error: "+err.Error(), summary)
		return "", err
	}
	_ = sched.store.RecordRun(job.ID, run_at, "ok", summary)
	return summary, nil
}
