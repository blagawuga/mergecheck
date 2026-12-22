// Package run orchestrates a mergecheck run: create a throwaway worktree at the
// base commit, merge each branch into it, run the repo's test command there, and
// attribute a failure to the branch pair responsible.
//
// The two invariants this package exists to keep:
//
//   - the calling checkout is never modified — its HEAD and `git status
//     --porcelain` are byte-identical before and after, on every exit path;
//   - no worktree is ever left behind — normal, error, timeout or SIGINT.
package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/blagawuga/mergecheck/internal/gitx"
	"github.com/blagawuga/mergecheck/internal/plan"
)

// Exit codes.
const (
	ExitPass      = 0
	ExitFail      = 1
	ExitUsage     = 2
	ExitInterrupt = 130
)

// Verdict values.
const (
	VerdictPass        = "pass"
	VerdictFail        = "fail"
	VerdictConflict    = "conflict"
	VerdictTimeout     = "timeout"
	VerdictInterrupted = "interrupted"
	VerdictError       = "error"
)

// Options configures a run.
type Options struct {
	Branches    []string
	Base        string        // empty = auto-detect the default branch
	Timeout     time.Duration // 0 = no timeout
	DryRun      bool
	Worktrees   bool // add the branch of every worktree to Branches
	JSON        bool
	Color       bool
	Version     string
	Interrupted func() bool // reports whether SIGINT was received
	Out         io.Writer
	Err         io.Writer
}

