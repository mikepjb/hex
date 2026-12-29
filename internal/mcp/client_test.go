package mcp

import (
	"encoding/json"
	"testing"
)

func TestDecodeResponseReadsPlainJSON(t *testing.T) {
	body := []byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"a"}]}}`)
	response, ok := decodeResponse(body)
	if !ok {
		t.Fatal("expected a JSON-RPC object")
	}
	if response.Error != nil {
		t.Fatalf("unexpected error: %+v", response.Error)
	}
	if len(response.Result) == 0 {
		t.Fatal("expected a result")
	}
}

func TestDecodeResponseReadsSSEStream(t *testing.T) {
	// A streamable-HTTP server may answer a POST with an SSE body: a
	// notification first, then the response object this call asked for.
	body := []byte("event: message\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{}\r\n" +
		"\r\n" +
		"event: message\r\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"ok\":true}}\r\n" +
		"\r\n")
	response, ok := decodeResponse(body)
	if !ok {
		t.Fatal("expected the stream to carry a JSON-RPC result")
	}
	if response.Error != nil {
		t.Fatalf("unexpected error: %+v", response.Error)
	}
	if string(response.Result) != `{"ok":true}` {
		t.Fatalf("expected the response payload, got %s", response.Result)
	}
}

func TestDecodeResponseRejectsEmptyBody(t *testing.T) {
	if _, ok := decodeResponse([]byte("   \n")); ok {
		t.Fatal("expected an empty body to decode as nothing")
	}
}

func TestDecodeResponseReadsJSONRPCError(t *testing.T) {
	body := []byte(`{"jsonrpc":"2.0","id":3,"error":{"code":-32601,"message":"no such tool"}}`)
	response, ok := decodeResponse(body)
	if !ok {
		t.Fatal("expected a JSON-RPC object")
	}
	if response.Error == nil {
		t.Fatal("expected an error object")
	}
	if response.Error.message() != "no such tool (code -32601)" {
		t.Fatalf("unexpected message %q", response.Error.message())
	}
}

func TestSSEDataLinesJoinsMultiLineEvent(t *testing.T) {
	payloads := sseDataLines("data: {\"a\":\ndata: 1}\n\ndata: second\n")
	if len(payloads) != 2 {
		t.Fatalf("expected two payloads, got %d: %v", len(payloads), payloads)
	}
	if payloads[0] != "{\"a\":\n1}" {
		t.Fatalf("unexpected first payload %q", payloads[0])
	}
}

func TestToolResultContentIsJoinedInOrder(t *testing.T) {
	body := []byte(`{"result":{"content":[` +
		`{"type":"text","text":"first"},` +
		`{"type":"image","data":"ignored"},` +
		`{"type":"text","text":"second"}],"isError":true}}`)
	response, ok := decodeResponse(body)
	if !ok {
		t.Fatal("expected a result")
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected the error flag to survive decoding")
	}
	if len(result.Content) != 3 || result.Content[2].Text != "second" {
		t.Fatalf("unexpected content %+v", result.Content)
	}
}
