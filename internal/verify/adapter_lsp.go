package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// lspServer describes one language server Hex can start. The command is looked
// up per project, so a project-local install wins over a global one.
type lspServer struct {
	Name       string
	Command    string
	Args       []string
	Extensions []string
	// RootMarkers are the files or directories that mark a project root. The
	// server is started at the nearest ancestor holding one, so a change inside
	// a monorepo package is still analysed in the workspace's own context.
	RootMarkers []string
	// Env is extra environment for the server process, merged over Hex's own.
	Env map[string]string
	// InitOptions is sent as initialize's initializationOptions.
	InitOptions map[string]any
	// Timeout is how long a cold server is given to publish before the result
	// is reported as pending. Zero means the built-in grace.
	Timeout time.Duration
	// Launch, when set, builds the command line per project instead of using
	// Command and Args as given. A server that needs a launcher — a directory
	// of bundles that must be started by a JDK the project chose — supplies
	// one; a server that is just a binary leaves this nil.
	Launch func(work_dir string) (lspLaunch, bool)
}

// lspLaunch is the command line a launcher resolved for one project.
type lspLaunch struct {
	Command string
	Args    []string
}

// defaultLSPServers is the server table. Every entry is opt-in by toolchain:
// a server that is not installed is reported as skipped, never as an error.
func defaultLSPServers() []lspServer {
	return []lspServer{
		{
			Name:        "typescript-language-server",
			Command:     "typescript-language-server",
			Args:        []string{"--stdio"},
			Extensions:  []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx"},
			RootMarkers: []string{"tsconfig.json", "package.json"},
		},
		{
			Name:        "jdtls",
			Launch:      jdtlsLaunch,
			Extensions:  []string{".java"},
			RootMarkers: []string{"pom.xml", "build.gradle", "build.gradle.kts"},
		},
	}
}

// serverRoot is the directory a server should be started in: the nearest
// ancestor of work_dir holding one of the server's root markers, or work_dir
// itself when none does. A monorepo package is inside its workspace's root, and
// a server started at the package misses everything the markers describe.
func serverRoot(work_dir string, markers []string) string {
	if len(markers) == 0 || work_dir == "" {
		return work_dir
	}
	dir, err := filepath.Abs(work_dir)
	if err != nil {
		return work_dir
	}
	for {
		for _, marker := range markers {
			if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return work_dir
		}
		dir = parent
	}
}

// lspSession owns one language server process for one project root. Sessions
// are reused across Verify calls; a session that dies is dropped and started
// again on the next call, backing off so a server that crashes on start does
// not stall every turn.
type lspSession struct {
	server      lspServer
	work_dir    string
	client      *lspClient
	starting    sync.Mutex
	restarts    uint32
	failed_at   time.Time
	failure_ttl time.Duration
	// last_used is when the session last served a request, for idle eviction.
	last_used time.Time
	// server_root is the root the server was started in, resolved once.
	server_root string
}

// lspManager holds the live sessions, keyed by server name and project root.
// It is owned by whoever runs the verification loop: the one-shot CLI shuts it
// down before exiting, and the long-running server binds its lifetime to the
// process context so servers stop when the owner does.
type lspManager struct {
	mu        sync.Mutex
	sessions  map[string]*lspSession
	reaper_on sync.Once
}

// Shutdown stops every language server this process started. Callers that run
// one verification and exit (the `hex verify` CLI) call it so no server
// outlives the check that needed it.
func ShutdownLSP() {
	default_lsp_manager.shutdown()
}

// BindLSP stops every language server when ctx is cancelled. The long-running
// server calls it once with its process context, so an interrupt or a clean
// exit does not leave a language server behind.
func BindLSP(ctx context.Context) {
	default_lsp_manager.bind(ctx)
}

func (manager *lspManager) bind(ctx context.Context) {
	manager.reaper_on.Do(func() {
		go manager.reapLoop(ctx)
	})
}