// RunResult is the outcome of testing one tree: the base, one branch, or a pair.
type RunResult struct {
	Branches   []string `json:"branches"`
	Verdict    string   `json:"verdict"`
	FailedStep string   `json:"failed_step,omitempty"` // "setup" or "test"
	Failures   []string `json:"failures,omitempty"`
	OutputTail string   `json:"output_tail,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

// Report is the full machine-readable result of a run.
type Report struct {
	Tool         string      `json:"tool"`
	Version      string      `json:"version"`
	Repo         string      `json:"repo"`
	Base         string      `json:"base"`
	Branches     []string    `json:"branches"`
	Verdict      string      `json:"verdict"`
	TestCommand  string      `json:"test_command,omitempty"`
	TestSource   string      `json:"test_source,omitempty"`
	SetupCommand string      `json:"setup_command,omitempty"`
	MergedCommit string      `json:"merged_commit,omitempty"`
	DurationMS   int64       `json:"duration_ms"`
	FailedStep   string      `json:"failed_step,omitempty"`
	Failures     []string    `json:"failures,omitempty"`
	OutputTail   string      `json:"output_tail,omitempty"`
	BaseRun      *RunResult  `json:"base_run,omitempty"`
	Singles      []RunResult `json:"singles,omitempty"`
	Pairs        []RunResult `json:"pairs,omitempty"`
	Warnings     []string    `json:"warnings,omitempty"`
	Hint         string      `json:"hint,omitempty"`
	Message      string      `json:"message,omitempty"`
}

// How much test output a report carries.
const (
	tailLines = 40
	tailBytes = 8 << 10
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
	passed           bool
	failedStep       string
	timedOut         bool
	interrupted      bool
	conflict         *gitx.Conflict
	conflictBranches []string
	output           string
	err              error
	durationMS       int64
}

// Run executes a mergecheck run and returns the process exit code.
func Run(ctx context.Context, opts Options) int {
	start := time.Now()
	rep := &Report{Tool: "mergecheck", Version: opts.Version, Branches: opts.Branches}
	fail := func(msg string) int {
		rep.Verdict = VerdictError
		rep.Message = msg
		return finish(opts, rep, start, ExitUsage)
	}

	if len(opts.Branches) == 0 && !opts.Worktrees {
		return fail("no branches given")
	}

	repo, err := gitx.TopLevel(ctx, ".")
	if err != nil {
		return fail("not inside a git repository")
	}
	rep.Repo = repo

	// Resolve every ref BEFORE creating any worktree, so a typo cannot leave a
	// scratch checkout on disk. The commit is what gets merged: a name like HEAD
	// means something else inside the scratch tree.
	shas := map[string]string{}
	for _, b := range opts.Branches {
		sha, err := gitx.ResolveRef(ctx, repo, b)
		if err != nil {
			return fail(fmt.Sprintf("branch %q does not exist", b))
		}
		shas[b] = sha
	}

	base := opts.Base
	if base == "" {
		base, err = gitx.DefaultBase(ctx, repo)
		if err != nil {
			return fail(err.Error())
		}
	}
	baseSHA, err := gitx.ResolveRef(ctx, repo, base)
	if err != nil {
		return fail(fmt.Sprintf("base %q does not exist", base))
	}
	rep.Base = base

	trees, err := gitx.Worktrees(ctx, repo)
	if err != nil {
		return fail(err.Error())
	}
	if opts.Worktrees {
		var skipped []string
		opts.Branches, skipped = withWorktreeBranches(ctx, repo, base, baseSHA, opts.Branches, trees, shas)
		rep.Branches = opts.Branches
		rep.Warnings = append(rep.Warnings, skipped...)
	}
	for _, t := range trees {
		// With --worktrees every worktree is in scope, including one whose only
		// work is not committed yet.
		if (opts.Worktrees || slices.Contains(opts.Branches, t.Branch)) && gitx.Dirty(ctx, t.Path) {
			name := t.Branch
			if name == "" {
				name = "a detached worktree"
			}
			rep.Warnings = append(rep.Warnings, fmt.Sprintf(
				"%s has uncommitted changes in %s; they are not tested", name, t.Path))
		}
	}
	if len(opts.Branches) == 0 {
		return fail("no worktree has a branch with commits that are not on " + base)
	}

	pr := &project{repo: repo, baseSHA: baseSHA, timeout: opts.Timeout, shas: shas}
	if text, ok := gitx.ShowFile(ctx, repo, baseSHA, plan.ConfigFile); ok {
		pr.fromBase = true
		if pr.cfg, err = plan.ParseConfig(text); err != nil {
			return fail(plan.ConfigFile + " on " + base + ": " + err.Error())
		}
	}
	if pr.cfg.Test != "" {
		pr.baseTest = plan.TestCommand{Command: pr.cfg.Test, Source: plan.ConfigFile}
	} else {
		pr.baseTest, _ = plan.DetectRunnable(func(name string) (string, bool) {
			return gitx.ShowFile(ctx, repo, baseSHA, name)
		})
	}

	// The combined run: merge everything, run the suite once.
	combStart := time.Now()
	comb := pr.run(ctx, opts.Branches, opts.DryRun)
	comb.durationMS = time.Since(combStart).Milliseconds()
	rep.MergedCommit = comb.mergedCommit
	rep.TestCommand = comb.test.Command
	rep.TestSource = comb.test.Source
	rep.SetupCommand = comb.cfg.Setup
	rep.Warnings = append(rep.Warnings, comb.warnings...)

	switch {
	case comb.interrupted || (opts.Interrupted != nil && opts.Interrupted()):
		rep.Verdict = VerdictInterrupted
		rep.Message = "interrupted"
		return finish(opts, rep, start, ExitInterrupt)
	case comb.err != nil:
		return fail(comb.err.Error())
	case comb.conflict != nil:
		rep.Verdict = VerdictConflict
		names := make([]string, 0, len(comb.conflictBranches))
		for _, b := range comb.conflictBranches {
			names = append(names, fmt.Sprintf("%q", b))
		}
		rep.Message = fmt.Sprintf("merge conflict merging %s: %s",
			strings.Join(names, " + "), strings.Join(comb.conflict.Files, ", "))
		return finish(opts, rep, start, ExitUsage)
	case comb.timedOut:
		rep.Verdict = VerdictTimeout
		rep.FailedStep = comb.failedStep
		rep.OutputTail = plan.Tail(comb.output, tailLines, tailBytes)
		rep.Message = fmt.Sprintf("%s timed out after %s", comb.failedStep, opts.Timeout)
		return finish(opts, rep, start, ExitFail)
	case opts.DryRun:
		rep.Verdict = VerdictPass
		rep.Message = "dry run: branches merged cleanly, tests not run"
		return finish(opts, rep, start, ExitPass)
	case comb.passed:
		rep.Verdict = VerdictPass
		rep.Message = "combined suite passed"
		return finish(opts, rep, start, ExitPass)
	}

	rep.Verdict = VerdictFail
	rep.FailedStep = comb.failedStep
	rep.OutputTail = plan.Tail(comb.output, tailLines, tailBytes)
	rep.Failures = plan.ExtractFailures(comb.output)
	rep.Hint = pr.hint(comb)
	pr.pinned, pr.cfg, pr.test = true, comb.cfg, comb.test
	rep.Message = attribute(ctx, pr, opts.Branches, comb, rep)
	if ctx.Err() != nil {
		rep.Verdict = VerdictInterrupted
		rep.Message = "interrupted"
		return finish(opts, rep, start, ExitInterrupt)
	}
	return finish(opts, rep, start, ExitFail)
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

// attribute works out who is responsible for a failed combination. It tests the
// base first, then each branch alone, and only then pairs of branches that pass
// on their own. It fills in rep and returns the headline.
//
// It blames nobody unless the base itself defines the test command: a command
// that only the branches define cannot be expected to run without them.
func attribute(ctx context.Context, pr *project, branches []string, comb combinationResult, rep *Report) string {
	if pr.baseTest.Command == "" {
		return "the test command exists only on the branches, so no branch is blamed; add it to " + rep.Base
	}
	b := pr.measure(ctx, nil)
	rep.BaseRun = &b
	if ctx.Err() != nil {
		return ""
	}
	switch b.Verdict {
	case VerdictPass:
	case VerdictFail:
		return fmt.Sprintf("%s already fails without these branches, so none of them is blamed", rep.Base)
	case VerdictTimeout:
		return fmt.Sprintf("%s times out without these branches, so none of them is blamed", rep.Base)
	default:
		return fmt.Sprintf("%s could not be tested, so no branch is blamed", rep.Base)
	}

	if len(branches) == 1 {
		return branches[0] + " fails on its own"
	}

	var good, notes []string
	var bad []string
	for _, name := range branches {
		r := pr.measure(ctx, []string{name})
		rep.Singles = append(rep.Singles, r)
		if ctx.Err() != nil {
			return ""
		}
		switch r.Verdict {
		case VerdictPass:
			good = append(good, name)
		case VerdictFail:
			bad = append(bad, name)
		case VerdictTimeout:
			notes = append(notes, name+" timed out on its own")
		case VerdictConflict:
			notes = append(notes, name+" conflicts with "+rep.Base+" on its own")
		default:
			notes = append(notes, name+" could not be tested on its own")
		}
	}

	brokenPair := false
	for _, p := range plan.Pairs(len(good)) {
		pair := []string{good[p[0]], good[p[1]]}
		var r RunResult
		if len(branches) == 2 {
			// The combined run already tested exactly this pair.
			r = result(pair, comb, comb.durationMS)
		} else {
			r = pr.measure(ctx, pair)
		}
		rep.Pairs = append(rep.Pairs, r)
		if ctx.Err() != nil {
			return ""
		}
		brokenPair = brokenPair || r.Verdict == VerdictFail
	}

	switch {
	case len(bad) == 1:
		notes = append([]string{bad[0] + " fails on its own"}, notes...)
	case len(bad) > 1:
		notes = append([]string{strings.Join(bad, ", ") + " each fail on their own"}, notes...)
	case brokenPair:
		notes = append([]string{"branches that pass alone fail together"}, notes...)
	}
	if len(notes) > 0 {
		return strings.Join(notes, "; ")
	}
	return "no single branch or pair reproduces the failure: it needs three or more branches, or a test is flaky"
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
	case res.interrupted:
		r.Verdict = VerdictInterrupted
		return r
	case res.passed:
		r.Verdict = VerdictPass
		return r
	case res.timedOut:
		r.Verdict = VerdictTimeout
	default:
		r.Verdict = VerdictFail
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
		out, passed, timedOut, interrupted := runTests(ctx, wt, step.command, pr.timeout)
		res.output = out
		res.passed = passed
		res.timedOut = timedOut
		res.interrupted = interrupted
		if !passed {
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
		case src == "package.json" && npmTestScript(before) != npmTestScript(string(after)):
			res.warnings = append(res.warnings, "the branches change the test script in package.json")
		case src == "Makefile" && normal(before) != normal(string(after)):
			res.warnings = append(res.warnings, "the branches change the Makefile that defines the tests")
		}
	}
	return nil
}

// normal hides line-ending differences from a Windows checkout.
func normal(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func npmTestScript(packageJSON string) string {
	return plan.NpmTestScript(packageJSON)
}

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

// finish stamps the wall time, emits the report, and returns the exit code.
func finish(opts Options, rep *Report, start time.Time, code int) int {
	rep.DurationMS = time.Since(start).Milliseconds()
	if opts.JSON {
		enc := json.NewEncoder(opts.Out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return code
	}
	renderHuman(opts.Out, rep, opts.Color)
	return code
}

// ---- human rendering ---------------------------------------------------------

type painter struct{ on bool }

func (p painter) c(code, s string) string {
	if !p.on {
		return s
	}
	return code + s + "\x1b[0m"
}

func (p painter) red(s string) string   { return p.c("\x1b[31m", s) }
func (p painter) green(s string) string { return p.c("\x1b[32m", s) }
func (p painter) cyan(s string) string  { return p.c("\x1b[36m", s) }
func (p painter) bold(s string) string  { return p.c("\x1b[1m", s) }
func (p painter) dim(s string) string   { return p.c("\x1b[2m", s) }

func renderHuman(w io.Writer, rep *Report, color bool) {
	p := painter{color}

	fmt.Fprintf(w, "\n %s %s\n", p.bold(p.cyan("mergecheck v"+rep.Version)), p.dim("— do these branches pass when merged together?"))
	fmt.Fprintf(w, " %s %s\n", p.dim("repo:"), rep.Repo)
	fmt.Fprintf(w, " %s %s\n", p.dim("base:"), rep.Base)
	fmt.Fprintf(w, " %s %s\n\n", p.dim("branches:"), strings.Join(rep.Branches, " "))

	for _, warning := range rep.Warnings {
		fmt.Fprintf(w, "  %s %s\n", p.bold("warning:"), warning)
	}
	if len(rep.Warnings) > 0 {
		fmt.Fprintln(w)
	}

	switch rep.Verdict {
	case VerdictError, VerdictConflict:
		fmt.Fprintf(w, "  %s %s\n\n", p.red("✖"), rep.Message)
		return
	case VerdictInterrupted:
		fmt.Fprintf(w, "  %s %s\n\n", p.red("✖"), "interrupted — worktree cleaned up")
		return
	}

	if rep.MergedCommit != "" {
		fmt.Fprintf(w, "  %s %s\n", p.dim("merged commit:"), rep.MergedCommit)
	}
	if rep.SetupCommand != "" {
		fmt.Fprintf(w, "  %s %s\n", p.dim("setup:"), rep.SetupCommand)
	}
	if rep.TestCommand != "" {
		fmt.Fprintf(w, "  %s %s %s\n", p.dim("test:"), rep.TestCommand, p.dim("(from "+rep.TestSource+")"))
	}
	fmt.Fprintln(w)

	switch rep.Verdict {
	case VerdictPass:
		fmt.Fprintf(w, "  %s combined suite passed in %s\n\n", p.green("✔"), dur(rep.DurationMS))
		return
	case VerdictTimeout:
		renderOutput(w, p, "output before the timeout", rep.OutputTail)
		fmt.Fprintf(w, "  %s %s\n\n", p.red("✖"), rep.Message)
		return
	}

	// Failure: what failed, what it printed, then who is responsible.
	what := "combined suite"
	if rep.FailedStep == "setup" {
		what = "setup of the combined tree"
	}
	fmt.Fprintf(w, "  %s %s failed\n\n", p.red("✖"), what)
	if len(rep.Failures) > 0 {
		fmt.Fprintf(w, "  %s\n", p.bold("failing tests"))
		for _, f := range rep.Failures {
			fmt.Fprintf(w, "    %s %s\n", p.red("✖"), f)
		}
		fmt.Fprintln(w)
	}
	if b := rep.BaseRun; b != nil && b.Verdict != VerdictPass {
		renderOutput(w, p, "output on "+rep.Base, b.OutputTail)
	} else {
		renderOutput(w, p, "output", rep.OutputTail)
	}

	line := func(label string, r RunResult) {
		mark, col := "✔", p.green
		if r.Verdict != VerdictPass {
			mark, col = "✖", p.red
			if r.Verdict != VerdictFail {
				label += " (" + r.Verdict + ")"
			}
		}
		if len(r.Failures) > 0 {
			label += " — " + strings.Join(r.Failures, ", ")
		}
		fmt.Fprintf(w, "    %s %s %s\n", col(mark), label, p.dim("("+dur(r.DurationMS)+")"))
	}
	if rep.BaseRun != nil || len(rep.Singles)+len(rep.Pairs) > 0 {
		fmt.Fprintf(w, "  %s\n", p.bold("attribution"))
		if rep.BaseRun != nil {
			line(rep.Base+" without the branches", *rep.BaseRun)
		}
		for _, r := range rep.Singles {
			line(r.Branches[0]+" alone", r)
		}
		for _, r := range rep.Pairs {
			line(strings.Join(r.Branches, " + "), r)
		}
		fmt.Fprintln(w)
	}
	if rep.Hint != "" {
		fmt.Fprintf(w, "  %s %s\n\n", p.bold("hint:"), rep.Hint)
	}
	fmt.Fprintf(w, "  %s\n\n", p.red("✖ "+rep.Message+" (exit 1)"))
}

func renderOutput(w io.Writer, p painter, title, tail string) {
	if tail == "" {
		return
	}
	fmt.Fprintf(w, "  %s\n", p.bold(title+" (last lines)"))
	for _, l := range strings.Split(tail, "\n") {
		fmt.Fprintf(w, "    %s %s\n", p.dim("│"), l)
	}
	fmt.Fprintln(w)
}

func dur(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return d.String()
	}
	return d.Round(time.Millisecond).String()
}
