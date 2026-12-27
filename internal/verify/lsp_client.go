package verify

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// lsp_diagnostics_give_up is how long a wait gives a server that has
	// already published something to publish the file's diagnostics. Servers
	// skip files an edit left unchanged, publish only on save, or never
	// publish some files at all.
	lsp_diagnostics_give_up time.Duration = time.Second
	// lsp_diagnostics_settle is how long publications must pause before a wait
	// ends. Servers publish the files an edit breaks — callers of a changed
	// function — after the edited file, so a result taken on the first
	// publication would miss exactly the diagnostics this tier exists for.
	lsp_diagnostics_settle time.Duration = 300 * time.Millisecond
	// lsp_cold_timeout_ms is the grace a server that has published nothing
	// since it started gets: it may still be loading the workspace. Measured
	// at ~6s for typescript-language-server on a mid-sized React repo, so a
	// 5s grace times out on the first turn of every session and reports a
	// result that is merely early as incomplete.
	lsp_cold_timeout_ms uint32 = 10_000
	// lsp_restart_backoff is how long a failed start is remembered before the
	// server is probed again, doubled per failure up to the max so a server
	// that cannot start costs one probe per window rather than one per turn.
	lsp_restart_backoff     time.Duration = 30 * time.Second
	lsp_restart_backoff_max time.Duration = 5 * time.Minute
	// lsp_idle_ttl is how long a session may sit unused before it is stopped.
	// A server holds a workspace's program in memory, so an idle one is worth
	// releasing; a working session is never evicted because every use
	// refreshes it.
	lsp_idle_ttl time.Duration = 10 * time.Minute
	// lsp_evict_interval is how often the reaper looks for idle sessions.
	lsp_evict_interval time.Duration = 2 * time.Minute
)

// lspPublication records what a server has published for one document, and the
// version the latest publication was for (zero when the server gave none).
type lspPublication struct {
	count   uint64
	version int32
}

// lspClient wraps the JSON-RPC connection with the diagnostics bookkeeping the
// session needs: a per-document publication count, the diagnostics themselves,
// and the wait algorithm.
type lspClient struct {
	connection *lspConnection

	mu          sync.Mutex
	published   map[string]lspPublication
	total       uint64
	start_total uint64
	changed     chan struct{}
	diagnostics map[string][]lspDiagnostic
}

// lspDiagnostic is the subset of an LSP diagnostic Hex reports on.
type lspDiagnostic struct {
	Range struct {
		Start struct {
			Line      uint32 `json:"line"`
			Character uint32 `json:"character"`
		} `json:"start"`
		End struct {
			Line      uint32 `json:"line"`
			Character uint32 `json:"character"`
		} `json:"end"`
	} `json:"range"`
	Severity int32  `json:"severity"`
	Code     any    `json:"code"`
	Source   string `json:"source"`
	Message  string `json:"message"`
}

// lspStart is everything needed to launch one language server. The root is the
// directory the server is started in and which it is told is its workspace, so
// it is not always the directory being checked.
type lspStart struct {
	root       string
	command    string
	args       []string
	env        map[string]string
	initOption map[string]any
}

// startLSPClient launches a language server for one project and completes the
// handshake. Handlers are registered before initialize: a server that asks the
// client something mid-handshake treats an unhandled request as fatal.
func startLSPClient(ctx context.Context, start lspStart) (*lspClient, error) {
	connection, err := startLSPConnection(ctx, start)
	if err != nil {
		return nil, err
	}
	wrapper := &lspClient{
		connection:  connection,
		published:   map[string]lspPublication{},
		changed:     make(chan struct{}),
		diagnostics: map[string][]lspDiagnostic{},
	}
	// Handlers are registered before initialize: a server that asks the client
	// something mid-handshake treats an unhandled request as fatal.
	// typescript-language-server sends window/workDoneProgress/create during
	// the handshake and gives up if nothing answers.
	connection.OnRequest("window/workDoneProgress/create",
		func(_ context.Context, _ json.RawMessage) (any, error) {
			return nil, nil
		})
	connection.OnNotification("textDocument/publishDiagnostics",
		func(params json.RawMessage) { wrapper.notePublication(params) })
	if err := initializeLSP(ctx, connection, start); err != nil {
		connection.Close()
		return nil, err
	}
	wrapper.start_total = wrapper.totalCount()
	return wrapper, nil
}

