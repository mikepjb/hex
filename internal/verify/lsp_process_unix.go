//go:build unix

package verify

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const lsp_wait_delay_ms uint32 = 2_000

// configureLSPProcess puts the server in its own process group.
//
// A language server is rarely one process: jdtls is a JVM that spawns its own
// children, and typescript-language-server forks tsserver. Killing the pid
// alone orphans that tree, and an orphaned language server holds a workspace's
// worth of memory until the machine is rebooted. As a group leader one signal
// reaches all of it.
func configureLSPProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Cancelling the context is the "stop the whole group" path; a graceful
	// stop closes stdin first and only signals a server that ignores it.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	// Bounds Wait in case an escaped descendant still holds the output pipes
	// open, which would otherwise leave Close blocked forever.
	cmd.WaitDelay = time.Duration(lsp_wait_delay_ms) * time.Millisecond
}

// killLSPProcess stops the server and everything it spawned.
func killLSPProcess(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		_ = cmd.Process.Kill()
	}
}
