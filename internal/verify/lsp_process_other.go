//go:build !unix

package verify

import "os/exec"

// configureLSPProcess is a no-op where a process group is not something this
// package sets: on Windows the tree is a job object, which is not ours here.
func configureLSPProcess(cmd *exec.Cmd) {}

// killLSPProcess stops the server itself, which is as far as this package can
// reach on a platform without process groups.
func killLSPProcess(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
