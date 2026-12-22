// Package gitx wraps the git binary for exactly the operations mergecheck
// needs: resolving refs, detecting the default branch, and driving a throwaway
// worktree. It never pushes, never rewrites history, and never changes the
// calling checkout's HEAD or index.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// ErrNotARepo is returned when a directory is not inside a git work tree.
var ErrNotARepo = errors.New("not inside a git work tree")

// Error carries git's stderr alongside the process error so callers can show
// the real reason a command failed.
type Error struct {
	Args   []string
	Output string
	Err    error
}

func (e *Error) Error() string {
	if e.Output != "" {
		return fmt.Sprintf("git %s: %v: %s", strings.Join(e.Args, " "), e.Err, e.Output)
	}
	return fmt.Sprintf("git %s: %v", strings.Join(e.Args, " "), e.Err)
}

// Unwrap exposes the underlying *exec.ExitError.
func (e *Error) Unwrap() error { return e.Err }

func execGit(ctx context.Context, dir string, args ...string) (stdout, stderr string, err error) {
	full := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	var o, e bytes.Buffer
	cmd.Stdout = &o
	cmd.Stderr = &e
	err = cmd.Run()
	return o.String(), e.String(), err
}

// Run executes git and returns its combined output. On a non-zero exit the
// error is an *Error carrying stderr.
func Run(ctx context.Context, dir string, args ...string) (string, error) {
	o, e, err := execGit(ctx, dir, args...)
	if err != nil {
		return o + e, &Error{Args: args, Output: strings.TrimSpace(e), Err: err}
	}
	return o, nil
}

// Output executes git and returns stdout only. On a non-zero exit the error is
// an *Error carrying stderr.
func Output(ctx context.Context, dir string, args ...string) (string, error) {
	o, e, err := execGit(ctx, dir, args...)
	if err != nil {
		return o, &Error{Args: args, Output: strings.TrimSpace(e), Err: err}
	}
	return o, nil
}

// TopLevel returns the absolute path of the work tree that contains dir.
func TopLevel(ctx context.Context, dir string) (string, error) {
	out, err := Output(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", ErrNotARepo
	}
	if s := strings.TrimSpace(out); s != "" {
		return s, nil
	}
	return "", ErrNotARepo
}

// ResolveRef resolves ref to a commit SHA. A bare name is matched against
// branches, tags and remote-tracking refs, exactly as git would. An error means
// the ref does not exist.
func ResolveRef(ctx context.Context, repo, ref string) (string, error) {
	out, err := Output(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("ref %q does not exist", ref)
	}
	sha := strings.TrimSpace(out)
	if sha == "" {
		return "", fmt.Errorf("ref %q does not exist", ref)
	}
	return sha, nil
}

// RefExists reports whether ref resolves to a commit.
func RefExists(ctx context.Context, repo, ref string) bool {
	_, err := ResolveRef(ctx, repo, ref)
	return err == nil
}

// DefaultBase returns the repo's default branch name. It prefers the remote's
// HEAD (origin/HEAD), then a local main, then master, then whatever HEAD is on.
func DefaultBase(ctx context.Context, repo string) (string, error) {
	if out, err := Output(ctx, repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if s := strings.TrimSpace(out); s != "" {
			return s, nil
		}
	}
	for _, cand := range []string{"main", "master"} {
		if RefExists(ctx, repo, cand) {
			return cand, nil
		}
	}
	if out, err := Output(ctx, repo, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		if s := strings.TrimSpace(out); s != "" {
			return s, nil
		}
	}
	return "", errors.New("cannot determine the default branch; pass --base")
}

// Head returns the commit SHA that repo's HEAD points at.
func Head(ctx context.Context, repo string) (string, error) {
	out, err := Output(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// Porcelain returns `git status --porcelain` verbatim, trailing newline
// included, so callers can compare it byte-for-byte before and after a run.
func Porcelain(ctx context.Context, repo string) (string, error) {
	return Output(ctx, repo, "status", "--porcelain")
}

// WorktreeAdd creates a detached worktree of repo at dir, checked out at ref.
func WorktreeAdd(ctx context.Context, repo, dir, ref string) error {
	_, err := Run(ctx, repo, "worktree", "add", "--detach", "--force", dir, ref)
	return err
}

// WorktreeRemove deletes a scratch worktree and its registration, including one
// that git left locked and half made because "worktree add" was killed. It is
// safe to call on a path that was never registered.
func WorktreeRemove(ctx context.Context, repo, dir string) error {
	_, err := Run(ctx, repo, "worktree", "remove", "--force", "--force", dir)
	if err != nil {
		_, _ = Run(ctx, repo, "worktree", "unlock", dir)
		_ = os.RemoveAll(dir)
	}
	_, _ = Run(ctx, repo, "worktree", "prune")
	return err
}

// WorktreeList returns the absolute paths of every worktree git knows about,
// including the main one.
func WorktreeList(ctx context.Context, repo string) ([]string, error) {
	out, err := Output(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, strings.TrimSpace(s))
		}
	}
	return paths, nil
}

