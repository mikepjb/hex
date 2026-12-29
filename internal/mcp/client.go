// Package mcp is a Model Context Protocol client for servers Hex reaches over
// streamable HTTP. A remote server is the one kind of integration Hex cannot
// hold a credential for and should not try to: an organisation that has already
// authenticated a Grafana or Slack MCP server has done the hard part, and Hex
// only has to speak JSON-RPC to it.
//
// The surface is deliberately the read side of the protocol — initialize,
// tools/list, tools/call — and nothing else. There is no resources API and no
// sampling, so a server that offers them cannot reach further into Hex than the
// tools the config allowed.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// response_bytes_max bounds one JSON-RPC response. A tool result is a
	// summary the model reads, not a database: a server that would send more
	// than this answered a query that needed narrowing, and the error says so.
	response_bytes_max int64 = 1 << 20
	// error_bytes_max bounds the body kept for an HTTP error message.
	error_bytes_max int64 = 4 << 10
	// protocol_version is the MCP revision this client speaks. A server that
	// wants an older one answers with the version it chose, which is accepted:
	// the three methods used here have not changed shape between revisions.
	protocol_version = "2025-06-18"
	// client_name identifies Hex in the server's logs.
	client_name                 = "hex"
	tools_list_pages_max uint32 = 20
)

// Tool is one server tool in the shape Hex exposes it: a name, a description
// the model reads, and the JSON schema of its arguments.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// ToolResult is the text a tool call produced. A server may return several
// content blocks; they are joined in order.
type ToolResult struct {
	Text    string
	IsError bool
}

// Client is a connection to one streamable-HTTP MCP server. It is safe for
// concurrent use: the tool catalogue is filled once behind a mutex, and each
// call is an independent POST.
type Client struct {
	name      string
	endpoint  string
	http      *http.Client
	token     string
	header    string
	mu        sync.Mutex
	session   string
	next_id   int64
	tools     []Tool
	tools_set bool
	oauth     *oauthCredential
}

// Options configures one server. Bearer is sent as an Authorization header when
// set; HeaderName and HeaderValue carry the credential of a server that expects
// its own header instead, such as an auth-proxy identity header.
type Options struct {
	Name        string
	URL         string
	Bearer      string
	HeaderName  string
	HeaderValue string
	// OAuth takes the bearer from a credential this client fetches and
	// refreshes itself, instead of a value the config already held. A server
	// that authenticates a human through an identity provider needs it: there
	// is no long-lived token to configure.
	OAuth   *OAuthSpec
	Timeout time.Duration
}

