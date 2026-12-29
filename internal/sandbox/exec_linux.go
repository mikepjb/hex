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
	// landlock_access_fs_refer guards a link or rename between two different
	// directories. It is the one right Landlock denies by default in any
	// ruleset that handles filesystem rights, even when it is not named as
	// handled: only an explicit directory rule can grant it. Without it a
	// cross-directory rename fails with EXDEV, which is what broke git - its
	// object transaction stages loose objects in .git/objects/incoming-* and
	// renames them into .git/objects/ab/... . Available since ABI 2.
	landlock_access_fs_refer uint64 = 1 << 13

	landlock_rule_path_beneath uint32 = 1
	// landlock_create_ruleset_version flags the ABI query in
	// landlock_create_ruleset, which then returns the highest supported
	// version instead of creating a ruleset.
	landlock_create_ruleset_version uint32 = 1 << 0
	// landlock_refer_min_abi is the first ABI that knows REFER; naming that
	// right to an older kernel's create_ruleset is an EINVAL.
	landlock_refer_min_abi int = 2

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
	handled := landlock_write_dir_rights
	if abi, err := landlockABI(); err == nil && abi >= landlock_refer_min_abi {
		// A cross-directory rename or link needs REFER granted as well as
		// handled. Leaving it out of the ruleset is what denied `git commit`
		// an EXDEV when its object transaction moved a staged loose object
		// out of .git/objects/incoming-* - the write looked ordinary to the
		// command and failed inside the kernel instead.
		handled |= landlock_access_fs_refer
	}
	ruleset_fd, err := createLandlockRuleset(handled)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(ruleset_fd) }()

	if err := allowReadableRoots(ruleset_fd, policy); err != nil {
		return err
	}
	rw_dirs := []string{policy.WorkDir, os.TempDir(), "/tmp"}
	for _, dir := range rw_dirs {
		_ = addPathRule(ruleset_fd, dir, handled)
	}
	_ = addPathRule(
		ruleset_fd,
		"/dev/null",
		landlock_access_fs_read_file|landlock_access_fs_write_file,
	)

	_, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(ruleset_fd), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// createLandlockRuleset builds a ruleset that handles the given filesystem
// rights and returns its descriptor, without restricting anything yet. It is
// split out so a test can name REFER as handled and confirm the kernel accepts
// it, without applying a domain it cannot undo.
func createLandlockRuleset(handled uint64) (int, error) {
	attr := landlockRulesetAttr{HandledAccessFS: handled}
	fd, _, errno := unix.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)),
		unsafe.Sizeof(attr),
		0,
	)
	if errno != 0 {
		return 0, errno
	}
	return int(fd), nil
}

// landlockABI reports the highest Landlock ABI the running kernel supports.
// create_ruleset with the version flag returns it as the syscall result
// instead of a file descriptor, and does not restrict anything.
func landlockABI() (int, error) {
	version, _, errno := unix.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		0,
		0,
		uintptr(landlock_create_ruleset_version),
	)
	if errno != 0 {
		return 0, errno
	}
	return int(version), nil
}

// allowReadableRoots grants read everywhere except the secret paths. Any
// directory that is an ancestor of a secret cannot be granted whole, because
// the grant would cover the secret too: it is expanded one level instead and
// the same rule applied to each child. That makes the carve-out follow the
// secret rather than assuming it sits under ~/.config, which XDG_CONFIG_HOME
// is free to move.
func allowReadableRoots(ruleset_fd int, policy Policy) error {
	if _, err := os.ReadDir("/"); err != nil {
		return err
	}
	expand := map[string]bool{}
	for _, secret := range policy.SecretPaths {
		for dir := filepath.Dir(secret); ; dir = filepath.Dir(dir) {
			expand[dir] = true
			if dir == string(filepath.Separator) {
				break
			}
		}
	}
	return allowDirMinusSecrets(ruleset_fd, string(filepath.Separator), policy, expand)
}

// allowDirMinusSecrets grants read on dir. A secret is skipped, an ancestor of
// a secret is expanded in place of a grant, and anything else gets the plain
// read grant.
func allowDirMinusSecrets(
	ruleset_fd int,
	dir string,
	policy Policy,
	expand map[string]bool,
) error {
	if policy.isSecretPath(dir) {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		_ = addPathRule(ruleset_fd, dir, landlock_read_dir_rights)
		return nil
	}
	for _, entry := range entries {
		full := filepath.Join(dir, entry.Name())
		switch {
		case policy.isSecretPath(full):
			continue
		case expand[full]:
			_ = allowDirMinusSecrets(ruleset_fd, full, policy, expand)
		default:
			_ = addPathRule(ruleset_fd, full, landlock_read_dir_rights)
		}
	}
	return nil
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
