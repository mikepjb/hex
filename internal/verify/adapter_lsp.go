package verify

import (
	"context"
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
}

// defaultLSPServers is the server table. Every entry is opt-in by toolchain:
// a server that is not installed is reported as skipped, never as an error.
func defaultLSPServers() []lspServer {
	return []lspServer{
		{
			Name:       "typescript-language-server",
			Command:    "typescript-language-server",
			Args:       []string{"--stdio"},
			Extensions: []string{".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx"},
		},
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
}

// lspManager holds the live sessions, keyed by server name and project root.
// It is owned by whoever runs the verification loop: the one-shot CLI shuts it
// down before exiting, and the long-running server binds its lifetime to the
// process context so servers stop when the owner does.
type lspManager struct {
	mu       sync.Mutex
	sessions map[string]*lspSession
	// probes memoises the "is this binary installed" answer for the process,
	// because it is asked on every turn for every server.
	probes    map[string]string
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
		probes:   map[string]string{},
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

// probe finds a server binary once per process. The answer cannot change
// while Hex runs, and asking it on every turn for every server is pure cost.
func (manager *lspManager) probe(work_dir string, command string) string {
	key := work_dir + "\x00" + command
	manager.mu.Lock()
	if found, ok := manager.probes[key]; ok {
		manager.mu.Unlock()
		return found
	}
	manager.mu.Unlock()
	found := resolveBinary(work_dir, command)
	manager.mu.Lock()
	manager.probes[key] = found
	manager.mu.Unlock()
	return found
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
	binary := manager.probe(session.work_dir, session.server.Command)
	if binary == "" {
		session.noteFailure()
		return errLSPUnavailable
	}
	client, err := startLSPClient(ctx, session.work_dir, binary, session.server.Args)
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

func (adapter *lspAdapter) Available() bool {
	return resolveBinary(".", adapter.server.Command) != "" ||
		lookPathLocal(adapter.server.Command)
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
	timeout := time.Duration(lsp_cold_timeout_ms) * time.Millisecond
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

func lookPathLocal(command string) bool {
	return resolveBinary(".", command) != ""
}

// ReportsCrossFile lets findings through for files the change did not edit:
// the importers the adapter opened are exactly the files a shape change can
// break, and their findings are never on a changed line.
func (adapter *lspAdapter) ReportsCrossFile() bool {
	return true
}
