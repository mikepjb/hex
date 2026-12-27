package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	daemon_start_timeout_ms uint32 = 5_000
	daemon_stop_timeout_ms  uint32 = 5_000
	daemon_poll_interval_ms uint32 = 100
	daemon_file_mode               = 0o600
	daemon_dir_mode                = 0o700
)

func SocketPath(data_dir string) string {
	return filepath.Join(data_dir, "hex.sock")
}

// ControlSocketPath is where an interactive TUI publishes its control socket.
// It is separate from the daemon socket so a running daemon and a running TUI
// can both be inspected, and it only exists when the TUI was started with
// --control-socket.
func ControlSocketPath(data_dir string) string {
	return filepath.Join(data_dir, "hex-tui.sock")
}

func PIDPath(data_dir string) string {
	return filepath.Join(data_dir, "hex.pid")
}

func LogPath(data_dir string) string {
	return filepath.Join(data_dir, "server.log")
}

func WritePIDFile(data_dir string, pid int) error {
	if err := os.MkdirAll(data_dir, daemon_dir_mode); err != nil {
		return err
	}
	content := []byte(strconv.Itoa(pid) + "\n")
	return os.WriteFile(PIDPath(data_dir), content, daemon_file_mode)
}

func RemovePIDFile(data_dir string) {
	_ = os.Remove(PIDPath(data_dir))
}

func ReadPIDFile(data_dir string) (int, error) {
	raw, err := os.ReadFile(PIDPath(data_dir))
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, errors.New("invalid daemon PID file")
	}
	return pid, nil
}

func DaemonStatus(ctx context.Context, data_dir string) (HealthResponse, error) {
	client := NewUnixClient(SocketPath(data_dir))
	return client.Health(ctx)
}

func StartDaemon(
	ctx context.Context,
	executable string,
	data_dir string,
	extra_args []string,
) (HealthResponse, error) {
	if health, err := DaemonStatus(ctx, data_dir); err == nil && health.OK {
		return health, nil
	}
	if err := os.MkdirAll(data_dir, daemon_dir_mode); err != nil {
		return HealthResponse{}, err
	}
	log_file, err := os.OpenFile(
		LogPath(data_dir),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND,
		daemon_file_mode,
	)
	if err != nil {
		return HealthResponse{}, fmt.Errorf("open daemon log: %w", err)
	}
	defer func() { _ = log_file.Close() }()

	args := append([]string{"serve", "--foreground"}, extra_args...)
	cmd := exec.Command(executable, args...)
	cmd.Stdout = log_file
	cmd.Stderr = log_file
	// Start a new POSIX session so the daemon survives terminal exit on macOS and Linux.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		return HealthResponse{}, fmt.Errorf("start hex daemon: %w", err)
	}
	_ = cmd.Process.Release()

	deadline := time.Now().Add(time.Duration(daemon_start_timeout_ms) * time.Millisecond)
	client := NewUnixClient(SocketPath(data_dir))
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return HealthResponse{}, err
		}
		if health, err := client.Health(ctx); err == nil && health.OK {
			return health, nil
		}
		time.Sleep(time.Duration(daemon_poll_interval_ms) * time.Millisecond)
	}
	return HealthResponse{}, fmt.Errorf(
		"hex daemon did not become ready (see %s)",
		LogPath(data_dir),
	)
}

func StopDaemon(ctx context.Context, data_dir string) error {
	pid, err := ReadPIDFile(data_dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("hex daemon is not running")
		}
		return err
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := process.Signal(syscall.SIGTERM); err != nil {
		RemovePIDFile(data_dir)
		_ = os.Remove(SocketPath(data_dir))
		return nil
	}

	deadline := time.Now().Add(time.Duration(daemon_stop_timeout_ms) * time.Millisecond)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := process.Signal(syscall.Signal(0)); err != nil {
			RemovePIDFile(data_dir)
			_ = os.Remove(SocketPath(data_dir))
			return nil
		}
		time.Sleep(time.Duration(daemon_poll_interval_ms) * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for hex daemon pid %d to stop", pid)
}