// initializeLSP completes the handshake: initialize, then initialized.
//
// The result is read into a struct holding only raw JSON. Hex uses no
// capability negotiation — the servers it starts publish diagnostics without
// being asked — so decoding the capability graph would only be a chance to
// fail on a field we never read.
func initializeLSP(
	ctx context.Context,
	connection *lspConnection,
	start lspStart,
) error {
	var result struct {
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if err := connection.Call(ctx, "initialize", initializeParams(start), &result); err != nil {
		return err
	}
	return connection.Notify(ctx, "initialized", map[string]any{})
}

// initializeParams is the handshake's request body. The root is the workspace
// the server should index, which is the project root a marker named rather than
// necessarily the directory a file was changed in.
func initializeParams(start lspStart) map[string]any {
	root_uri := "file://" + filepath.ToSlash(start.root)
	params := map[string]any{
		"processId": nil,
		"clientInfo": map[string]any{
			"name":    "hex",
			"version": "1",
		},
		"rootUri": root_uri,
		"workspaceFolders": []map[string]any{{
			"uri":  root_uri,
			"name": filepath.Base(start.root),
		}},
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"publishDiagnostics": map[string]any{
					"relatedInformation": true,
					"versionSupport":     true,
				},
				"synchronization": map[string]any{
					"didSave": false,
				},
			},
			"workspace": map[string]any{
				"workspaceFolders": true,
			},
		},
	}
	if start.initOption != nil {
		// A server reads its documented settings from here, so an empty map
		// would be a setting rather than an absence.
		params["initializationOptions"] = start.initOption
	}
	return params
}

// notePublication records a publishDiagnostics notification for uri and wakes
// every waiter.
func (wrapper *lspClient) notePublication(params json.RawMessage) {
	var published struct {
		URI         string          `json:"uri"`
		Version     int32           `json:"version"`
		Diagnostics []lspDiagnostic `json:"diagnostics"`
	}
	if err := json.Unmarshal(params, &published); err != nil {
		return
	}
	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	wrapper.published[published.URI] = lspPublication{
		count:   wrapper.published[published.URI].count + 1,
		version: published.Version,
	}
	wrapper.total++
	wrapper.diagnostics[published.URI] = published.Diagnostics
	if wrapper.changed != nil {
		close(wrapper.changed)
		wrapper.changed = nil
	}
}

// changedChannel returns a channel closed by the next publication for any file.
// The caller holds mu.
func (wrapper *lspClient) changedChannel() <-chan struct{} {
	if wrapper.changed == nil {
		wrapper.changed = make(chan struct{})
	}
	return wrapper.changed
}

func (wrapper *lspClient) totalCount() uint64 {
	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	return wrapper.total
}

// mark records how much the server had published before a change, so the wait
// only accepts publications the change caused.
func (wrapper *lspClient) mark(uri string) lspPublication {
	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	return wrapper.published[uri]
}

// cold reports whether the server had published nothing since it started when
// the mark was taken, so it may only be loading the workspace and deserves the
// full timeout rather than the short give-up.
func (wrapper *lspClient) cold() bool {
	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	return wrapper.total <= wrapper.start_total
}

// waitForFileDiagnostics waits for a publication of uri for version or later
// past mark, then for the settle period to pass without further publications.
// pending is true when the timeout ran out on a cold server before the file's
// diagnostics arrived, which means the result is incomplete rather than clean.
func (wrapper *lspClient) waitForFileDiagnostics(
	ctx context.Context,
	uri string,
	mark lspPublication,
	version int32,
	timeout time.Duration,
) (pending bool) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var give_up <-chan time.Time
	if !wrapper.cold() {
		give_up_timer := time.NewTimer(min(timeout, lsp_diagnostics_give_up))
		defer give_up_timer.Stop()
		give_up = give_up_timer.C
	}
	for {
		published, changed := wrapper.publicationOf(uri)
		if published.count > mark.count &&
			(published.version == 0 || published.version >= version) {
			break
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return give_up == nil
		case <-give_up:
			return false
		case <-changed:
		}
	}
	wrapper.settle(ctx, deadline.C)
	return false
}

