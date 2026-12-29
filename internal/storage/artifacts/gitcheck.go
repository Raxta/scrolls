package artifacts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"scrolls/internal/domain"
)

const defaultGitTimeout = 10 * time.Second

// GitChecker checks whether a file inside a workspace is tracked by Git.
type GitChecker interface {
	// IsTracked reports whether relPath (relative to workspaceRoot) is tracked by Git.
	// If workspaceRoot is not inside a Git work tree, IsTracked returns (false, nil).
	IsTracked(ctx context.Context, workspaceRoot, relPath string) (bool, error)
}

// ExecGitChecker implements GitChecker by invoking the system `git` binary in read-only mode.
type ExecGitChecker struct {
	GitBin  string
	Timeout time.Duration
}

// NewExecGitChecker returns an ExecGitChecker using `git` from PATH.
func NewExecGitChecker() *ExecGitChecker {
	return &ExecGitChecker{
		GitBin:  "git",
		Timeout: defaultGitTimeout,
	}
}

// IsTracked checks both the workspace and any nested repositories. The
// workspace index alone cannot identify files tracked inside a submodule.
func (g *ExecGitChecker) IsTracked(ctx context.Context, workspaceRoot, relPath string) (bool, error) {
	if strings.TrimSpace(workspaceRoot) == "" {
		return false, domain.NewValidationError("workspace_root", "empty", "workspace_root must not be empty")
	}
	if strings.TrimSpace(relPath) == "" {
		return false, domain.NewValidationError("path", "empty", "relative path must not be empty")
	}

	gitBin := g.GitBin
	if gitBin == "" {
		gitBin = "git"
	}
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = defaultGitTimeout
	}

	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	relPath = filepath.Clean(relPath)
	if !filepath.IsLocal(relPath) {
		return false, domain.NewValidationError("path", "outside_workspace", "expected a relative workspace path")
	}
	dir := workspaceRoot
	rest := relPath
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); dir == workspaceRoot || err == nil {
			tracked, err := g.trackedIn(runCtx, gitBin, dir, filepath.ToSlash(rest))
			if err != nil || tracked {
				return tracked, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		part, tail, found := strings.Cut(rest, string(filepath.Separator))
		if !found {
			return false, nil
		}
		dir, rest = filepath.Join(dir, part), tail
	}
}

func (g *ExecGitChecker) trackedIn(ctx context.Context, gitBin, dir, gitRel string) (bool, error) {
	inRepo, err := g.isInsideWorkTree(ctx, gitBin, dir)
	if err != nil {
		return false, err
	}
	if !inRepo {
		return false, nil
	}

	cmd := exec.CommandContext(ctx, gitBin, "-C", dir, "--literal-pathspecs", "ls-files", "--error-unmatch", "--", gitRel)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	err = cmd.Run()
	if err == nil {
		// Exit code 0: file is tracked by Git (committed or staged).
		return true, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		// Exit code 1: pathspec did not match any tracked file -> untracked.
		return false, nil
	}

	return false, fmt.Errorf("git ls-files failed for %q: %w (%s)", gitRel, err, strings.TrimSpace(stderr.String()))
}

func (g *ExecGitChecker) isInsideWorkTree(ctx context.Context, gitBin, workspaceRoot string) (bool, error) {
	cmd := exec.CommandContext(ctx, gitBin, "-C", workspaceRoot, "rev-parse", "--is-inside-work-tree")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return strings.EqualFold(strings.TrimSpace(stdout.String()), "true"), nil
	}

	if errors.Is(err, exec.ErrNotFound) {
		// If .git exists in workspaceRoot or any parent, fail closed because we cannot verify tracking.
		if hasGitMarker(workspaceRoot) {
			return false, fmt.Errorf("git binary %q not found while workspace appears to be a git repository: %w", gitBin, err)
		}
		return false, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 128 {
		// Exit code 128 ("not a git repository") means workspaceRoot is not in a Git repo.
		msg := strings.ToLower(stderr.String())
		if strings.Contains(msg, "not a git repository") {
			return false, nil
		}
	}

	return false, fmt.Errorf("git rev-parse failed in %q: %w (%s)", workspaceRoot, err, strings.TrimSpace(stderr.String()))
}

func hasGitMarker(startDir string) bool {
	cur := filepath.Clean(startDir)
	for {
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}
