package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/term"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/engine"
	"hex/internal/prompt"
	"hex/internal/provider"
	"hex/internal/sandbox"
	"hex/internal/schedule"
	"hex/internal/server"
	"hex/internal/tools"
	"hex/internal/tui"
	"hex/internal/verify"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return runTUI(args)
	}
	switch args[0] {
	case "auth":
		return runAuth(args[1:])
	case "serve":
		return runServe(args[1:])
	case "schedule":
		return runSchedule(args[1:])
	case "__verify":
		return runVerify()
	case "__sandbox":
		return runSandboxHelper(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "hex: unknown command %q\n", args[0])
		return 2
	}
}

func runTUI(args []string) int {
	fs := flag.NewFlagSet("hex", flag.ContinueOnError)
	profile := fs.String("profile", "", "config profile name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	vault := auth.NewVault(auth.Path(cfg_path, os.Getenv))
	if vault.Exists() && term.IsTerminal(int(os.Stdin.Fd())) {
		pass, pass_err := promptSecret("Vault passphrase (Enter to skip): ")
		if pass_err == nil && len(pass) > 0 {
			if unlock_err := vault.Unlock(pass); unlock_err != nil {
				fmt.Fprintf(os.Stderr, "hex: vault unlock failed: %v\n", unlock_err)
			}
			clear(pass)
		}
	}

	work_dir, _ := os.Getwd()
	eng, _, accent, modal_info, err := buildRuntimeFull(data_dir, *profile, work_dir, vault)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := tui.NewApp(eng, accent)
	app.SetModalInfo(modal_info)
	if err := tui.RunTerminal(ctx, app); err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	return 0
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	foreground := fs.Bool("foreground", false, "run server in the foreground")
	stop := fs.Bool("stop", false, "stop the running background daemon")
	status := fs.Bool("status", false, "check status of the background daemon")
	listen := fs.String("listen", "", "optional loopback HTTP listen address")
	profile := fs.String("profile", "", "default config profile for server and jobs")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: %v\n", err)
		return 1
	}
	if *stop {
		if err := server.StopDaemon(context.Background(), data_dir); err != nil {
			fmt.Fprintf(os.Stderr, "hex serve --stop: %v\n", err)
			return 1
		}
		fmt.Println("hex daemon stopped")
		return 0
	}
	if *status {
		health, err := server.DaemonStatus(context.Background(), data_dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hex daemon not running: %v\n", err)
			return 1
		}
		fmt.Printf(
			"hex daemon running (pid=%d profile=%s auth_unlocked=%v)\n",
			health.PID,
			health.DefaultProfile,
			health.AuthUnlocked,
		)
		return 0
	}
	if !*foreground {
		return launchDaemon(data_dir, *listen, *profile)
	}
	return runServeForeground(data_dir, *listen, *profile)
}

func launchDaemon(data_dir string, listen string, profile string) int {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: resolve executable: %v\n", err)
		return 1
	}
	var extra_args []string
	if listen != "" {
		extra_args = append(extra_args, "--listen", listen)
	}
	if profile != "" {
		extra_args = append(extra_args, "--profile", profile)
	}
	health, err := server.StartDaemon(context.Background(), executable, data_dir, extra_args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: %v\n", err)
		return 1
	}
	fmt.Printf(
		"hex daemon started (pid=%d profile=%s socket=%s)\n",
		health.PID,
		health.DefaultProfile,
		server.SocketPath(data_dir),
	)
	return 0
}