func (wrapper *lspClient) publicationOf(uri string) (lspPublication, <-chan struct{}) {
	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	return wrapper.published[uri], wrapper.changedChannel()
}

// settle returns once no file has been published for the settle period.
func (wrapper *lspClient) settle(ctx context.Context, deadline <-chan time.Time) {
	quiet := time.NewTimer(lsp_diagnostics_settle)
	defer quiet.Stop()
	for {
		changed := wrapper.changedNow()
		select {
		case <-ctx.Done():
			return
		case <-deadline:
			return
		case <-quiet.C:
			return
		case <-changed:
			quiet.Reset(lsp_diagnostics_settle)
		}
	}
}

func (wrapper *lspClient) changedNow() <-chan struct{} {
	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	return wrapper.changedChannel()
}

// diagnosticsFor returns the server's latest diagnostics for every published
// document, as work-dir-relative paths.
func (wrapper *lspClient) diagnosticsFor(work_dir string) []Diagnostic {
	wrapper.mu.Lock()
	defer wrapper.mu.Unlock()
	var out []Diagnostic
	for uri, published := range wrapper.diagnostics {
		path := relativePath(strings.TrimPrefix(uri, "file://"), work_dir)
		for _, diagnostic := range published {
			out = append(out, Diagnostic{
				Path:      path,
				LineStart: diagnostic.Range.Start.Line + 1,
				LineEnd:   diagnostic.Range.End.Line + 1,
				Column:    diagnostic.Range.Start.Character + 1,
				Rule:      lspRuleName(diagnostic),
				Message:   diagnostic.Message,
				Gate:      GateLint,
			})
		}
	}
	return out
}

// openInEditor tells the server about a file and its content. The server
// answers with diagnostics for the file and, when the change broke them, for
// files that reference it.
func (wrapper *lspClient) open(
	ctx context.Context,
	uri string,
	version int32,
	text string,
) error {
	return wrapper.connection.Notify(ctx, "textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri":        uri,
			"languageId": lspLanguageID(uri),
			"version":    version,
			"text":       text,
		},
	})
}

// lspRuleName names a diagnostic after its LSP code when it has one, so the
// model sees a rule it can recognise (TS2322, react-hooks/exhaustive-deps).
func lspRuleName(diagnostic lspDiagnostic) string {
	switch code := diagnostic.Code.(type) {
	case string:
		if code != "" {
			return "lsp/" + code
		}
	case float64:
		return "lsp/" + formatCodeNumber(code)
	}
	if diagnostic.Source != "" {
		return "lsp/" + diagnostic.Source
	}
	return "lsp/diagnostic"
}

func formatCodeNumber(code float64) string {
	whole := int64(code)
	if float64(whole) == code {
		return itoa(whole)
	}
	return ""
}

func itoa(value int64) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var digits []byte
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

// lspLanguageID maps an extension to the LSP language id a server expects.
func lspLanguageID(uri string) string {
	switch strings.ToLower(filepath.Ext(uri)) {
	case ".tsx":
		return "typescriptreact"
	case ".jsx":
		return "javascriptreact"
	case ".ts", ".mts", ".cts":
		return "typescript"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".py", ".pyi":
		return "python"
	default:
		return "plaintext"
	}
}

// errLSPUnavailable means the server is not installed or could not be started
// within its backoff window, so the check was skipped rather than failed.
var errLSPUnavailable = errors.New("language server unavailable")

// errLSPPending means the wait gave up before the server published this
// file's diagnostics, so the result is incomplete rather than clean. The
// adapter surfaces it as a skipped note instead of an error.
var errLSPPending = errors.New("language server diagnostics pending")

// kill stops the language server process.
func (wrapper *lspClient) kill() {
	if wrapper.connection == nil {
		return
	}
	wrapper.connection.Close()
}
