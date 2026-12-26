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
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		printHelp()
		return 0
	}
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
		fmt.Fprintf(os.Stderr, "hex: unknown command %q (run 'hex --help')\n", args[0])
		return 2
	}
}

func printHelp() {
	fmt.Print(`hex - minimal Go coding agent harness

Usage:
  hex [--profile <name>]                Start interactive chat TUI
  hex auth <login|set|status>           Manage provider OAuth logins & API keys
  hex serve [--profile <name>] [flags]  Start background daemon (--foreground, --listen, --status)
  hex schedule <add|list|remove|run>    Manage scheduled background jobs
  hex --help                            Show this help

Chat Keybindings:
  Enter             Send prompt / run slash command
  Ctrl+J / Alt+Ent  Insert newline in multiline composer
  Alt+M             Switch session model (filtered by active profile)
  Alt+S             Settings & provider auth status modal
  Ctrl+X            Expand/collapse subagent details
  Left click        Toggle subagent details (drag copies text)
  Ctrl+/ / Alt+H    Show keybindings & slash commands modal
  Modal Up/Down     Ctrl+J/K or Ctrl+N/P move · type to fuzzy filter models
  Tab / Up / Down   Autocomplete / commands & @ file mentions
  Up / Down / C-P/N Cycle prompt history or move wrapped input lines
  Ctrl+A / Ctrl+E   Start / end of line (Ctrl+U / Ctrl+K kill line)
  Ctrl+W            Kill previous word (Alt+BS readline word, Alt+D forward)
  Alt+B / Alt+F     Move back / forward one word; Ctrl+Y yanks last kill
  Ctrl+L / Ctrl+D   Redraw screen / delete char (quit when input empty)
  PgUp / PgDn       Scroll chat (mouse wheel & drag-to-copy supported)
  Esc               Cancel active turn or close modal
  Ctrl+Z            Suspend to shell (fg to resume)
  Ctrl+C / Ctrl+Q   Quit

Slash Commands:
  /models  /settings  /tasks  /help  /skill <name>  /copy  /new  /sessions  /load <id>

Config & Data:
  ~/.config/hex/config.yaml   Profiles, providers, models, accent color
  ~/.config/hex/auth.json     OAuth tokens & API keys (0600, sandbox-protected)
  ~/.config/hex/models.yaml   Cached provider model catalogs
`)
}

