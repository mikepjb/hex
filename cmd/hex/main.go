package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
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
	"hex/internal/usage"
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
	case "mcp":
		return runMCP(args[1:])
	case "serve":
		return runServe(args[1:])
	case "schedule":
		return runSchedule(args[1:])
	case "sessions":
		return runSessions(args[1:])
	case "usage":
		return runUsage(args[1:])
	case "doctor":
		return runDoctor(args[1:])
	case "verify":
		return runVerify()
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
  hex --resume <session_id>             Restore a saved session at startup
  hex --control-socket                  Also serve JSON API + live frames on a socket
  hex sessions                          List saved sessions (id, age, title, model)
  hex auth <login|set|status>           Manage provider OAuth logins & API keys
  hex mcp <list|tools|login|logout|add> Manage remote MCP tool servers
  hex serve [--profile <name>] [flags]  Start background daemon (--foreground, --listen, --status)
  hex schedule <add|list|remove|run>    Manage scheduled background jobs
  hex usage                             Show remaining allowance per provider
  hex doctor [--json]                   Probe verification tools; non-zero if any missing
  hex verify                            Run diff-scoped verification checks
  hex --help                            Show this help

Chat Keybindings:
  Enter             Send prompt / run slash command
  Ctrl+J / Alt+Ent  Insert newline in multiline composer
  Alt+M             Switch session model (filtered by active profile)
  Alt+S             Settings & provider auth status modal
  Alt+U             Account allowances & session usage modal
  Ctrl+O            Cycle to the next configured profile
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
  Ctrl+Q            Quit

Slash Commands:
  /models  /settings  /tasks  /usage  /verify  /help  /skill <name>  /copy  /new
  /sessions  /load <id>

Config & Data:
  ~/.config/hex/config.yaml   Profiles, providers, models, accent color,
                              verify: (checks and heuristic rules) and lsp:
                              (language servers)
  ~/.config/hex/auth.json     OAuth tokens & API keys (0600, sandbox-protected)
  ~/.config/hex/models.yaml   Cached provider model catalogs
  ($XDG_CONFIG_HOME/hex when XDG_CONFIG_HOME is set; ~/.config/hex on
  every platform, macOS included)