func runServeForeground(data_dir string, listen string, profile string) int {
	eng, vault, _, err := buildRuntime(data_dir, profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: %v\n", err)
		return 1
	}
	if err := server.WritePIDFile(data_dir, os.Getpid()); err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: write pid: %v\n", err)
		return 1
	}
	defer server.RemovePIDFile(data_dir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(eng, vault)
	if sched_store, sched_err := schedule.OpenStore(data_dir); sched_err == nil {
		default_profile := eng.Snapshot().Session.Profile
		sched := schedule.NewScheduler(
			sched_store,
			default_profile,
			makeJobExecutor(data_dir, vault),
		)
		srv.SetScheduler(sched_store, sched)
		go sched.Start(ctx)
	}
	if listen != "" {
		go func() {
			if tcp_err := srv.ServeTCP(ctx, listen); tcp_err != nil {
				fmt.Fprintf(os.Stderr, "hex serve tcp: %v\n", tcp_err)
			}
		}()
	}
	if err := srv.ServeUnix(ctx, server.SocketPath(data_dir)); err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: %v\n", err)
		return 1
	}
	return 0
}

func buildRuntime(
	data_dir string,
	profile_name string,
) (*engine.Engine, *auth.Vault, string, error) {
	work_dir, _ := os.Getwd()
	return buildRuntimeWithVault(data_dir, profile_name, work_dir, nil)
}

func buildRuntimeWithVault(
	data_dir string,
	profile_name string,
	work_dir string,
	vault *auth.Vault,
) (*engine.Engine, *auth.Vault, string, error) {
	eng, resolved_vault, accent, _, err := buildRuntimeFull(data_dir, profile_name, work_dir, vault)
	return eng, resolved_vault, accent, err
}

func buildRuntimeFull(
	data_dir string,
	profile_name string,
	work_dir string,
	vault *auth.Vault,
) (*engine.Engine, *auth.Vault, string, tui.ModalInfo, error) {
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		return nil, nil, "", tui.ModalInfo{}, err
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		return nil, nil, "", tui.ModalInfo{}, err
	}
	if vault == nil {
		vault = auth.NewVault(auth.Path(cfg_path, os.Getenv))
	}
	hostname, _ := os.Hostname()

	resolved_profile, err := cfg.ResolveProfile(profile_name, hostname)
	if err != nil {
		return nil, nil, "", tui.ModalInfo{}, err
	}
	buildClient := makeClientBuilder(cfg, vault, resolved_profile, hostname)
	orch_client, err := buildClient(resolved_profile.Orchestrator)
	if err != nil {
		return nil, nil, "", tui.ModalInfo{}, err
	}
	executable, _ := os.Executable()
	registry, err := tools.NewRegistry(work_dir, executable)
	if err != nil {
		return nil, nil, "", tui.ModalInfo{}, err
	}
	if sched_store, sched_err := schedule.OpenStore(data_dir); sched_err == nil {
		registry.SetScheduleStore(sched_store)
	}

	prompt_opts := prompt.Options{
		ConfigDir:    filepath.Dir(cfg_path),
		WorkDir:      work_dir,
		CustomPrompt: cfg.SystemPrompt,
	}
	wireSubagentRunner(registry, resolved_profile, buildClient, prompt_opts, work_dir)

	eng := engine.New(engine.Options{
		ProfileName:      resolved_profile.Name,
		ProviderName:     resolved_profile.Orchestrator.Provider,
		ModelName:        resolved_profile.Orchestrator.Model,
		SystemPrompt:     prompt.BuildOrchestratorPrompt(prompt_opts),
		WorkDir:          work_dir,
		Client:           orch_client,
		Tools:            registry,
		Store:            engine.NewSessionStore(data_dir),
		ContextTokensMax: uint64(cfg.ContextTokensMax),
		ToolRoundsMax:    cfg.ToolRoundsMax,
		ModelSwitcher: func(prov_name string, model_name string) (provider.Client, error) {
			return buildClient(config.ModelChoice{Provider: prov_name, Model: model_name})
		},
		Verifier: func(ctx context.Context, dir string) (verify.Report, error) {
			return verify.Verify(ctx, verify.DefaultOptions(dir))
		},
	})
	registry.SetTodoCallback(eng.SetTodos)
	modal_info := buildModalInfo(cfg, vault, resolved_profile, hostname)
	return eng, vault, cfg.AccentColor, modal_info, nil
}

