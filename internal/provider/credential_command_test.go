package provider

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommandCredentialRunsTheCommandAndCaches(t *testing.T) {
	// The command is a shell script standing in for `gcloud auth
	// print-access-token`: it appends to a counter file so the test can see how
	// many times the token was actually fetched.
	dir := t.TempDir()
	counter := filepath.Join(dir, "runs")
	script := filepath.Join(dir, "token.sh")
	body := "#!/bin/sh\necho run >> " + counter + "\necho 'ya29.test-token'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cred := NewCommandCredential([]string{script})
	now := time.Now()
	cred.now = func() time.Time { return now }

	first := cred.Token(context.Background(), "")
	if first != "ya29.test-token" {
		t.Fatalf("expected the command's stdout as the bearer, got %q", first)
	}
	// A second call inside the TTL is a cache hit: the command must not run.
	if second := cred.Token(context.Background(), ""); second != first {
		t.Fatalf("expected the cached token, got %q", second)
	}
	if runs := countLines(t, counter); runs != 1 {
		t.Fatalf("expected the command to run once, ran %d times", runs)
	}
	// Past the TTL the token is re-fetched rather than reused.
	now = now.Add(token_ttl_default + time.Second)
	if refreshed := cred.Token(context.Background(), ""); refreshed != first {
		t.Fatalf("expected a re-fetched token, got %q", refreshed)
	}
	if runs := countLines(t, counter); runs != 2 {
		t.Fatalf("expected the command to run twice after the TTL, ran %d times", runs)
	}
}

func TestCommandCredentialRefetchesARejectedToken(t *testing.T) {
	// A 401 names the bearer the provider refused. Passing it back must bypass
	// the cache: holding a token the provider already rejected would only
	// repeat the failure until the TTL happened to expire.
	dir := t.TempDir()
	counter := filepath.Join(dir, "runs")
	script := filepath.Join(dir, "token.sh")
	body := "#!/bin/sh\necho run >> " + counter + "\necho 'ya29.fresh'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cred := NewCommandCredential([]string{script})
	if got := cred.Token(context.Background(), ""); got != "ya29.fresh" {
		t.Fatalf("expected a fresh token, got %q", got)
	}
	if got := cred.Token(context.Background(), "ya29.fresh"); got != "ya29.fresh" {
		t.Fatalf("a rejected bearer must trigger a new fetch, got %q", got)
	}
	if runs := countLines(t, counter); runs != 2 {
		t.Fatalf("expected two fetches, ran %d times", runs)
	}
}

func TestCommandCredentialFailsOpenOnAnEmptyOrBrokenCommand(t *testing.T) {
	// No command configured is the same shape as a missing API key: no bearer,
	// and the provider's own 401 is the error the user sees.
	if got := NewCommandCredential(nil).Token(context.Background(), ""); got != "" {
		t.Fatalf("an unconfigured command must resolve nothing, got %q", got)
	}
	// A command that exits non-zero resolves nothing rather than returning its
	// stderr as a bearer, which would put an error message on the wire.
	failing := NewCommandCredential([]string{"/bin/sh", "-c", "echo boom >&2; exit 1"})
	if got := failing.Token(context.Background(), ""); got != "" {
		t.Fatalf("a failing command must resolve nothing, got %q", got)
	}
	// A command that prints only whitespace is not a token either.
	blank := NewCommandCredential([]string{"/bin/sh", "-c", "echo '   '"})
	if got := blank.Token(context.Background(), ""); got != "" {
		t.Fatalf("blank output is not a token, got %q", got)
	}
}

func TestCommandCredentialErrorNamesNoOutput(t *testing.T) {
	// The error must not carry the command's stderr: `gcloud` writes the user's
	// account and project there, and the error lands in a transcript.
	cred := NewCommandCredential([]string{
		"/bin/sh", "-c", "echo secret-account@example.com >&2; exit 1",
	})
	_, err := cred.fetch(context.Background())
	if err == nil {
		t.Fatal("expected an error from a failing command")
	}
	if strings.Contains(err.Error(), "secret-account") {
		t.Fatalf("the error must not leak the command's stderr: %v", err)
	}
}

// countLines is how many lines a file has, for counting command invocations.
func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}
