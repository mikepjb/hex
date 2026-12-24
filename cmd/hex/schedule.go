package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/engine"
	"hex/internal/schedule"
	"hex/internal/server"
)

func runSchedule(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hex schedule <list|add|remove|run>")
		return 2
	}
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule: %v\n", err)
		return 1
	}
	store, err := schedule.OpenStore(data_dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule: %v\n", err)
		return 1
	}

	switch args[0] {
	case "list":
		return runScheduleList(store)
	case "add":
		return runScheduleAdd(store, args[1:])
	case "remove":
		return runScheduleRemove(store, args[1:])
	case "run":
		return runScheduleNow(data_dir, store, args[1:])
	default:
		fmt.Fprintf(os.Stderr, "hex schedule: unknown subcommand %q\n", args[0])
		return 2
	}
}

func runScheduleList(store *schedule.Store) int {
	jobs := store.List()
	if len(jobs) == 0 {
		fmt.Println("no scheduled jobs")
		return 0
	}
	for _, job := range jobs {
		profile := job.Profile
		if profile == "" {
			profile = "(server-default)"
		}
		fmt.Printf(
			"%s  %-18s every=%ds  profile=%s  dir=%s  status=%s\n",
			job.ID, job.Name, job.EverySeconds, profile, job.WorkDir, job.LastStatus,
		)
	}
	return 0
}

func runScheduleAdd(store *schedule.Store, args []string) int {
	fs := flag.NewFlagSet("schedule add", flag.ContinueOnError)
	name := fs.String("name", "", "job name")
	dir := fs.String("dir", "", "working directory for the job")
	every := fs.String("every", "30m", "repeat interval (e.g. 30m, 1h)")
	prompt_text := fs.String("prompt", "", "prompt to execute")
	profile := fs.String("profile", "", "optional profile override")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	work_dir := strings.TrimSpace(*dir)
	if work_dir == "" {
		work_dir, _ = os.Getwd()
	}
	secs, err := schedule.ParseIntervalSeconds(*every)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule add: %v\n", err)
		return 2
	}
	job, err := store.Add(schedule.Job{
		Name:         *name,
		WorkDir:      work_dir,
		Prompt:       *prompt_text,
		EverySeconds: secs,
		Profile:      *profile,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule add: %v\n", err)
		return 1
	}
	fmt.Printf("added %s (%s)\n", job.ID, job.Name)
	return 0
}

func runScheduleRemove(store *schedule.Store, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hex schedule remove <job_id>")
		return 2
	}
	if err := store.Delete(args[0]); err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule remove: %v\n", err)
		return 1
	}
	fmt.Printf("removed %s\n", args[0])
	return 0
}

func runScheduleNow(data_dir string, store *schedule.Store, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: hex schedule run <job_id>")
		return 2
	}
	job_id := args[0]
	ctx := context.Background()

	// Prefer the running daemon so unlocked in-memory auth and server profile apply.
	if health, err := server.DaemonStatus(ctx, data_dir); err == nil && health.OK {
		client := server.NewUnixClient(server.SocketPath(data_dir))
		summary, run_err := client.RunSchedule(ctx, job_id)
		if run_err != nil {
			fmt.Fprintf(os.Stderr, "hex schedule run: %v\n", run_err)
			return 1
		}
		fmt.Println(summary)
		return 0
	}

	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule run: %v\n", err)
		return 1
	}
	auth_store, err := auth.Open(auth.Path(cfg_path, os.Getenv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule run: %v\n", err)
		return 1
	}
	sched := schedule.NewScheduler(store, "", makeJobExecutor(data_dir, auth_store))
	summary, err := sched.RunNow(ctx, job_id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex schedule run: %v\n", err)
		return 1
	}
	fmt.Println(summary)
	return 0
}

func makeJobExecutor(data_dir string, auth_store *auth.Store) schedule.JobExecutor {
	return func(ctx context.Context, job schedule.Job, effective_profile string) (string, error) {
		eng, _, _, err := buildRuntimeWithAuth(data_dir, effective_profile, job.WorkDir, auth_store)
		if err != nil {
			return "", err
		}
		if err := eng.SendPrompt(ctx, job.Prompt); err != nil {
			return "", err
		}
		snap := eng.Snapshot()
		for idx := len(snap.Session.Entries) - 1; idx >= 0; idx-- {
			entry := snap.Session.Entries[idx]
			if entry.Kind == engine.EntryAssistant && strings.TrimSpace(entry.Content) != "" {
				return entry.Content, nil
			}
		}
		return "completed", nil
	}
}