func buildModalInfo(
	cfg config.Config,
	vault *auth.Vault,
	profile config.ResolvedProfile,
	hostname string,
) tui.ModalInfo {
	seen := map[string]bool{}
	var models []tui.ModelOption
	addModel := func(choice config.ModelChoice) {
		key := choice.Provider + "/" + choice.Model
		if choice.Provider == "" || choice.Model == "" || seen[key] {
			return
		}
		if profile.AllowChoice(choice, cfg, hostname) == nil {
			seen[key] = true
			models = append(models, tui.ModelOption{Provider: choice.Provider, Model: choice.Model})
		}
	}
	addModel(profile.Orchestrator)
	addModel(profile.Subagent)
	for _, choice := range profile.Models {
		addModel(choice)
	}
	for _, choice := range cfg.Models {
		addModel(choice)
	}

	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	providers := make([]tui.ProviderStatus, 0, len(names))
	for _, name := range names {
		prov := cfg.Providers[name]
		providers = append(providers, tui.ProviderStatus{
			Name:    name,
			BaseURL: prov.BaseURL,
			Auth:    vault.Status(name, prov.APIKeyEnv, os.Getenv),
			Allowed: cfg.ProviderAllowed(name, hostname),
		})
	}
	return tui.ModalInfo{
		ProfileName:  profile.Name,
		Orchestrator: profile.Orchestrator.Provider + "/" + profile.Orchestrator.Model,
		Subagent:     profile.Subagent.Provider + "/" + profile.Subagent.Model,
		Models:       models,
		Providers:    providers,
	}
}

func makeClientBuilder(
	cfg config.Config,
	vault *auth.Vault,
	profile config.ResolvedProfile,
	hostname string,
) func(config.ModelChoice) (provider.Client, error) {
	return func(choice config.ModelChoice) (provider.Client, error) {
		if err := profile.AllowChoice(choice, cfg, hostname); err != nil {
			return nil, err
		}
		prov_cfg := cfg.Providers[choice.Provider]
		token, _ := vault.ResolveBearer(
			context.Background(),
			choice.Provider,
			prov_cfg.APIKeyEnv,
			os.Getenv,
		)
		return provider.NewClient(prov_cfg, token, nil)
	}
}

func wireSubagentRunner(
	registry *tools.Registry,
	profile config.ResolvedProfile,
	build_client func(config.ModelChoice) (provider.Client, error),
	prompt_opts prompt.Options,
	work_dir string,
) {
	sub_prompt := prompt.BuildSubagentPrompt(prompt_opts)
	registry.SetSubagentRunner(func(
		ctx context.Context,
		req tools.SubagentRequest,
	) (tools.SubagentResult, error) {
		choice := profile.Subagent
		if req.Model != "" {
			parsed, err := config.ParseModelSpec(req.Model)
			if err != nil {
				return tools.SubagentResult{}, err
			}
			choice = parsed
		}
		sub_client, err := build_client(choice)
		if err != nil {
			return tools.SubagentResult{}, err
		}
		return tools.RunSubagent(
			ctx, registry, sub_client, choice.Provider, choice.Model, sub_prompt, work_dir, req,
		)
	})
}

func runSandboxHelper(args []string) int {
	fs := flag.NewFlagSet("__sandbox", flag.ContinueOnError)
	work_dir := fs.String("workdir", "", "workspace directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if *work_dir == "" || len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "hex __sandbox: workdir and command are required")
		return 2
	}
	policy, err := sandbox.DefaultPolicy(*work_dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex __sandbox: %v\n", err)
		return 1
	}
	if err := sandbox.RunHelper(policy, rest[0]); err != nil {
		fmt.Fprintf(os.Stderr, "hex __sandbox: %v\n", err)
		return 1
	}
	return 0
}

func runVerify() int {
	work_dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex verify: %v\n", err)
		return 1
	}
	report, err := verify.Verify(context.Background(), verify.DefaultOptions(work_dir))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex verify: %v\n", err)
		return 1
	}
	for _, diagnostic := range report.Diagnostics {
		fmt.Println(diagnostic.Format())
	}
	if report.HasErrors() {
		return 1
	}
	return 0
}