func runTUI(args []string) int {
	fs := flag.NewFlagSet("hex", flag.ContinueOnError)
	fs.Usage = printHelp
	profile := fs.String("profile", "", "config profile name")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	work_dir, _ := os.Getwd()
	rt, err := buildRuntimeFull(data_dir, *profile, work_dir, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := tui.NewApp(rt.engine, rt.accent)
	app.SetModalInfo(rt.modalInfo())
	app.SetHistoryPath(filepath.Join(data_dir, "history.txt"))
	rt.refreshModelsAsync(ctx, app)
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
			"hex daemon running (pid=%d profile=%s)\n",
			health.PID,
			health.DefaultProfile,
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
	eng, auth_store, _, err := buildRuntime(data_dir, profile)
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

	srv := server.New(eng)
	if sched_store, sched_err := schedule.OpenStore(data_dir); sched_err == nil {
		default_profile := eng.Snapshot().Session.Profile
		sched := schedule.NewScheduler(
			sched_store,
			default_profile,
			makeJobExecutor(data_dir, auth_store),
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
) (*engine.Engine, *auth.Store, string, error) {
	work_dir, _ := os.Getwd()
	return buildRuntimeWithAuth(data_dir, profile_name, work_dir, nil)
}

type runtimeBundle struct {
	engine      *engine.Engine
	auth_store  *auth.Store
	cfg         config.Config
	profile     config.ResolvedProfile
	cache       *config.ModelCache
	hostname    string
	accent      string
	buildClient func(config.ModelChoice) (provider.Client, error)
}

func buildRuntimeWithAuth(
	data_dir string,
	profile_name string,
	work_dir string,
	auth_store *auth.Store,
) (*engine.Engine, *auth.Store, string, error) {
	rt, err := buildRuntimeFull(data_dir, profile_name, work_dir, auth_store)
	if err != nil {
		return nil, nil, "", err
	}
	return rt.engine, rt.auth_store, rt.accent, nil
}

func buildRuntimeFull(
	data_dir string,
	profile_name string,
	work_dir string,
	auth_store *auth.Store,
) (*runtimeBundle, error) {
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		return nil, err
	}
	if auth_store == nil {
		auth_store, err = auth.Open(auth.Path(cfg_path, os.Getenv))
		if err != nil {
			return nil, err
		}
	}
	cache, _ := config.LoadModelCache(config.CachePath(cfg_path))
	hostname, _ := os.Hostname()
	resolved_profile, err := cfg.ResolveProfile(profile_name, hostname)
	if err != nil {
		return nil, err
	}
	buildClient := makeClientBuilder(cfg, auth_store, resolved_profile, hostname)
	orch_client, err := buildClient(resolved_profile.Orchestrator)
	if err != nil {
		return nil, err
	}
	registry, prompt_opts, err := buildToolRegistry(
		cfg_path, data_dir, work_dir, cfg.SystemPrompt, resolved_profile, buildClient,
	)
	if err != nil {
		return nil, err
	}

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
	registry.SetSubagentCallbacks(
		eng.StartSubagent,
		eng.AppendSubagentChild,
	)
	return &runtimeBundle{
		engine: eng, auth_store: auth_store, cfg: cfg, profile: resolved_profile,
		cache: cache, hostname: hostname, accent: cfg.AccentColor, buildClient: buildClient,
	}, nil
}

func buildToolRegistry(
	cfg_path string,
	data_dir string,
	work_dir string,
	custom_prompt string,
	profile config.ResolvedProfile,
	build_client func(config.ModelChoice) (provider.Client, error),
) (*tools.Registry, prompt.Options, error) {
	executable, _ := os.Executable()
	registry, err := tools.NewRegistry(work_dir, executable)
	if err != nil {
		return nil, prompt.Options{}, err
	}
	if sched_store, sched_err := schedule.OpenStore(data_dir); sched_err == nil {
		registry.SetScheduleStore(sched_store)
	}
	prompt_opts := prompt.Options{
		ConfigDir:    filepath.Dir(cfg_path),
		WorkDir:      work_dir,
		CustomPrompt: custom_prompt,
	}
	wireSubagentRunner(registry, profile, build_client, prompt_opts, work_dir)
	return registry, prompt_opts, nil
}

func (rt *runtimeBundle) allowedModels() []tui.ModelOption {
	seen := map[string]bool{}
	var models []tui.ModelOption
	addModel := func(choice config.ModelChoice) {
		key := choice.Provider + "/" + choice.Model
		if choice.Provider == "" || choice.Model == "" || seen[key] {
			return
		}
		if rt.profile.AllowChoice(choice, rt.cfg, rt.hostname) == nil {
			seen[key] = true
			models = append(models, tui.ModelOption{Provider: choice.Provider, Model: choice.Model})
		}
	}
	addModel(rt.profile.Orchestrator)
	addModel(rt.profile.Subagent)
	for _, choice := range rt.profile.Models {
		addModel(choice)
	}
	for _, choice := range rt.cfg.Models {
		addModel(choice)
	}
	if rt.cache != nil {
		for _, prov_name := range sortedProviderNames(rt.cfg.Providers) {
			for _, model_id := range rt.cache.Models(prov_name) {
				addModel(config.ModelChoice{Provider: prov_name, Model: model_id})
			}
		}
	}
	return models
}

func (rt *runtimeBundle) modalInfo() tui.ModalInfo {
	names := sortedProviderNames(rt.cfg.Providers)
	providers := make([]tui.ProviderStatus, 0, len(names))
	for _, name := range names {
		prov := rt.cfg.Providers[name]
		providers = append(providers, tui.ProviderStatus{
			Name:    name,
			BaseURL: prov.BaseURL,
			Auth:    rt.auth_store.Status(name, prov.APIKeyEnv, os.Getenv),
			Allowed: rt.cfg.ProviderAllowed(name, rt.hostname),
		})
	}
	return tui.ModalInfo{
		ProfileName:  rt.profile.Name,
		Orchestrator: rt.profile.Orchestrator.Provider + "/" + rt.profile.Orchestrator.Model,
		Subagent:     rt.profile.Subagent.Provider + "/" + rt.profile.Subagent.Model,
		Models:       rt.allowedModels(),
		Providers:    providers,
	}
}

func (rt *runtimeBundle) refreshModelsAsync(ctx context.Context, app *tui.App) {
	if rt.cache == nil {
		return
	}
	for _, name := range sortedProviderNames(rt.cfg.Providers) {
		prov_cfg := rt.cfg.Providers[name]
		if !rt.cfg.ProviderAllowed(name, rt.hostname) {
			continue
		}
		status := rt.auth_store.Status(name, prov_cfg.APIKeyEnv, os.Getenv)
		if prov_cfg.APIKeyEnv != "" && status == "none" {
			continue
		}
		prov_name := name
		fetcher := func(fetch_ctx context.Context) ([]string, error) {
			token, _ := rt.auth_store.ResolveBearer(
				fetch_ctx, prov_name, prov_cfg.APIKeyEnv, os.Getenv,
			)
			client, err := provider.NewClient(prov_cfg, token, nil)
			if err != nil {
				return nil, err
			}
			return client.ListModels(fetch_ctx)
		}
		done := rt.cache.RefreshAsync(ctx, prov_name, fetcher)
		go func() {
			if err := <-done; err == nil {
				app.UpdateModalModels(rt.allowedModels())
			}
		}()
	}
}

func sortedProviderNames(providers map[string]config.Provider) []string {
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func makeClientBuilder(
	cfg config.Config,
	auth_store *auth.Store,
	profile config.ResolvedProfile,
	hostname string,
) func(config.ModelChoice) (provider.Client, error) {
	return func(choice config.ModelChoice) (provider.Client, error) {
		if err := profile.AllowChoice(choice, cfg, hostname); err != nil {
			return nil, err
		}
		prov_cfg := cfg.Providers[choice.Provider]
		token, _ := auth_store.ResolveBearer(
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
