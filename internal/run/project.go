package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/blagawuga/mergecheck/internal/gitx"
	"github.com/blagawuga/mergecheck/internal/plan"
)

// project is what stays the same for every tree tested in one run.
type project struct {
	repo    string
	baseSHA string
	timeout time.Duration
	// cfg and fromBase hold the base branch's .mergecheck.toml. It wins over any
	// version on the branches, so a branch cannot change how it is judged.
	cfg      plan.Config
	fromBase bool
	// baseTest is the test command the base defines, empty if it has none. Only
	// then can a failure be attributed.
	baseTest plan.TestCommand
	// shas pins every branch, so that a branch that moves mid-run cannot make
	// one run disagree with another.
	shas map[string]string
	// pinned is set after the combined run, so that every later run uses the
	// same setup, copy list and test command as the run it is explaining.
	pinned bool
	test   plan.TestCommand
}

// combinationResult is the internal outcome of merging a set of branches and
// running the suite once.
type combinationResult struct {
	mergedCommit     string
	merged           []string
	cfg              plan.Config
	test             plan.TestCommand
	warnings         []string
	verdict          string // outcome of the last command that ran
	failedStep       string
	conflict         *gitx.Conflict
	conflictBranches []string
	output           string
	err              error
	durationMS       int64
}

// newProject resolves the refs and settings of a run before anything is created
// on disk. It records the repo, base, branches and warnings in rep.
func newProject(ctx context.Context, opts Options, rep *Report) (*project, error) {
	if len(opts.Branches) == 0 && !opts.Worktrees {
		return nil, errors.New("no branches given")
	}

	repo, err := gitx.TopLevel(ctx, ".")
	if err != nil {
		return nil, errors.New("not inside a git repository")
	}
	rep.Repo = repo

	// Resolve every ref BEFORE creating any worktree, so a typo cannot leave a
	// scratch checkout on disk. The commit is what gets merged: a name like HEAD
	// means something else inside the scratch tree.
	shas := map[string]string{}
	for _, b := range opts.Branches {
		sha, err := gitx.ResolveRef(ctx, repo, b)
		if err != nil {
			return nil, fmt.Errorf("branch %q does not exist", b)
		}
		shas[b] = sha
	}

	base := opts.Base
	if base == "" {
		base, err = gitx.DefaultBase(ctx, repo)
		if err != nil {
			return nil, err
		}
	}
	baseSHA, err := gitx.ResolveRef(ctx, repo, base)
	if err != nil {
		return nil, fmt.Errorf("base %q does not exist", base)
	}
	rep.Base = base

	trees, err := gitx.Worktrees(ctx, repo)
	if err != nil {
		return nil, err
	}
	if opts.Worktrees {
		rep.Branches, rep.Warnings = withWorktreeBranches(ctx, repo, base, baseSHA, opts.Branches, trees, shas)
	}
	for _, t := range trees {
		// With --worktrees every worktree is in scope, including one whose only
		// work is not committed yet.
		if (opts.Worktrees || slices.Contains(rep.Branches, t.Branch)) && gitx.Dirty(ctx, t.Path) {
			name := t.Branch
			if name == "" {
				name = "a detached worktree"
			}
			rep.Warnings = append(rep.Warnings, fmt.Sprintf(
				"%s has uncommitted changes in %s; they are not tested", name, t.Path))
		}
	}
	if len(rep.Branches) == 0 {
		return nil, errors.New("no worktree has a branch with commits that are not on " + base)
	}

	pr := &project{repo: repo, baseSHA: baseSHA, timeout: opts.Timeout, shas: shas}
	if text, ok := gitx.ShowFile(ctx, repo, baseSHA, plan.ConfigFile); ok {
		pr.fromBase = true
		if pr.cfg, err = plan.ParseConfig(text); err != nil {
			return nil, fmt.Errorf("%s on %s: %w", plan.ConfigFile, base, err)
		}
	}
	if pr.cfg.Test != "" {
		pr.baseTest = plan.TestCommand{Command: pr.cfg.Test, Source: plan.ConfigFile}
	} else {
		pr.baseTest, _ = plan.DetectRunnable(func(name string) (string, bool) {
			return gitx.ShowFile(ctx, repo, baseSHA, name)
		})
	}
	return pr, nil
}