// Conflict describes a merge that stopped with conflicts.
type Conflict struct {
	Branch string
	Files  []string
	Output string
}

func (c *Conflict) Error() string {
	if len(c.Files) > 0 {
		return fmt.Sprintf("merge conflict on %q: %s", c.Branch, strings.Join(c.Files, ", "))
	}
	return fmt.Sprintf("merge conflict on %q", c.Branch)
}

// MergeInto runs `git merge --no-ff --no-commit branch` in the worktree at dir.
// It returns nil when the merge staged cleanly (the caller commits it), or a
// *Conflict when the merge stopped on conflicts.
func MergeInto(ctx context.Context, dir, branch string) error {
	out, err := Run(ctx, dir, "merge", "--no-ff", "--no-commit", branch)
	if err == nil {
		return nil
	}
	return &Conflict{Branch: branch, Files: UnmergedFiles(ctx, dir), Output: out}
}

// UnmergedFiles lists the paths git left in an unmerged state.
func UnmergedFiles(ctx context.Context, dir string) []string {
	out, err := Output(ctx, dir, "diff", "--name-only", "--diff-filter=U")
	if err != nil {
		return nil
	}
	var files []string
	for _, l := range strings.Split(out, "\n") {
		if s := strings.TrimSpace(l); s != "" {
			files = append(files, s)
		}
	}
	return files
}

// MergePending reports whether a merge is in progress (MERGE_HEAD exists). The
// path is resolved through git because in a linked worktree .git is a file.
func MergePending(ctx context.Context, dir string) bool {
	out, err := Output(ctx, dir, "rev-parse", "--git-path", "MERGE_HEAD")
	if err != nil {
		return false
	}
	p := strings.TrimSpace(out)
	if p == "" {
		return false
	}
	_, statErr := os.Stat(p)
	return statErr == nil
}

// mergeIdentity is stamped on mergecheck's own merge commits so the tool works
// in a scratch repo that has no user.name/user.email configured. It only ever
// applies to commits mergecheck creates in its throwaway worktree.
var mergeIdentity = []string{
	"-c", "user.name=mergecheck",
	"-c", "user.email=mergecheck@localhost",
}

// CommitMerge concludes a pending merge with a merge commit.
func CommitMerge(ctx context.Context, dir, message string) error {
	args := append(append([]string{}, mergeIdentity...),
		"commit", "--no-verify", "--no-edit", "-m", message)
	_, err := Run(ctx, dir, args...)
	return err
}

// ShowFile returns the content of path as committed at rev. ok is false when the
// file does not exist there.
func ShowFile(ctx context.Context, repo, rev, path string) (content string, ok bool) {
	out, err := Output(ctx, repo, "show", rev+":"+path)
	if err != nil {
		return "", false
	}
	return out, true
}

// IsAncestor reports whether commit a is already contained in commit b.
func IsAncestor(ctx context.Context, repo, a, b string) bool {
	_, err := Output(ctx, repo, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// Worktree is one checkout of the repository.
type Worktree struct {
	Path   string
	Head   string
	Branch string // empty when HEAD is detached
}

// Worktrees lists every checkout git knows about, including the main one.
func Worktrees(ctx context.Context, repo string) ([]Worktree, error) {
	out, err := Output(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []Worktree
	for _, line := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(line, "worktree "); ok {
			list = append(list, Worktree{Path: strings.TrimSpace(s)})
		} else if s, ok := strings.CutPrefix(line, "HEAD "); ok && len(list) > 0 {
			list[len(list)-1].Head = strings.TrimSpace(s)
		} else if s, ok := strings.CutPrefix(line, "branch refs/heads/"); ok && len(list) > 0 {
			list[len(list)-1].Branch = strings.TrimSpace(s)
		}
	}
	return list, nil
}

// Dirty reports whether the checkout at dir has uncommitted or untracked files.
// It does not take the index lock, so it cannot disturb a running agent.
func Dirty(ctx context.Context, dir string) bool {
	out, err := Output(ctx, dir, "--no-optional-locks", "status", "--porcelain")
	return err == nil && strings.TrimSpace(out) != ""
}
