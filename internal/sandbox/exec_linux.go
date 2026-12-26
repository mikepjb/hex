//go:build linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	landlock_access_fs_execute     uint64 = 1 << 0
	landlock_access_fs_write_file  uint64 = 1 << 1
	landlock_access_fs_read_file   uint64 = 1 << 2
	landlock_access_fs_read_dir    uint64 = 1 << 3
	landlock_access_fs_remove_dir  uint64 = 1 << 4
	landlock_access_fs_remove_file uint64 = 1 << 5
	landlock_access_fs_make_char   uint64 = 1 << 6
	landlock_access_fs_make_dir    uint64 = 1 << 7
	landlock_access_fs_make_reg    uint64 = 1 << 8
	landlock_access_fs_make_sock   uint64 = 1 << 9
	landlock_access_fs_make_fifo   uint64 = 1 << 10
	landlock_access_fs_make_block  uint64 = 1 << 11
	landlock_access_fs_make_sym    uint64 = 1 << 12

	landlock_rule_path_beneath uint32 = 1

	landlock_read_file_rights = landlock_access_fs_execute | landlock_access_fs_read_file
	landlock_read_dir_rights  = landlock_read_file_rights | landlock_access_fs_read_dir
	landlock_write_dir_rights = landlock_read_dir_rights |
		landlock_access_fs_write_file |
		landlock_access_fs_remove_dir |
		landlock_access_fs_remove_file |
		landlock_access_fs_make_char |
		landlock_access_fs_make_dir |
		landlock_access_fs_make_reg |
		landlock_access_fs_make_sock |
		landlock_access_fs_make_fifo |
		landlock_access_fs_make_block |
		landlock_access_fs_make_sym
)

type landlockRulesetAttr struct {
	HandledAccessFS uint64
}

type landlockPathBeneathAttr struct {
	AllowedAccess uint64
	ParentFD      int32
}

func WrapCommand(
	ctx context.Context,
	hex_exe string,
	policy Policy,
	command string,
) *exec.Cmd {
	var cmd *exec.Cmd
	if hex_exe != "" {
		cmd = exec.CommandContext(
			ctx,
			hex_exe,
			"__sandbox",
			"--workdir", policy.WorkDir,
			"--",
			command,
		)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", command)
	}
	cmd.Dir = policy.WorkDir
	cmd.Env = ScrubEnv(os.Environ())
	configureCommandProcess(cmd)
	return cmd
}

// RunHelper applies irreversible Landlock LSM filesystem confinement and
// replaces the helper process with /bin/sh -c <command>.
func RunHelper(policy Policy, command string) error {
	if err := ApplyLandlock(policy); err != nil {
		if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EOPNOTSUPP) {
			return fmt.Errorf("apply landlock sandbox: %w", err)
		}
	}
	if err := os.Chdir(policy.WorkDir); err != nil {
		return err
	}
	return syscall.Exec("/bin/sh", []string{"sh", "-c", command}, ScrubEnv(os.Environ()))
}

func ApplyLandlock(policy Policy) error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl NO_NEW_PRIVS: %w", err)
	}
	attr := landlockRulesetAttr{HandledAccessFS: landlock_write_dir_rights}
	ruleset_fd, _, errno := unix.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)),
		unsafe.Sizeof(attr),
		0,
	)
	if errno != 0 {
		return errno
	}
	defer func() { _ = unix.Close(int(ruleset_fd)) }()

	if err := allowReadableRoots(int(ruleset_fd), policy); err != nil {
		return err
	}
	rw_dirs := []string{policy.WorkDir, os.TempDir(), "/tmp"}
	for _, dir := range rw_dirs {
		_ = addPathRule(int(ruleset_fd), dir, landlock_write_dir_rights)
	}
	_ = addPathRule(
		int(ruleset_fd),
		"/dev/null",
		landlock_access_fs_read_file|landlock_access_fs_write_file,
	)

	_, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, ruleset_fd, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

func allowReadableRoots(ruleset_fd int, policy Policy) error {
	top_entries, err := os.ReadDir("/")
	if err != nil {
		return err
	}
	for _, entry := range top_entries {
		full := filepath.Join("/", entry.Name())
		if policy.HomeDir != "" && pathWithin(policy.HomeDir, full) {
			allowHomeMinusSecrets(ruleset_fd, policy)
			continue
		}
		_ = addPathRule(ruleset_fd, full, landlock_read_dir_rights)
	}
	return nil
}

func allowHomeMinusSecrets(ruleset_fd int, policy Policy) {
	entries, err := os.ReadDir(policy.HomeDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		full := filepath.Join(policy.HomeDir, entry.Name())
		if policy.isSecretPath(full) {
			continue
		}
		if entry.Name() == ".config" {
			allowConfigMinusHex(ruleset_fd, full, policy)
			continue
		}
		_ = addPathRule(ruleset_fd, full, landlock_read_dir_rights)
	}
}

func allowConfigMinusHex(ruleset_fd int, config_dir string, policy Policy) {
	entries, err := os.ReadDir(config_dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		full := filepath.Join(config_dir, entry.Name())
		if policy.isSecretPath(full) {
			continue
		}
		_ = addPathRule(ruleset_fd, full, landlock_read_dir_rights)
	}
}

func addPathRule(ruleset_fd int, path string, rights uint64) error {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		rights &= landlock_read_file_rights | landlock_access_fs_write_file
	}
	rule := landlockPathBeneathAttr{
		AllowedAccess: rights,
		ParentFD:      int32(fd),
	}
	_, _, errno := unix.Syscall6(
		unix.SYS_LANDLOCK_ADD_RULE,
		uintptr(ruleset_fd),
		uintptr(landlock_rule_path_beneath),
		uintptr(unsafe.Pointer(&rule)),
		0,
		0,
		0,
	)
	if errno != 0 {
		return errno
	}
	return nil
}
