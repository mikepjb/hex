package verify

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Outside a git repository there is nothing to diff, so the budget rule has no
// block to measure. Verify must report that as a skip, not as a failure and not
// as a diagnostic, while the file-scoped checks still run.
func TestVerifyOutsideGitRepoSkipsBudget(t *testing.T) {
	dir := t.TempDir()
	probe := exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree")
	if err := probe.Run(); err == nil {
		t.Skip("temp dir is inside a git repository")
	}
	// A file the rules would flag if it were in scope; without a diff there is
	// no added-line range to scope them to, so it stays unreported.
	content := strings.Repeat("a", 120) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "wide.go"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	options := DefaultOptions(dir)
	options.Adapters = nil
	report, err := Verify(context.Background(), options)
	if err != nil {
		t.Fatalf("verify outside a repo must not fail: %v", err)
	}
	if report.AddedNonBlankLines != 0 {
		t.Fatalf("no diff means no counted lines, got %d", report.AddedNonBlankLines)
	}
	if report.HasDiagnostics() {
		t.Fatalf("nothing is in scope without a diff, got %+v", report.Diagnostics)
	}
	if len(report.Skipped) == 0 || !strings.Contains(report.Skipped[0], "not a git repository") {
		t.Fatalf("expected a skipped note about the repo, got %v", report.Skipped)
	}
	if strings.Contains(report.FormatText(), "block over budget") {
		t.Fatalf("outside-repo report must not read as a handoff:\n%s", report.FormatText())
	}
}

func TestCollectDiffOutsideGitRepoReturnsSentinel(t *testing.T) {
	dir := t.TempDir()
	_, err := CollectDiff(context.Background(), DefaultOptions(dir))
	if !errors.Is(err, ErrOutsideGitRepo) {
		t.Fatalf("expected ErrOutsideGitRepo, got %v", err)
	}
}

// A repository with no commit has no HEAD: every file is an addition, so the
// budget still applies rather than the git call failing the whole verify.
func TestVerifyCountsAdditionsBeforeFirstCommit(t *testing.T) {
	repo_dir := t.TempDir()
	runGit(t, repo_dir, "init")
	new_file := filepath.Join(repo_dir, "new.go")
	if err := os.WriteFile(new_file, []byte("package a\nconst b = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// git ls-files skips ignored paths, so an added-but-ignored file must not
	// be charged to the block.
	secret_file := filepath.Join(repo_dir, "secret.txt")
	if err := os.WriteFile(secret_file, []byte("x\ny\nz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ignore_file := filepath.Join(repo_dir, ".gitignore")
	if err := os.WriteFile(ignore_file, []byte("secret.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	options := DefaultOptions(repo_dir)
	options.Adapters = nil
	options.AdditionsMax = 2
	report, err := Verify(context.Background(), options)
	if err != nil {
		t.Fatalf("verify before the first commit failed: %v", err)
	}
	// new.go (2 lines) + .gitignore (1 line); secret.txt is ignored.
	if report.AddedNonBlankLines != 3 {
		t.Fatalf("expected 3 added lines before the first commit, got %d",
			report.AddedNonBlankLines)
	}
	if !report.HandoffOnly() {
		t.Fatalf("expected only the budget diagnostic, got %+v", report.Diagnostics)
	}
}

// Staged-but-uncommitted files in a repo that already has HEAD are counted by
// "git diff HEAD" exactly once; a file both staged and edited further must not
// be double-charged by the untracked merge.
func TestCollectDiffStagedFilesCountOnce(t *testing.T) {
	repo_dir := t.TempDir()
	runGit(t, repo_dir, "init")
	runGit(t, repo_dir, "config", "user.email", "test@example.com")
	runGit(t, repo_dir, "config", "user.name", "Test")
	base_file := filepath.Join(repo_dir, "base.txt")
	if err := os.WriteFile(base_file, []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo_dir, "add", "base.txt")
	runGit(t, repo_dir, "commit", "-m", "init")

	staged_file := filepath.Join(repo_dir, "staged.go")
	body := "package a\nconst one = 1\n"
	if err := os.WriteFile(staged_file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo_dir, "add", "staged.go")

	result, err := CollectDiff(context.Background(), DefaultOptions(repo_dir))
	if err != nil {
		t.Fatalf("CollectDiff failed: %v", err)
	}
	if result.AddedNonBlankLines != 2 {
		t.Fatalf("expected the staged file counted once, got %d", result.AddedNonBlankLines)
	}
	if _, ok := result.RangesByPath["staged.go"]; !ok {
		t.Fatalf("expected a range for staged.go, got %v", result.RangesByPath)
	}
}
