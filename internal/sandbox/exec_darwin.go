//go:build darwin

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

func WrapCommand(
	ctx context.Context,
	_ string,
	policy Policy,
	command string,
) *exec.Cmd {
	profile := BuildSeatbeltProfile(policy)
	cmd := exec.CommandContext(
		ctx,
		"/usr/bin/sandbox-exec",
		"-p", profile,
		"/bin/sh", "-c", command,
	)
	cmd.Dir = policy.WorkDir
	cmd.Env = ScrubEnv(os.Environ())
	configureCommandProcess(cmd)
	return cmd
}

func RunHelper(policy Policy, command string) error {
	if err := os.Chdir(policy.WorkDir); err != nil {
		return err
	}
	return syscall.Exec("/bin/sh", []string{"sh", "-c", command}, ScrubEnv(os.Environ()))
}
