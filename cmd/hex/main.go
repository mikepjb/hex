package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"hex/internal/auth"
	"hex/internal/config"
	"hex/internal/engine"
	"hex/internal/provider"
	"hex/internal/sandbox"
	"hex/internal/server"
	"hex/internal/tools"
	"hex/internal/tui"
	"hex/internal/verify"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		return runTUI()
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "__verify":
		return runVerify()
	case "__sandbox":
		return runSandboxHelper(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "hex: unknown command %q\n", args[0])
		return 2
	}
}

func runTUI() int {
	data_dir, err := config.DataDir(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	eng, _, accent, err := buildRuntime(data_dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app := tui.NewApp(eng, accent)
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
	listen := fs.String("listen", "", "optional loopback HTTP listen address (e.g. 127.0.0.1:7788)")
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
			"hex daemon running (pid=%d auth_unlocked=%v)\n",
			health.PID,
			health.AuthUnlocked,
		)
		return 0
	}

	if !*foreground {
		return launchDaemon(data_dir, *listen)
	}
	return runServeForeground(data_dir, *listen)
}

func launchDaemon(data_dir string, listen string) int {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: resolve executable: %v\n", err)
		return 1
	}
	var extra_args []string
	if listen != "" {
		extra_args = append(extra_args, "--listen", listen)
	}
	health, err := server.StartDaemon(context.Background(), executable, data_dir, extra_args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hex serve: %v\n", err)
		return 1
	}
	fmt.Printf(
		"hex daemon started (pid=%d socket=%s)\n",
		health.PID,
		server.SocketPath(data_dir),
	)
	return 0
}

func runServeForeground(data_dir string, listen string) int {
	eng, vault, _, err := buildRuntime(data_dir)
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

func buildRuntime(data_dir string) (*engine.Engine, *auth.Vault, string, error) {
	cfg_path, err := config.Path(os.Getenv)
	if err != nil {
		return nil, nil, "", err
	}
	cfg, err := config.Load(cfg_path)
	if err != nil {
		return nil, nil, "", err
	}
	vault := auth.NewVault(auth.Path(cfg_path, os.Getenv))
	hostname, _ := os.Hostname()
	work_dir, _ := os.Getwd()

	choice, err := cfg.ResolveModel(hostname, nil)
	if err != nil {
		return nil, nil, "", err
	}
	prov_cfg := cfg.Providers[choice.Provider]
	api_key, _ := vault.Resolve(choice.Provider, prov_cfg.APIKeyEnv, os.Getenv)
	client, err := provider.NewClient(prov_cfg, api_key, nil)
	if err != nil {
		return nil, nil, "", err
	}

	executable, _ := os.Executable()
	registry, err := tools.NewRegistry(work_dir, executable)
	if err != nil {
		return nil, nil, "", err
	}

	eng := engine.New(engine.Options{
		ProviderName:     choice.Provider,
		ModelName:        choice.Model,
		SystemPrompt:     cfg.SystemPrompt,
		WorkDir:          work_dir,
		Client:           client,
		Tools:            registry,
		Store:            engine.NewSessionStore(data_dir),
		ContextTokensMax: uint64(cfg.ContextTokensMax),
		ToolRoundsMax:    cfg.ToolRoundsMax,
		Verifier: func(ctx context.Context, dir string) (verify.Report, error) {
			return verify.Verify(ctx, verify.DefaultOptions(dir))
		},
	})
	return eng, vault, cfg.AccentColor, nil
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