// New builds a client. It does not connect: the first request is the
// handshake, so a config load stays free of network I/O and a server that is
// down at startup is a per-call error rather than a failed session.
func New(opts Options) (*Client, error) {
	parsed, err := url.Parse(strings.TrimSpace(opts.URL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" {
		return nil, errors.New("mcp: server url must be a valid http or https URL")
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		return nil, errors.New("mcp: server name cannot be empty")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := &Client{
		name:     name,
		endpoint: strings.TrimRight(strings.TrimSpace(opts.URL), "/"),
		http:     &http.Client{Timeout: timeout},
		token:    strings.TrimSpace(opts.Bearer),
		header:   strings.TrimSpace(opts.HeaderName),
		session:  "",
		next_id:  0,
	}
	if opts.OAuth != nil {
		credential, oauth_err := newOAuthCredential(*opts.OAuth)
		if oauth_err != nil {
			return nil, oauth_err
		}
		client.oauth = credential
	}
	return client, nil
}

// Name is the server's configured name, which prefixes every tool Hex exposes.
func (client *Client) Name() string { return client.name }

// ListTools returns the server's catalogue, asking once and caching it. A
// failed listing is not cached, so a server that was unreachable is asked again
// on the next turn.
func (client *Client) ListTools(ctx context.Context) ([]Tool, error) {
	client.mu.Lock()
	if client.tools_set {
		tools := client.tools
		client.mu.Unlock()
		return tools, nil
	}
	client.mu.Unlock()

	if err := client.connect(ctx); err != nil {
		return nil, err
	}
	var tools []Tool
	cursor := ""
	more := true
	for page := uint32(0); page < tools_list_pages_max && more; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var result struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := client.call(ctx, "tools/list", params, &result); err != nil {
			return nil, err
		}
		tools = append(tools, result.Tools...)
		more = result.NextCursor != ""
		cursor = result.NextCursor
	}
	client.mu.Lock()
	client.tools = tools
	client.tools_set = true
	client.mu.Unlock()
	return tools, nil
}

// CallTool runs one tool and returns its text. The name is the server's own
// name; the namespacing Hex exposes to the model is the registry's business.
func (client *Client) CallTool(
	ctx context.Context,
	name string,
	arguments json.RawMessage,
) (ToolResult, error) {
	if err := client.connect(ctx); err != nil {
		return ToolResult{}, err
	}
	args := map[string]any{}
	if len(bytes.TrimSpace(arguments)) > 0 {
		if err := json.Unmarshal(arguments, &args); err != nil {
			return ToolResult{}, fmt.Errorf("mcp: invalid tool arguments: %w", err)
		}
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	params := map[string]any{"name": name, "arguments": args}
	if err := client.call(ctx, "tools/call", params, &result); err != nil {
		return ToolResult{}, err
	}
	parts := make([]string, 0, len(result.Content))
	for _, block := range result.Content {
		if block.Type != "" && block.Type != "text" {
			continue
		}
		if block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return ToolResult{Text: strings.Join(parts, "\n"), IsError: result.IsError}, nil
}

// connect performs the initialize handshake once. A session id the server hands
// back is sent on every later request, which is how a stateful server keeps the
// session; a stateless one answers without it and works the same way.
func (client *Client) connect(ctx context.Context) error {
	client.mu.Lock()
	if client.session != "" {
		client.mu.Unlock()
		return nil
	}
	client.mu.Unlock()

	params := map[string]any{
		"protocolVersion": protocol_version,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": client_name, "version": "1"},
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := client.call(ctx, "initialize", params, &result); err != nil {
		return err
	}
	// The 2025 revision opens with a notification. A server that predates it
	// may not answer, and an error here is not worth failing the connection
	// for: the session id is what this handshake actually established.
	_ = client.notify(ctx, "notifications/initialized", map[string]any{})

	client.mu.Lock()
	if client.session == "" {
		// Stateless servers return no session header. Mark the handshake done
		// with a sentinel so it is not repeated on every call.
		client.session = "-"
	}
	client.mu.Unlock()
	return nil
}

// call sends one JSON-RPC request and decodes its result. The transport is the
// streamable-HTTP one: a POST whose answer is either a JSON body or an SSE
// stream carrying the response object.
func (client *Client) call(
	ctx context.Context,
	method string,
	params any,
	out any,
) error {
	client.mu.Lock()
	client.next_id++
	id := client.next_id
	session := client.session
	client.mu.Unlock()

	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	body, header, err := client.post(ctx, payload, session)
	if err != nil {
		return err
	}
	if session == "" && header != "" {
		client.mu.Lock()
		client.session = header
		client.mu.Unlock()
	}
	response, ok := decodeResponse(body)
	if !ok {
		return fmt.Errorf("mcp: %s response carried no JSON-RPC object (id %d)", method, id)
	}
	if response.Error != nil {
		return fmt.Errorf("mcp: %s: %s", method, response.Error.message())
	}
	if out == nil || len(response.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(response.Result, out); err != nil {
		return fmt.Errorf("mcp: decode %s result: %w", method, err)
	}
	return nil
}

// notify sends one JSON-RPC notification: a request with no id and no answer.
func (client *Client) notify(ctx context.Context, method string, params any) error {
	client.mu.Lock()
	session := client.session
	client.mu.Unlock()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	_, _, err = client.post(ctx, payload, session)
	return err
}

// credential returns the bearer to send: the configured one, or a token the
// oauth credential resolved and renewed.
func (client *Client) credential(ctx context.Context) (string, error) {
	if client.oauth != nil {
		token, err := client.oauth.bearer(ctx)
		if err != nil {
			return "", err
		}
		client.mu.Lock()
		client.token = token
		client.mu.Unlock()
		return token, nil
	}
	return client.token, nil
}

// post sends the JSON-RPC payload and returns the response body and the MCP
// session id the server set, if any.
func (client *Client) post(
	ctx context.Context,
	payload []byte,
	session string,
) ([]byte, string, error) {
	request, err := http.NewRequestWithContext(
		ctx, http.MethodPost, client.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if session != "" && session != "-" {
		request.Header.Set("Mcp-Session-Id", session)
	}
	credential, err := client.credential(ctx)
	if err != nil {
		return nil, "", err
	}
	if credential != "" {
		request.Header.Set("Authorization", "Bearer "+credential)
	}
	if client.header != "" {
		request.Header.Set(client.header, credential)
	}

	response, err := client.http.Do(request)
	if err != nil {
		return nil, "", fmt.Errorf("mcp: %s: %w", client.name, err)
	}
	defer func() { _ = response.Body.Close() }()
	session_id := strings.TrimSpace(response.Header.Get("Mcp-Session-Id"))
	if response.StatusCode == http.StatusUnauthorized && client.oauth != nil {
		// A bearer the server refused is dropped once, so the next call asks
		// the provider for a new one rather than replaying the stale token.
		client.oauth.invalidate(client.token)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, error_bytes_max))
		message := strings.TrimSpace(string(body))
		if message == "" {
			message = http.StatusText(response.StatusCode)
		}
		return nil, session_id, fmt.Errorf(
			"mcp: %s returned HTTP %d: %s", client.name, response.StatusCode, message)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, response_bytes_max+1))
	if err != nil {
		return nil, session_id, fmt.Errorf("mcp: read response: %w", err)
	}
	if int64(len(body)) > response_bytes_max {
		return nil, session_id, fmt.Errorf(
			"mcp: %s response exceeded %d bytes; narrow the query",
			client.name, response_bytes_max)
	}
	return body, session_id, nil
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (err *rpcError) message() string {
	return fmt.Sprintf("%s (code %d)", err.Message, err.Code)
}

// decodeResponse reads the JSON-RPC object out of a response body. A server may
// answer with plain JSON or with an SSE stream carrying the object, so both are
// accepted: the stream carries notifications before the result, and the first
// object with a result or an error is the one this request asked for.
func decodeResponse(body []byte) (rpcResponse, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return rpcResponse{}, false
	}
	if trimmed[0] == '{' {
		var response rpcResponse
		if err := json.Unmarshal(trimmed, &response); err != nil {
			return rpcResponse{}, false
		}
		return response, true
	}
	var response rpcResponse
	for _, data := range sseDataLines(string(trimmed)) {
		response = rpcResponse{}
		if err := json.Unmarshal([]byte(data), &response); err != nil {
			continue
		}
		if response.Error != nil || len(response.Result) > 0 {
			return response, true
		}
	}
	return rpcResponse{}, false
}

// sseDataLines collects the payloads of one SSE body: the data lines of each
// event, joined per event.
func sseDataLines(body string) []string {
	var payloads []string
	var current []string
	flush := func() {
		if len(current) > 0 {
			payloads = append(payloads, strings.Join(current, "\n"))
			current = nil
		}
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			flush()
			continue
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			current = append(current, strings.TrimSpace(data))
		}
	}
	flush()
	return payloads
}
