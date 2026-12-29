// Package gitread inspects immutable objects in the configured local workspace.
package gitread

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"scrolls/internal/domain"
)

type Commit struct {
	CommittedAt time.Time `json:"committed_at"`
	Subject     string    `json:"subject"`
	Paths       []string  `json:"paths"`
	DiffCommand string    `json:"diff_command"`
}

type repository struct {
	dir string
	id  string
}

func (r repository) unavailable(reason, message string) error {
	return domain.NewPreconditionFailedError(reason, map[string]any{"commit_id": r.id}, message)
}

// An explicit Git directory prevents discovery of a parent repository.
// Block transport protocols even on Git versions that predate GIT_NO_LAZY_FETCH.
const options = "--no-pager --no-replace-objects --no-optional-locks --git-dir=.git --work-tree=. -c core.fsmonitor=false -c protocol.allow=never"

func (r repository) run(ctx context.Context, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append(strings.Fields(options), args...)...)
	cmd.Dir = r.dir
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_GRAFT_FILE="+os.DevNull)
	cmd.Stdin = strings.NewReader(input)
	var out gitOutput
	cmd.Stdout = &out
	err := cmd.Run()
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "", r.unavailable("git_unavailable", "Git executable is unavailable")
	case ctx.Err() != nil:
		return "", r.unavailable("git_timeout", "local Git inspection timed out or was canceled")
	case out.exceeded:
		return "", r.unavailable("git_output_limit", "Git output exceeds 8 MiB")
	case err != nil:
		return "", r.unavailable("git_read_failed", "Git cannot read the workspace repository or required local objects")
	}
	return out.buf.String(), nil
}

type gitOutput struct {
	buf      bytes.Buffer
	exceeded bool
}

func (o *gitOutput) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > 8<<20 {
		o.exceeded = true
		return 0, errors.New("Git output too large")
	}
	return o.buf.Write(p)
}

// Check uses the actual object type and full name, without peeling tags or
// accepting an abbreviated SHA-256 that happens to be 40 digits long.
func Check(ctx context.Context, root, id string) error {
	if err := domain.ValidateCommitID(id); err != nil {
		return err
	}
	r := repository{dir: root, id: id}
	if !filepath.IsAbs(root) || strings.HasPrefix(filepath.ToSlash(root), "//") {
		return r.unavailable("workspace_unavailable", "workspace_root must be an absolute local directory")
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return r.unavailable("workspace_unavailable", "workspace_root directory is unavailable")
	}
	if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
		return r.unavailable("repository_unavailable", "workspace_root has no accessible .git directory or file")
	}
	out, err := r.run(ctx, id+"\n", "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != id+" commit" {
		return r.unavailable("commit_unavailable", "expected the full ID of an existing local commit object")
	}
	return nil
}

// CheckCoverage verifies explicit links against the tested revision, even if
// HEAD has moved. A commit reachable from tested is excluded by ^tested.
func CheckCoverage(ctx context.Context, root, tested string, covered []string) error {
	if err := Check(ctx, root, tested); err != nil {
		return err
	}
	for _, id := range covered {
		if id == tested {
			continue
		}
		if err := Check(ctx, root, id); err != nil {
			return err
		}
		r := repository{dir: root, id: id}
		out, err := r.run(ctx, "", "rev-list", "--max-count=1", id, "^"+tested, "--")
		if err != nil {
			return err
		}
		if out != "" {
			return r.unavailable("not_in_tested_commit", "the tested revision does not contain this ticket commit")
		}
	}
	return nil
}

// Inspect compares a merge with its first parent and a root with the empty tree.
func Inspect(ctx context.Context, root, id string) (*Commit, error) {
	if err := Check(ctx, root, id); err != nil {
		return nil, err
	}
	r := repository{dir: root, id: id}
	out, err := r.run(ctx, "", "log", "--no-walk", "--no-notes", "--no-decorate", "--no-show-signature",
		"--no-color", "--encoding=UTF-8", "--format=format:%H%x00%cI%x00%s%x00%P", id, "--")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(out, "\x00")
	if len(fields) != 4 || fields[0] != id {
		return nil, r.unavailable("commit_unavailable", "Git did not return the requested commit")
	}
	if !utf8.ValidString(fields[2]) {
		return nil, r.unavailable("invalid_subject", "Git commit subject cannot be represented as UTF-8")
	}
	when, err := time.Parse(time.RFC3339, fields[1])
	if err != nil {
		return nil, r.unavailable("invalid_commit_date", "Git returned an invalid committer date")
	}
	c := &Commit{CommittedAt: when, Subject: fields[2], Paths: []string{}}
	args := []string{"-r", "--no-commit-id", "--no-renames", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--submodule=short"}
	parent, _, _ := strings.Cut(fields[3], " ")
	if parent == "" {
		// Git hides parents at a shallow boundary. Reporting every file
		// there as an addition would misattribute other commits to this one.
		raw, err := r.run(ctx, "", "cat-file", "commit", id)
		if err != nil {
			return c, err
		}
		_, rest, _ := strings.Cut(raw, "\n")
		if strings.HasPrefix(rest, "parent ") {
			return c, r.unavailable("parent_unavailable", "shallow history hides the commit parent")
		}
		args = append(args, "--root")
	} else {
		if domain.ValidateCommitID(parent) != nil || len(parent) != len(id) {
			return c, r.unavailable("invalid_parent", "Git returned an invalid parent ID")
		}
		args = append(args, parent)
	}
	args = append(args, id, "--")
	names, err := r.run(ctx, "", append([]string{"diff-tree", "-z", "--name-only"}, args...)...)
	if err != nil {
		return c, err
	}
	if !utf8.ValidString(names) {
		return c, r.unavailable("invalid_paths", "Git paths cannot be represented as UTF-8")
	}
	if names != "" {
		c.Paths = strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	}
	c.DiffCommand = "git --no-lazy-fetch " + options + " diff-tree -p " + strings.Join(args, " ")
	return c, nil
}