// withWorktreeBranches appends the branch of every worktree that has something
// the base does not, and says which work it had to leave out.
func withWorktreeBranches(ctx context.Context, repo, base, baseSHA string, branches []string, trees []gitx.Worktree, shas map[string]string) (out, skipped []string) {
	out = slices.Clone(branches)
	for _, t := range trees {
		if slices.Contains(out, t.Branch) || t.Head == "" || gitx.IsAncestor(ctx, repo, t.Head, baseSHA) {
			continue
		}
		switch {
		case t.Branch == "":
			skipped = append(skipped, fmt.Sprintf("%s has commits on a detached HEAD; they are not tested", t.Path))
		case t.Branch == base || "origin/"+t.Branch == base:
			skipped = append(skipped, fmt.Sprintf("%s has commits that are not on %s; they are not tested", t.Branch, base))
		default:
			out = append(out, t.Branch)
			shas[t.Branch] = t.Head
		}
	}
	return out, skipped
}

// measure runs one tree and summarises it.
func (pr *project) measure(ctx context.Context, branches []string) RunResult {
	start := time.Now()
	res := pr.run(ctx, branches, false)
	return result(branches, res, time.Since(start).Milliseconds())
}

func result(branches []string, res combinationResult, ms int64) RunResult {
	r := RunResult{Branches: append([]string{}, branches...), DurationMS: ms}
	switch {
	case res.err != nil:
		r.Verdict = VerdictError
		r.OutputTail = res.err.Error()
		return r
	case res.conflict != nil:
		r.Verdict = VerdictConflict
		return r
	}
	r.Verdict = res.verdict
	if r.Verdict == VerdictPass || r.Verdict == VerdictInterrupted {
		return r
	}
	if r.Verdict == VerdictFail {
		r.Failures = plan.ExtractFailures(res.output)
	}
	r.FailedStep = res.failedStep
	r.OutputTail = plan.Tail(res.output, tailLines, tailBytes)
	return r
}

// run merges branches into a fresh throwaway worktree at the base and (unless
// dryRun) sets it up and runs the test command once. The worktree is removed
// before it returns, whatever happened.
func (pr *project) run(ctx context.Context, branches []string, dryRun bool) combinationResult {
	var res combinationResult
	res.cfg = pr.cfg

	parent, err := os.MkdirTemp("", "mergecheck-")
	if err != nil {
		res.err = fmt.Errorf("create scratch dir: %w", err)
		return res
	}
	wt := filepath.Join(parent, "wt")
	defer func() {
		// Always clean up, even if ctx was cancelled: use a fresh context so the
		// removal itself is not aborted.
		_ = gitx.WorktreeRemove(context.Background(), pr.repo, wt)
		_ = os.RemoveAll(parent)
	}()

	if err := gitx.WorktreeAdd(ctx, pr.repo, wt, pr.baseSHA); err != nil {
		res.err = fmt.Errorf("create worktree: %w", err)
		return res
	}

	for _, b := range branches {
		if err := gitx.MergeInto(ctx, wt, pr.shas[b]); err != nil {
			var c *gitx.Conflict
			if errors.As(err, &c) {
				res.conflict = c
				res.conflictBranches = append(append([]string{}, res.merged...), b)
				return res
			}
			res.err = fmt.Errorf("merge %q: %w", b, err)
			return res
		}
		if gitx.MergePending(ctx, wt) {
			if err := gitx.CommitMerge(ctx, wt, "mergecheck: merge "+b); err != nil {
				res.err = fmt.Errorf("commit merge of %q: %w", b, err)
				return res
			}
		}
		res.merged = append(res.merged, b)
	}

	if sha, err := gitx.Head(ctx, wt); err == nil {
		res.mergedCommit = sha
	}

	if dryRun {
		return res
	}

	if err := pr.configure(ctx, wt, &res); err != nil {
		res.err = err
		return res
	}

	missing, err := copyUntracked(ctx, pr.repo, wt, res.cfg.Copy)
	if err != nil {
		res.err = fmt.Errorf("copy into scratch tree: %w", err)
		return res
	}
	for _, m := range missing {
		res.warnings = append(res.warnings, fmt.Sprintf("copy: %s is not in your checkout", m))
	}

	for _, step := range []struct{ name, command string }{
		{"setup", res.cfg.Setup},
		{"test", res.test.Command},
	} {
		if step.command == "" {
			continue
		}
		res.output, res.verdict = runCommand(ctx, wt, step.command, pr.timeout)
		if res.verdict != VerdictPass {
			res.failedStep = step.name
			break
		}
	}
	return res
}

