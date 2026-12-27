package verify

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestLSPStubServer is a language server when re-executed by the test below.
// It answers initialize with workspace.textDocumentContent in the plural
// "schemes" form — the shape powernap's generated union rejects — and
// publishes one diagnostic for every document opened.
func TestLSPStubServer(t *testing.T) {
	if os.Getenv("HEX_LSP_STUB") != "1" {
		t.Skip("helper process")
	}
	decoder := newLSPMessageReader(os.Stdin)
	encoder := newLSPMessageWriter(os.Stdout)
	for {
		method, id, ok, err := decoder.next()
		if err != nil || !ok {
			return
		}
		switch method {
		case "initialize":
			encoder.reply(id, `{"capabilities":{"workspace":`+
				`{"textDocumentContent":{"schemes":["jdt"]}}}}`)
		case "textDocument/didOpen":
			encoder.notify("textDocument/publishDiagnostics",
				`{"uri":"`+pathToURI(os.Getenv("HEX_LSP_STUB_URI"))+`","diagnostics":[`+
					`{"range":{"start":{"line":0,"character":0},`+
					`"end":{"line":0,"character":1}},"code":"2322","message":"stub"}]}`)
		}
	}
}

// A server that answers initialize with a field our own client does not model
// must still handshake: the result is read as raw JSON precisely so a shape we
// never inspect cannot fail the connection.
func TestLSPInitializeIgnoresUnknownCapabilityShapes(t *testing.T) {
	dir := t.TempDir()
	document := filepath.Join(dir, "a.ts")
	writeFileOrFail(t, document, "const x = 1\n")
	t.Setenv("HEX_LSP_STUB", "1")
	t.Setenv("HEX_LSP_STUB_URI", document)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client, err := startLSPClient(ctx, lspStart{
		root:    dir,
		command: os.Args[0],
		args:    []string{"-test.run=TestLSPStubServer"},
	})
	if err != nil {
		t.Fatalf("handshake with a spec-shaped initialize result failed: %v", err)
	}
	defer client.kill()
	uri := pathToURI(document)
	mark := client.mark(uri)
	if err := client.open(ctx, uri, 1, "const x = 1\n"); err != nil {
		t.Fatalf("didOpen failed: %v", err)
	}
	if client.waitForFileDiagnostics(ctx, uri, mark, 1, 5*time.Second) {
		t.Fatal("expected the stub's publication")
	}
	found := client.diagnosticsFor(dir)
	if len(found) != 1 || found[0].Rule != "lsp/2322" {
		t.Fatalf("expected the stub's diagnostic, got %+v", found)
	}
}

// lspMessageReader frames Content-Length messages for the stub server.
type lspMessageReader struct {
	reader *bufio.Reader
}

func newLSPMessageReader(input io.Reader) *lspMessageReader {
	return &lspMessageReader{reader: bufio.NewReader(input)}
}

// next reads one message and returns its method and id, with ok false at EOF.
func (reader *lspMessageReader) next() (method string, id any, ok bool, err error) {
	length := 0
	for {
		line, read_err := reader.reader.ReadString('\n')
		if read_err != nil {
			return "", nil, false, read_err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if value, found := strings.CutPrefix(line, "Content-Length:"); found {
			length, _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	body := make([]byte, length)
	if _, read_err := io.ReadFull(reader.reader, body); read_err != nil {
		return "", nil, false, read_err
	}
	var message struct {
		Method string `json:"method"`
		ID     any    `json:"id"`
	}
	if decode_err := json.Unmarshal(body, &message); decode_err != nil {
		return "", nil, false, decode_err
	}
	return message.Method, message.ID, true, nil
}

// lspMessageWriter frames Content-Length messages for the stub server.
type lspMessageWriter struct {
	writer io.Writer
}

func newLSPMessageWriter(output io.Writer) *lspMessageWriter {
	return &lspMessageWriter{writer: output}
}

func (writer *lspMessageWriter) send(body string) {
	// A write failure means the client is gone; the next read sees the EOF.
	_, _ = fmt.Fprintf(writer.writer, "Content-Length: %d\r\n\r\n%s", len(body), body)
}

func (writer *lspMessageWriter) reply(id any, result string) {
	writer.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%v,"result":%s}`, id, result))
}

func (writer *lspMessageWriter) notify(method string, params string) {
	writer.send(fmt.Sprintf(
		`{"jsonrpc":"2.0","method":%q,"params":%s}`, method, params,
	))
}