// reapLoop evicts sessions that have been idle past lsp_idle_ttl until ctx is
// cancelled, then stops everything left.
func (manager *lspManager) reapLoop(ctx context.Context) {
	ticker := time.NewTicker(lsp_evict_interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			manager.shutdown()
			return
		case <-ticker.C:
			manager.evictIdle()
		}
	}
}

// evictIdle drops sessions unused for longer than lsp_idle_ttl, so a long
// session does not hold a workspace's program in memory for a project that has
// not been touched in a while.
func (manager *lspManager) evictIdle() {
	cutoff := time.Now().Add(-lsp_idle_ttl)
	manager.mu.Lock()
	var idle []*lspSession
	for key, session := range manager.sessions {
		session.starting.Lock()
		unused := session.last_used.Before(cutoff)
		session.starting.Unlock()
		if unused {
			idle = append(idle, session)
			delete(manager.sessions, key)
		}
	}
	manager.mu.Unlock()
	for _, session := range idle {
		session.stop()
	}
}

func (manager *lspManager) shutdown() {
	manager.mu.Lock()
	sessions := make([]*lspSession, 0, len(manager.sessions))
	for _, session := range manager.sessions {
		sessions = append(sessions, session)
	}
	manager.sessions = map[string]*lspSession{}
	manager.mu.Unlock()
	for _, session := range sessions {
		session.stop()
	}
}

func (session *lspSession) stop() {
	session.starting.Lock()
	defer session.starting.Unlock()
	if session.client == nil {
		return
	}
	session.client.kill()
	session.client = nil
}

func newLSPManager() *lspManager {
	return &lspManager{
		sessions: map[string]*lspSession{},
	}
}

// defaultLSPManager is the process-wide session table. Verify is called from
// several places (post-turn, mid-turn tool, per-edit), and starting a server
// per call would pay the cold-start cost every time.
var default_lsp_manager = newLSPManager()

// sessionFor returns the session for one server and root, starting it if
// needed. A start failure is remembered for failure_ttl so a missing or broken
// server is probed once per window rather than on every turn.
func (manager *lspManager) sessionFor(
	ctx context.Context,
	server lspServer,
	work_dir string,
) (*lspSession, error) {
	key := server.Name + "\x00" + work_dir
	manager.mu.Lock()
	session, ok := manager.sessions[key]
	if !ok {
		session = &lspSession{
			server:      server,
			work_dir:    work_dir,
			failure_ttl: lsp_restart_backoff,
		}
		manager.sessions[key] = session
	}
	session.starting.Lock()
	session.last_used = time.Now()
	session.starting.Unlock()
	manager.mu.Unlock()
	if err := session.ensure(ctx, manager); err != nil {
		return nil, err
	}
	return session, nil
}

// probe finds a server binary through the process-wide memo, so the answer is
// paid once per server per project however many adapters ask.
func (manager *lspManager) probe(work_dir string, command string) string {
	return probeBinary(work_dir, command)
}

// root is the directory this session's server is started in: the project root
// a marker names, or the working directory when the server has no markers or
// none is found. Starting at the root is what makes a server in a monorepo see
// the workspace the changed package belongs to.
func (session *lspSession) root() string {
	if session.server_root != "" {
		return session.server_root
	}
	session.server_root = serverRoot(session.work_dir, session.server.RootMarkers)
	return session.server_root
}

// commandLine is the server's command and arguments for this session's
// project: the launcher's when the server has one, otherwise the probed
// binary with its fixed arguments. ok is false when the server cannot run.
// A launcher resolves against the root, so a project pinned JDK is found from
// the directory that names it.
func (session *lspSession) commandLine(manager *lspManager) (string, []string, bool) {
	if session.server.Launch != nil {
		launch, ok := session.server.Launch(session.root())
		return launch.Command, launch.Args, ok
	}
	binary := manager.probe(session.work_dir, session.server.Command)
	return binary, session.server.Args, binary != ""
}

