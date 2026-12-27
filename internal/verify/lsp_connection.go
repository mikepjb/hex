package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"sort"
	"sync"

	"github.com/sourcegraph/jsonrpc2"
)

// lspConnection is the JSON-RPC connection to one language server process,
// plus the process itself.
//
// It replaces the powernap client this used to sit on. powernap's generated
// protocol types decode strictly — a union's UnmarshalJSON uses
// DisallowUnknownFields on both branches — so a server that sends a
// spec-correct field powernap's generator got wrong fails the whole initialize
// response. jdtls does exactly that (workspace.textDocumentContent.schemes),
// which is unfixable from here. Hex needs three messages (initialize,
// initialized, didOpen) and one notification back, so the protocol types are
// not worth depending on: this owns the framing handshake and reads the little
// it needs from raw JSON.
type lspConnection struct {
	conn *jsonrpc2.Conn
	cmd  *exec.Cmd

	mu       sync.Mutex
	handlers map[string]lspRequestHandler
	notes    map[string]lspNotificationHandler
}

// lspRequestHandler answers a server-to-client request. Returning an error
// fails the request rather than the connection.
type lspRequestHandler func(ctx context.Context, params json.RawMessage) (any, error)

// lspNotificationHandler consumes a server-to-client notification.
type lspNotificationHandler func(params json.RawMessage)

// startLSPConnection spawns the server and connects to its stdio.
func startLSPConnection(ctx context.Context, start lspStart) (*lspConnection, error) {
	cmd := exec.CommandContext(ctx, start.command, start.args...)
	cmd.Dir = start.root
	if len(start.env) > 0 {
		cmd.Env = append(os.Environ(), envPairs(start.env)...)
	}
	configureLSPProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go drainLSPStderr(stderr)
	stream := &lspStream{stdout: stdout, stdin: stdin, cmd: cmd, stderr: stderr}
	connection := &lspConnection{
		cmd:      cmd,
		handlers: map[string]lspRequestHandler{},
		notes:    map[string]lspNotificationHandler{},
	}
	connection.conn = jsonrpc2.NewConn(
		ctx,
		jsonrpc2.NewBufferedStream(stream, jsonrpc2.VSCodeObjectCodec{}),
		jsonrpc2.HandlerWithError(connection.handle),
		jsonrpc2.SetLogger(log.New(io.Discard, "", 0)),
	)
	return connection, nil
}

// envPairs renders a server's extra environment as KEY=VALUE, sorted so the
// child sees the same environment whatever order the config was written in.
func envPairs(env map[string]string) []string {
	pairs := make([]string, 0, len(env))
	for key := range env {
		pairs = append(pairs, key)
	}
	sort.Strings(pairs)
	for index, key := range pairs {
		pairs[index] = key + "=" + env[key]
	}
	return pairs
}

// drainLSPStderr reads the server's stderr to the end. A language server
// writes progress and JVM warnings there, and leaving the pipe unread would
// block the child once the pipe buffer filled.
func drainLSPStderr(stderr io.Reader) {
	_, _ = io.Copy(io.Discard, stderr)
}

// handle dispatches one inbound message: a notification to its handler, a
// request to its handler, and anything unhandled is answered as an error so a
// server waiting on reply does not hang.
func (connection *lspConnection) handle(
	ctx context.Context,
	_ *jsonrpc2.Conn,
	request *jsonrpc2.Request,
) (any, error) {
	params := json.RawMessage("null")
	if request.Params != nil {
		params = *request.Params
	}
	connection.mu.Lock()
	note := connection.notes[request.Method]
	handler := connection.handlers[request.Method]
	connection.mu.Unlock()
	if request.Notif {
		if note != nil {
			note(params)
		}
		return nil, nil
	}
	if handler == nil {
		return nil, fmt.Errorf("unhandled method %s", request.Method)
	}
	return handler(ctx, params)
}

// OnRequest registers the answer to a server-to-client request.
func (connection *lspConnection) OnRequest(method string, handler lspRequestHandler) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	connection.handlers[method] = handler
}

// OnNotification registers the handler for a server-to-client notification.
func (connection *lspConnection) OnNotification(
	method string,
	handler lspNotificationHandler,
) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	connection.notes[method] = handler
}

// Call sends a request and decodes its result into result.
func (connection *lspConnection) Call(
	ctx context.Context,
	method string,
	params any,
	result any,
) error {
	return connection.conn.Call(ctx, method, params, result)
}

// Notify sends a one-way message.
func (connection *lspConnection) Notify(ctx context.Context, method string, params any) error {
	return connection.conn.Notify(ctx, method, params)
}

// Close stops the server: the connection first, so the process gets a clean
// EOF on stdin, then the process group in case it ignores that.
func (connection *lspConnection) Close() {
	_ = connection.conn.Close()
	killLSPProcess(connection.cmd)
	_ = connection.cmd.Wait()
}

// lspStream adapts the child's pipes to the io.ReadWriteCloser jsonrpc2 wants,
// closing the process down with them.
type lspStream struct {
	stdout io.ReadCloser
	stdin  io.WriteCloser
	stderr io.ReadCloser
	cmd    *exec.Cmd
	once   sync.Once
}

func (stream *lspStream) Read(data []byte) (int, error) {
	return stream.stdout.Read(data)
}

func (stream *lspStream) Write(data []byte) (int, error) {
	return stream.stdin.Write(data)
}

func (stream *lspStream) Close() error {
	var err error
	stream.once.Do(func() {
		err = errors.Join(stream.stdin.Close(), stream.stdout.Close(), stream.stderr.Close())
	})
	return err
}
