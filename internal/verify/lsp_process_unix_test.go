//go:build unix

package verify

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A language server is a process tree, not a process: jdtls is a JVM that
// spawns its own children and tsserver is forked by its wrapper. Killing only
// the pid orphans that tree, so a hard kill has to reach the whole group.
func TestLSPProcessGroupKillReachesChildren(t *testing.T) {
	dir := t.TempDir()
	pid_file := filepath.Join(dir, "child.pid")
	// The shell forks a long sleep and records its pid, then waits: the sleep
	// is exactly the descendant a pid-only kill would leave behind.
	script := "sleep 300 & echo $! > " + pid_file + "; wait"
	conn, err := startLSPConnection(context.Background(), lspStart{
		root:    dir,
		command: "/bin/sh",
		args:    []string{"-c", script},
	})
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}
	child := waitForChildPID(t, pid_file)
	conn.Close()

	if !waitForProcessExit(child, 3*time.Second) {
		t.Fatalf("the server's child %d outlived the kill", child)
	}
}

// waitForProcessExit polls for a pid to disappear. It reports false when the
// pid is still alive at the deadline.
func waitForProcessExit(pid int, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		select {
		case <-deadline:
			return false
		default:
		}
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitForChildPID waits for the helper shell to write the pid of the child it
// forked, so the test has something to check has died.
func waitForChildPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		content, err := os.ReadFile(path)
		if err == nil {
			pid, parse_err := strconv.Atoi(strings.TrimSpace(string(content)))
			if parse_err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the helper shell never reported its child's pid")
	return 0
}