func (session *lspSession) ensure(ctx context.Context, manager *lspManager) error {
	session.starting.Lock()
	defer session.starting.Unlock()
	if session.client != nil {
		return nil
	}
	if !session.failed_at.IsZero() && time.Since(session.failed_at) < session.failure_ttl {
		return errLSPUnavailable
	}
	binary, args, ok := session.commandLine(manager)
	if !ok {
		session.noteFailure()
		return errLSPUnavailable
	}
	client, err := startLSPClient(ctx, lspStart{
		root:       session.root(),
		command:    binary,
		args:       args,
		env:        session.server.Env,
		initOption: session.server.InitOptions,
	})
	if err != nil {
		session.noteFailure()
		return err
	}
	session.client = client
	session.restarts++
	return nil
}

func (session *lspSession) noteFailure() {
	session.failed_at = time.Now()
	session.restarts++
	// Back off on repeated failures: doubling each time, capped, so a server
	// that cannot start costs one probe per window instead of one per turn.
	backoff := lsp_restart_backoff
	for i := uint32(0); i < min(session.restarts, 4); i++ {
		backoff *= 2
	}
	session.failure_ttl = min(backoff, lsp_restart_backoff_max)
}

// lspAdapter runs one language server's diagnostics over the changed files.
type lspAdapter struct {
	server lspServer
}

func (adapter *lspAdapter) Name() string {
	return adapter.server.Name
}

func (adapter *lspAdapter) Languages() []string {
	return adapter.server.Extensions
}

func (adapter *lspAdapter) Gate() Gate {
	return GateLint
}

// Available reports whether the server could be started in this project. A
// launcher answers that itself: for jdtls, what has to be installed is a
// directory of bundles plus a JDK new enough to run them, not a binary.
func (adapter *lspAdapter) Available(work_dir string) bool {
	if adapter.server.Launch != nil {
		_, ok := adapter.server.Launch(work_dir)
		return ok
	}
	return probeBinary(work_dir, adapter.server.Command) != ""
}

// Run opens the changed files, plus the files that import them, and returns
// the diagnostics the change caused.
//
// The server only publishes for documents it has open (it advertises no
// diagnosticProvider, so there is no pull path), so a change that breaks a
// file it did not touch is invisible unless that file is open too. Opening
// the whole workspace costs ~12s and surfaces the project's pre-existing
// findings on a mid-sized repo, so instead the direct importers of the changed
// modules are opened — the files a shape change can break. Transitive
// breakage is left to the project's own typecheck and test run.
func (adapter *lspAdapter) Run(
	ctx context.Context,
	request Request,
) ([]Diagnostic, error) {
	session, err := default_lsp_manager.sessionFor(ctx, adapter.server, request.WorkDir)
	if err != nil {
		return nil, err
	}
	changed := request.pathsFor(adapter.Languages())
	paths := append([]string{}, changed...)
	paths = append(paths, importersOf(ctx, request.WorkDir, changed)...)
	timeout := adapter.server.Timeout
	if timeout <= 0 {
		timeout = time.Duration(lsp_cold_timeout_ms) * time.Millisecond
	}
	version := int32(1)
	var pending bool
	for _, path := range paths {
		full_path := filepath.Join(request.WorkDir, path)
		content, ok, read_err := readBoundedFile(full_path, file_bytes_max)
		if read_err != nil || !ok {
			continue
		}
		uri := pathToURI(full_path)
		mark := session.client.mark(uri)
		if err := session.client.open(ctx, uri, version, content); err != nil {
			return nil, err
		}
		if session.client.waitForFileDiagnostics(ctx, uri, mark, version, timeout) {
			pending = true
		}
	}
	diagnostics := session.client.diagnosticsFor(request.WorkDir)
	if pending {
		return diagnostics, errLSPPending
	}
	return diagnostics, nil
}

func pathToURI(full_path string) string {
	slashed := filepath.ToSlash(full_path)
	if strings.HasPrefix(slashed, "file://") {
		return slashed
	}
	return "file://" + slashed
}

// ReportsCrossFile lets findings through for files the change did not edit:
// the importers the adapter opened are exactly the files a shape change can
// break, and their findings are never on a changed line.
func (adapter *lspAdapter) ReportsCrossFile() bool {
	return true
}