// configure decides the config and test command for the tree in wt, and warns
// when the branches have a say in either.
func (pr *project) configure(ctx context.Context, wt string, res *combinationResult) error {
	if pr.pinned {
		res.test = pr.test
		return nil
	}
	merged, mergedErr := os.ReadFile(filepath.Join(wt, plan.ConfigFile))
	baseText, _ := gitx.ShowFile(ctx, pr.repo, pr.baseSHA, plan.ConfigFile)
	switch {
	case pr.fromBase:
		if mergedErr != nil || normal(string(merged)) != normal(baseText) {
			res.warnings = append(res.warnings, "the branches change "+plan.ConfigFile+"; the base version is used")
		}
	case mergedErr != nil:
	case pr.baseTest.Command != "":
		res.warnings = append(res.warnings, plan.ConfigFile+" is not on the base, so it is ignored; commit it there to use it")
	default:
		cfg, err := plan.ParseConfig(string(merged))
		if err != nil {
			return fmt.Errorf("%s: %w", plan.ConfigFile, err)
		}
		res.cfg = cfg
		res.warnings = append(res.warnings, plan.ConfigFile+" comes from the branches, not the base")
	}

	switch {
	case pr.baseTest.Command != "":
		res.test = pr.baseTest
	case res.cfg.Test != "":
		res.test = plan.TestCommand{Command: res.cfg.Test, Source: plan.ConfigFile}
	default:
		tc, ok := plan.DetectTestFile(wt)
		if !ok {
			return errors.New("no test command found: add .mergecheck.toml with `test = \"…\"`, or a package.json / go.mod / Makefile / Cargo.toml")
		}
		res.test = tc
	}
	if pr.baseTest.Command == "" {
		res.warnings = append(res.warnings, "the base has no test command, so this one is defined by the branches")
		return nil
	}

	// The command is the base's, but these files say what it actually runs.
	if src := res.test.Source; src == "package.json" || src == "Makefile" {
		before, _ := gitx.ShowFile(ctx, pr.repo, pr.baseSHA, src)
		after, _ := os.ReadFile(filepath.Join(wt, src))
		switch {
		case src == "package.json" && plan.NpmTestScript(before) != plan.NpmTestScript(string(after)):
			res.warnings = append(res.warnings, "the branches change the test script in package.json")
		case src == "Makefile" && normal(before) != normal(string(after)):
			res.warnings = append(res.warnings, "the branches change the Makefile that defines the tests")
		}
	}
	return nil
}

// normal hides line-ending differences from a Windows checkout.
func normal(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// hint points at the usual reason a sound branch fails in a scratch tree.
func (pr *project) hint(comb combinationResult) string {
	if comb.cfg.Setup != "" || len(comb.cfg.Copy) > 0 {
		return ""
	}
	var found []string
	for _, name := range []string{"node_modules", ".venv", "venv", "vendor", ".env"} {
		if _, err := os.Lstat(filepath.Join(pr.repo, name)); err != nil {
			continue
		}
		if _, ok := gitx.ShowFile(context.Background(), pr.repo, pr.baseSHA, name); !ok {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return ""
	}
	return fmt.Sprintf("your checkout has %s, which the scratch tree does not. If the tests need it, add setup (to install) or copy (for plain files) to %s on the base branch",
		strings.Join(found, ", "), plan.ConfigFile)
}
