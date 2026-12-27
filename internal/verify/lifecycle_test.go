package verify

import (
	"context"
	"testing"
	"time"
)

func TestLSPManagerStopsLiveServerOnShutdown(t *testing.T) {
	if resolveBinary(".", "typescript-language-server") == "" {
		t.Skip("typescript-language-server not installed")
	}
	manager := newLSPManager()
	server := defaultLSPServers()[0]
	ctx := context.Background()
	session, err := manager.sessionFor(ctx, server, "/tmp/tsproj2")
	if err != nil {
		t.Skipf("cannot start server here: %v", err)
	}
	if session.client == nil {
		t.Fatal("expected a started client")
	}
	manager.shutdown()
	manager.mu.Lock()
	remaining := len(manager.sessions)
	manager.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected no sessions after shutdown, got %d", remaining)
	}
	session.starting.Lock()
	stopped := session.client == nil
	session.starting.Unlock()
	if !stopped {
		t.Fatal("expected the client to be cleared on shutdown")
	}
	time.Sleep(200 * time.Millisecond)
}
