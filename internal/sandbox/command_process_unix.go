//go:build unix

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const command_wait_delay_ms uint32 = 2_000

// configureCommandProcess puts the wrapped command in its own process group so
// cancellation kills the whole shell pipeline, and bounds Wait in case an
// escaped descendant keeps the output pipes open.
func configureCommandProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
	cmd.WaitDelay = time.Duration(command_wait_delay_ms) * time.Millisecond
}