`)
}

func runTUI(args []string) int {
	fs := flag.NewFlagSet("hex", flag.ContinueOnError)
	fs.Usage = printHelp
	profile := fs.String("profile", "", "config profile name")
	var resume resumeFlag
	fs.Var(&resume, "resume",
		"restore a session at startup: <id>, or no argument for the most recent")
	control_socket := fs.Bool(
		"control-socket",
		false,
		"publish the JSON API and rendered frames on <data_dir>/hex-tui.sock",
	)
	if err := fs.Parse(normalizeResumeArgs(args)); err != nil {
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
	// Language servers started by verification stop when Hex does: on an
	// interrupt the reaper tears them down, and an idle one is evicted rather
	// than held for the life of the process.
	verify.BindLSP(ctx)

	app := tui.NewApp(rt.engine, rt.accent)
	app.SetModalInfo(rt.modalInfo())
	if resume.set {
		arg, arg_err := resumeSessionArg(resume, fs.Args())
		if arg_err != nil {
			fmt.Fprintf(os.Stderr, "hex --resume: %v\n", arg_err)
			return 1
		}
		session_id, err := resolveResumeID(data_dir, arg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hex --resume: %v\n", err)
			return 1
		}
		if _, err := rt.engine.DispatchCommand(ctx, engine.Command{
			Action:    "load_session",
			SessionID: session_id,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "hex --resume: %v\n", err)
			return 1
		}
	}
	app.SetHistoryPath(filepath.Join(data_dir, "history.txt"))
	rt.refreshModelsAsync(ctx, app)
	if *control_socket {
		startControlSocket(ctx, rt.engine, data_dir, app)
	}
	if err := tui.RunTerminal(ctx, app); err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	return 0
}

// startControlSocket publishes the same JSON API the daemon serves, plus the
// rendered frame ring, from inside the interactive TUI. Frame recording is
// switched on only here: without a socket to read them, retaining frames would
// be pure cost.
func startControlSocket(
	ctx context.Context,
	eng *engine.Engine,
	data_dir string,
	app *tui.App,
) {
	socket_path := server.ControlSocketPath(data_dir)
	listener, err := server.ListenUnix(socket_path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: control socket: %v\n", err)
		return
	}
	app.SetFrameRecording(true)
	go func() {
		defer func() { _ = os.Remove(socket_path) }()
		if serve_err := server.New(eng).ServeListener(ctx, listener); serve_err != nil {
			fmt.Fprintf(os.Stderr, "hex: control socket: %v\n", serve_err)
		}
	}()
	fmt.Fprintf(os.Stderr, "hex: control socket listening on %s\n", socket_path)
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
		listen_desc := "unix socket only"
		if health.Listen != "" {
			listen_desc = health.Listen + " (loopback)"
		}
		fmt.Printf(
			"hex daemon running (pid=%d profile=%s listen=%s)\n",
			health.PID,
			health.DefaultProfile,
			listen_desc,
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
	work_dir, _ := os.Getwd()
	rt, err := buildRuntimeFull(data_dir, profile, work_dir, nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: %v\n", err)
		return 1
	}
	listen_addr, err := resolveListenAddr(listen, rt.cfg.Server.Listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: %v\n", err)
		return 1
	}
	eng := rt.engine
	auth_store := rt.auth_store
	if err := server.WritePIDFile(data_dir, os.Getpid()); err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: write pid: %v\n", err)
		return 1
	}
	defer server.RemovePIDFile(data_dir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Language servers started by verification stop when Hex does: on an
	// interrupt the reaper tears them down, and an idle one is evicted rather
	// than held for the life of the process.
	verify.BindLSP(ctx)

	srv := server.New(eng)
	srv.SetListenAddr(listen_addr)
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
	if listen_addr != "" {
		go func() {
			if tcp_err := srv.ServeTCP(ctx, listen_addr); tcp_err != nil {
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

// resolveListenAddr prefers an explicit --listen flag over the YAML
// server.listen setting, and rejects any non-loopback address before the
// daemon starts listening.
func resolveListenAddr(flag_listen string, cfg_listen string) (string, error) {
	if addr := strings.TrimSpace(flag_listen); addr != "" {
		if err := config.ValidateLoopbackAddr(addr); err != nil {
			return "", fmt.Errorf("--listen: %w", err)
		}
		return addr, nil
	}
	addr := strings.TrimSpace(cfg_listen)
	if err := config.ValidateLoopbackAddr(addr); err != nil {
		return "", err
	}
	return addr, nil
}

type runtimeBundle struct {
	engine      *engine.Engine
	auth_store  *auth.Store
	cfg_path    string
	cfg_mu      sync.RWMutex
	cfg         config.Config
	profile     config.ResolvedProfile
	cache       *config.ModelCache
	hostname    string
	accent      string
	buildClient func(string, config.ModelChoice) (provider.Client, error)
	subagent    *subagentModel
}

// subagentModel holds the live subagent choice so a profile edit made in the
// TUI applies to delegations started afterwards.
type subagentModel struct {
	mu     sync.RWMutex
	choice config.ModelChoice
}

func (model *subagentModel) set(choice config.ModelChoice) {
	model.mu.Lock()
	model.choice = choice
	model.mu.Unlock()
}

func (model *subagentModel) get() config.ModelChoice {
	model.mu.RLock()
	defer model.mu.RUnlock()
	return model.choice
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
	cfg_path, cfg, auth_store, err := loadRuntimeConfig(auth_store)
	if err != nil {
		return nil, err
	}
	cache, _ := config.LoadModelCache(config.CachePath(cfg_path))
	hostname, _ := os.Hostname()
	resolved_profile, err := cfg.ResolveProfile(profile_name, hostname)
	if err != nil {
		return nil, err
	}
	buildClient := makeClientBuilder(cfg, auth_store, resolved_profile, hostname)
	orch_client, err := buildClient(config.RoleOrchestrator, resolved_profile.Orchestrator)
	if err != nil {
		return nil, err
	}
	subagent := &subagentModel{choice: resolved_profile.Subagent}
	rt := &runtimeBundle{
		auth_store: auth_store, cfg_path: cfg_path, cfg: cfg,
		profile: resolved_profile, cache: cache, hostname: hostname,
		accent: cfg.AccentColor, buildClient: buildClient, subagent: subagent,
	}
	registry, prompt_opts, err := buildAgentTools(
		cfg, cfg_path, data_dir, work_dir, rt.clientBuilder(), subagent, auth_store,
	)
	if err != nil {
		return nil, err
	}
	limits := agentLimits(cfg)

	eng := engine.New(engine.Options{
		ProfileName:      resolved_profile.Name,
		ProviderName:     resolved_profile.Orchestrator.Provider,
		ModelName:        resolved_profile.Orchestrator.Model,
		SystemPrompt:     prompt.BuildOrchestratorPrompt(prompt_opts),
		WorkDir:          work_dir,
		Client:           orch_client,
		Tools:            registry,
		Store:            engine.NewSessionStore(data_dir),
		ContextTokensMax: limits.ContextTokensMax,
		ToolRoundsMax:    limits.ToolRoundsMax,
		ModelSwitcher:    orchestratorSwitcher(rt.clientBuilder()),
		ProfileSwitcher:  profileSwitcher(rt),
		Verifier:         defaultVerifier,
		PassVerifier:     passVerifier,
	})
	registry.SetVerifier(defaultVerifier)
	registry.SetTodoCallback(eng.SetTodos)
	registry.SetSubagentCallbacks(
		eng.StartSubagent,
		eng.AppendSubagentChild,
		eng.SetSubagentUsage,
	)
	registry.SetToolOutput(eng.SetActiveToolOutput)
	rt.engine = eng
	return rt, nil
}

// loadRuntimeConfig reads the config file and opens the auth store, so the
// runtime bundle's setup stays a list of steps rather than a preamble. A store
// handed in by the caller (a test, or a daemon that already opened one) is
// returned unchanged.
func loadRuntimeConfig(
	auth_store *auth.Store,
) (string, config.Config, *auth.Store, error) {
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		return "", config.Config{}, nil, err
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		return "", config.Config{}, nil, err
	}
	if auth_store == nil {
		auth_store, err = auth.Open(auth.Path(cfg_path, os.Getenv))
		if err != nil {
			return "", config.Config{}, nil, err
		}
	}
	return cfg_path, cfg, auth_store, nil
}

// clientBuilder returns a builder that reads the runtime's current client
// builder at call time. Cycling a profile replaces that builder, and the model
// switcher, the subagent runner and every later delegation must resolve
// against the profile the session is actually on, not the one it started on.
func (rt *runtimeBundle) clientBuilder() func(string, config.ModelChoice) (provider.Client, error) {
	return func(role string, choice config.ModelChoice) (provider.Client, error) {
		rt.cfg_mu.RLock()
		build := rt.buildClient
		rt.cfg_mu.RUnlock()
		if build == nil {
			return nil, errors.New("client builder is not configured")
		}
		return build(role, choice)
	}
}

// profileSwitcher resolves the next configured profile for the engine and
// rebuilds the client builder against it, so a cycled profile also governs
// which models the session may pick afterwards. Profile order is the sorted
// name order the pickers use, so Ctrl+O cycles the same list the modal shows.
func profileSwitcher(rt *runtimeBundle) engine.ProfileSwitcherFunc {
	return func(current_profile string, step int) (engine.ResolvedProfileChoice, error) {
		rt.cfg_mu.Lock()
		defer rt.cfg_mu.Unlock()
		summaries := rt.cfg.Catalog(rt.hostname)
		if len(summaries) < 2 {
			return engine.ResolvedProfileChoice{}, errors.New(
				"no other profile is available on this host")
		}
		names := make([]string, 0, len(summaries))
		for _, summary := range summaries {
			names = append(names, summary.Name)
		}
		index := slices.Index(names, current_profile)
		if index < 0 {
			return engine.ResolvedProfileChoice{}, fmt.Errorf(
				"unknown profile %q", current_profile)
		}
		next_index := ((index+step)%len(names) + len(names)) % len(names)
		next_name := names[next_index]
		resolved, err := rt.cfg.ResolveProfile(next_name, rt.hostname)
		if err != nil {
			return engine.ResolvedProfileChoice{}, err
		}
		rt.profile = resolved
		rt.buildClient = makeClientBuilder(rt.cfg, rt.auth_store, resolved, rt.hostname)
		rt.subagent.set(resolved.Subagent)
		return engine.ResolvedProfileChoice{
			Name:     resolved.Name,
			Provider: resolved.Orchestrator.Provider,
			Model:    resolved.Orchestrator.Model,
		}, nil
	}
}

// defaultVerifier adapts internal/verify to the engine and tool verifier
// signatures so post-turn checks and mid-turn `verify` calls share one path.
func defaultVerifier(ctx context.Context, dir string) (verify.Report, error) {
	return verify.Verify(ctx, verify.DefaultOptions(dir))
}

// passVerifier is the end-of-pass half: the project's own test suite, run once
// when a block is finished rather than on every turn. It is advisory, so its
// findings are reported and never retried.
func passVerifier(ctx context.Context, dir string) verify.Report {
	return verify.VerifyPass(ctx, dir)
}

// orchestratorSwitcher adapts the client builder to the engine's model switcher.
// Switching inside a session keeps the orchestrator role, so the new model gets
// the orchestrator's effort rather than the subagent's.
func orchestratorSwitcher(
	build_client func(string, config.ModelChoice) (provider.Client, error),
) engine.ModelSwitcherFunc {
	return func(prov_name string, model_name string) (provider.Client, error) {
		return build_client(
			config.RoleOrchestrator,
			config.ModelChoice{Provider: prov_name, Model: model_name},
		)
	}
}

// agentLimits turns the configured budgets into the one limit set every agent
// runs under: the orchestrator engine and each delegated subagent share it.
func agentLimits(cfg config.Config) engine.Limits {
	return engine.Limits{
		ToolRoundsMax:    cfg.ToolRoundsMax,
		ContextTokensMax: uint64(cfg.ContextTokensMax),
	}
}

// buildAgentTools builds the tool registry for a resolved profile and gives it
// the agent limit set, so a delegated subagent inherits the same budgets as the
// orchestrator instead of a hardcoded allowance of its own.
func buildAgentTools(
	cfg config.Config,
	cfg_path string,
	data_dir string,
	work_dir string,
	build_client func(string, config.ModelChoice) (provider.Client, error),
	subagent *subagentModel,
	auth_store *auth.Store,
) (*tools.Registry, prompt.Options, error) {
	registry, prompt_opts, err := buildToolRegistry(
		cfg, cfg_path, data_dir, work_dir, build_client, subagent, auth_store,
	)
	if err != nil {
		return nil, prompt.Options{}, err
	}
	registry.SetAgentLimits(agentLimits(cfg))
	return registry, prompt_opts, nil
}

func buildToolRegistry(
	cfg config.Config,
	cfg_path string,
	data_dir string,
	work_dir string,
	build_client func(string, config.ModelChoice) (provider.Client, error),
	subagent *subagentModel,
	auth_store *auth.Store,
) (*tools.Registry, prompt.Options, error) {
	executable, _ := os.Executable()
	registry, err := tools.NewRegistry(work_dir, executable)
	if err != nil {
		return nil, prompt.Options{}, err
	}
	if sched_store, sched_err := schedule.OpenStore(data_dir); sched_err == nil {
		registry.SetScheduleStore(sched_store)
	}
	if mcp_servers, _ := buildMCPServers(cfg, data_dir, auth_store); len(mcp_servers) > 0 {
		registry.SetMCP(mcp_servers)
	}
	prompt_opts := prompt.Options{
		ConfigDir:    filepath.Dir(cfg_path),
		WorkDir:      work_dir,
		CustomPrompt: cfg.SystemPrompt,
		Agents: prompt.AgentsPolicy{
			Disabled:      cfg.Agents.Disabled,
			SkipConfigDir: cfg.Agents.SkipConfigDir,
			SkipWorkDir:   cfg.Agents.SkipWorkDir,
			Files:         cfg.Agents.Files,
		},
	}
	wireSubagentRunner(registry, build_client, prompt_opts, work_dir, subagent)
	return registry, prompt_opts, nil
}

func (rt *runtimeBundle) allowedModels() []tui.ModelOption {
	rt.cfg_mu.RLock()
	defer rt.cfg_mu.RUnlock()
	return rt.allowedModelsLocked()
}

// allowedModelsLocked is allowedModels for callers that already hold a read
// lock on cfg_mu, avoiding a nested RLock that a pending writer could block.
func (rt *runtimeBundle) allowedModelsLocked() []tui.ModelOption {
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
	rt.cfg_mu.RLock()
	defer rt.cfg_mu.RUnlock()
	names := sortedProviderNames(rt.cfg.Providers)
	providers := make([]tui.ProviderStatus, 0, len(names))
	for _, name := range names {
		prov := rt.cfg.Providers[name]
		providers = append(providers, tui.ProviderStatus{
			Name:    name,
			BaseURL: prov.DisplayURL(),
			Auth:    providerAuthStatus(rt.auth_store, name, prov),
			Allowed: rt.cfg.ProviderAllowed(name, rt.hostname),
		})
	}
	return tui.ModalInfo{
		ProfileName:       rt.profile.Name,
		Orchestrator:      rt.profile.Orchestrator.Spec(),
		Subagent:          rt.profile.Subagent.Spec(),
		Models:            rt.allowedModelsLocked(),
		Providers:         providers,
		Profiles:          rt.profileOptionsLocked(),
		SaveProfileModels: rt.saveProfileModels,
		FetchUsage:        rt.fetchUsage,
		RefreshModalInfo:  rt.modalInfo,
	}
}

// fetchUsage reads every allowed provider's remaining allowance. Both surfaces
// that show an allowance go through it -- the TUI usage modal and, through
// usage.Accounts, `hex usage` -- so the two cannot disagree about what a
// provider reported.
func (rt *runtimeBundle) fetchUsage() ([]usage.Account, error) {
	rt.cfg_mu.RLock()
	cfg := rt.cfg
	rt.cfg_mu.RUnlock()
	store := rt.auth_store
	creds := func(ctx context.Context, provider string, env_var string) string {
		bearer, _ := store.ResolveBearer(ctx, provider, env_var, os.Getenv)
		return bearer
	}
	return usage.Accounts(context.Background(), cfg, creds, rt.hostname), nil
}

// profileOptionsLocked lists configured profiles with the models each allows
// here; callers hold the cfg_mu read lock. Cached provider catalogs are merged
// in so profile pickers offer every discovered model, not just static entries.
func (rt *runtimeBundle) profileOptionsLocked() []tui.ProfileOption {
	summaries := rt.cfg.Catalog(rt.hostname)
	options := make([]tui.ProfileOption, 0, len(summaries))
	for _, summary := range summaries {
		profile_cfg := rt.cfg.Profiles[summary.Name]
		resolved := config.ResolvedProfile{
			Name:      summary.Name,
			Providers: profile_cfg.Providers,
			Models:    profile_cfg.Models,
		}
		models := make([]tui.ModelOption, 0, len(summary.Models))
		seen := map[string]bool{}
		addModel := func(choice config.ModelChoice) {
			key := choice.Provider + "/" + choice.Model
			if key == "/" || seen[key] {
				return
			}
			if resolved.AllowChoice(choice, rt.cfg, rt.hostname) != nil {
				return
			}
			seen[key] = true
			models = append(models, tui.ModelOption{
				Provider: choice.Provider,
				Model:    choice.Model,
			})
		}
		for _, choice := range summary.Models {
			addModel(choice)
		}
		if rt.cache != nil {
			for _, provider_name := range sortedProviderNames(rt.cfg.Providers) {
				for _, model_id := range rt.cache.Models(provider_name) {
					addModel(config.ModelChoice{
						Provider: provider_name,
						Model:    model_id,
					})
				}
			}
		}
		options = append(options, tui.ProfileOption{
			Name:         summary.Name,
			Orchestrator: summary.Orchestrator,
			Subagent:     summary.Subagent,
			IsDefault:    summary.IsDefault,
			Models:       models,
		})
	}
	return options
}

func (rt *runtimeBundle) profileOptions() []tui.ProfileOption {
	rt.cfg_mu.RLock()
	defer rt.cfg_mu.RUnlock()
	return rt.profileOptionsLocked()
}

// saveProfileModels writes the wizard's picks to config.yaml and applies the
// subagent model to later delegations when the active profile was edited.
func (rt *runtimeBundle) saveProfileModels(
	profile_name string,
	orchestrator tui.ModelOption,
	subagent tui.ModelOption,
) error {
	orchestrator_choice := config.ModelChoice{
		Provider: orchestrator.Provider,
		Model:    orchestrator.Model,
	}
	subagent_choice := config.ModelChoice{Provider: subagent.Provider, Model: subagent.Model}
	rt.cfg_mu.Lock()
	defer rt.cfg_mu.Unlock()
	updated, err := rt.cfg.WithProfileModels(profile_name, orchestrator_choice, subagent_choice)
	if err != nil {
		return err
	}
	if err := config.Save(rt.cfg_path, updated); err != nil {
		return err
	}
	rt.cfg = updated
	if profile_name == rt.profile.Name {
		// Take the role choices back from the saved config: WithProfileModels
		// carries each role's existing effort forward, and the options from the
		// TUI do not name an effort at all.
		saved := updated.Profiles[profile_name]
		rt.profile.Orchestrator = saved.Orchestrator
		rt.profile.Subagent = saved.Subagent
		rt.subagent.set(saved.Subagent)
	}
	return nil
}

func (rt *runtimeBundle) refreshModelsAsync(ctx context.Context, app *tui.App) {
	if rt.cache == nil {
		return
	}
	rt.cfg_mu.RLock()
	providers := rt.cfg.Providers
	allowed := map[string]bool{}
	for name := range providers {
		allowed[name] = rt.cfg.ProviderAllowed(name, rt.hostname)
	}
	rt.cfg_mu.RUnlock()
	for _, name := range sortedProviderNames(providers) {
		prov_cfg := providers[name]
		if !allowed[name] {
			continue
		}
		status := rt.auth_store.Status(name, prov_cfg.APIKeyEnv, os.Getenv)
		if prov_cfg.APIKeyEnv != "" && status == "none" {
			continue
		}
		prov_name := name
		fetcher := func(fetch_ctx context.Context) ([]string, error) {
			// The catalog refresh goes through the same credential source as
			// the stream, so a bearer that expires between rounds is refreshed
			// rather than resolved once and replayed as a 401.
			client, err := provider.NewClientWithCredential(
				prov_cfg, providerCredential(rt.auth_store, prov_name, prov_cfg), nil)
			if err != nil {
				return nil, err
			}
			return client.ListModels(fetch_ctx)
		}
		done := rt.cache.RefreshAsync(ctx, prov_name, fetcher)
		go func() {
			if err := <-done; err != nil {
				if notice := catalogFailureNotice(prov_name, prov_cfg, err); notice != "" {
					app.SetNotice(notice)
				}
				return
			}
			rt.publishModalInfo(app)
		}()
	}
}

// catalogFailureNotice is what to say when a provider's model listing failed.
// Two failures are expected and stay silent: a loopback endpoint that will not
// connect (a local llama.cpp server is not always running, and its cached
// models still list), and an endpoint that answers 404 because it publishes no
// catalog at all — Vertex AI's OpenAI-compatible endpoint is one, and the model
// ids there are typed in config rather than discovered. Any other failure is
// worth a line, since a signed-in provider can otherwise offer no models at
// all with nothing to explain it.
func catalogFailureNotice(
	prov_name string,
	prov_cfg config.Provider,
	err error,
) string {
	if prov_cfg.HasLoopbackEndpoint() && errors.Is(err, provider.ErrEndpointUnreachable) {
		return ""
	}
	if provider.IsNotFound(err) {
		return ""
	}
	return "could not list " + prov_name + " models: " + err.Error()
}

// publishModalInfo pushes freshly built modal metadata at a running app.
// Background refreshes and mid-session sign-ins both land here: the metadata
// the app was constructed with is a snapshot, and anything discovered later
// would otherwise stay invisible until the next start.
func (rt *runtimeBundle) publishModalInfo(app *tui.App) {
	info := rt.modalInfo()
	if info.SetModalModels != nil {
		info.SetModalModels(info.Models)
	}
	app.UpdateModalProfiles(info.Profiles)
}

func sortedProviderNames(providers map[string]config.Provider) []string {
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// makeClientBuilder builds one client per model choice, carrying the effort
// configured for that model and role rather than for its provider.
func makeClientBuilder(
	cfg config.Config,
	auth_store *auth.Store,
	profile config.ResolvedProfile,
	hostname string,
) func(role string, choice config.ModelChoice) (provider.Client, error) {
	return func(role string, choice config.ModelChoice) (provider.Client, error) {
		if err := profile.AllowChoice(choice, cfg, hostname); err != nil {
			return nil, err
		}
		prov_cfg := cfg.Providers[choice.Provider]
		creds := providerCredential(auth_store, choice.Provider, prov_cfg)
		effort := choice.ReasoningEffort
		if effort == "" {
			effort = cfg.ReasoningEffortFor(
				profile.Name, role, choice.Provider, choice.Model,
			)
		}
		return provider.NewClientWithEffort(prov_cfg, effort, creds, nil)
	}
}

// providerCredential picks one provider's credential source: a command whose
// stdout is the bearer when the provider configures one (Vertex AI reads the
// machine's own Google credential that way), otherwise the auth store, which
// resolves a stored OAuth session or API key and refreshes the former.
func providerCredential(
	store *auth.Store,
	provider_name string,
	prov_cfg config.Provider,
) provider.CredentialSource {
	if len(prov_cfg.CredentialCommand) > 0 {
		return provider.NewCommandCredential(prov_cfg.CredentialCommand)
	}
	return authCredential{
		store:    store,
		provider: provider_name,
		env_var:  prov_cfg.APIKeyEnv,
	}
}

// authCredential turns the auth store into the provider's CredentialSource so
// a client can pick up a refreshed OAuth token on its next request instead of
// replaying the bearer it was built with. That stale bearer is what produced
// "401 invalid token: token is expired" partway through a long session.
type authCredential struct {
	store    *auth.Store
	provider string
	env_var  string
}

func (cred authCredential) Token(ctx context.Context, rejected string) string {
	if cred.store == nil {
		return ""
	}
	if rejected != "" {
		if token, refreshed := cred.store.RefreshBearer(
			ctx, cred.provider, rejected,
		); refreshed {
			return token
		}
	}
	token, _ := cred.store.ResolveBearer(ctx, cred.provider, cred.env_var, os.Getenv)
	return token
}

func wireSubagentRunner(
	registry *tools.Registry,
	build_client func(string, config.ModelChoice) (provider.Client, error),
	prompt_opts prompt.Options,
	work_dir string,
	subagent *subagentModel,
) {
	sub_prompt := prompt.BuildSubagentPrompt(prompt_opts)
	registry.SetSubagentRunner(func(
		ctx context.Context,
		req tools.SubagentRequest,
	) (tools.SubagentResult, error) {
		choice := subagent.get()
		if req.Model != "" {
			parsed, err := config.ParseModelSpec(req.Model)
			if err != nil {
				return tools.SubagentResult{}, err
			}
			choice = parsed
		}
		sub_client, err := build_client(config.RoleSubagent, choice)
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
	// One-shot check: stop any language server it started so nothing outlives
	// the command.
	verify.ShutdownLSP()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex verify: %v\n", err)
		return 1
	}
	fmt.Println(report.FormatText())
	return verifyExitCode(report)
}

// verifyExitCode is `hex verify`'s exit status, split out so the three-way
// answer — findings, incomplete, clean — is testable without a git repo and a
// toolchain behind it. 1 is findings (the model's to fix), 2 is an incomplete
// run (the user's to fix: a check whose tool is missing was skipped), 0 means
// every check that applied actually ran and found nothing.
func verifyExitCode(report verify.Report) int {
	if report.HasDiagnostics() {
		return 1
	}
	// Exit 2 means "incomplete", not "clean": the passing run says nothing
	// about the languages it could not cover. Neither is a diagnostic, so the
	// model is still never asked to fix a missing linter.
	if len(report.Skipped) > 0 {
		return 2
	}
	return 0
}
