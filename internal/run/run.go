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
	JSON        bool
	Color       bool
	Version     string
	Interrupted func() bool // reports whether SIGINT was received
	Out         io.Writer
	Err         io.Writer
}

// PairResult is the outcome of testing one branch pair in isolation.
type PairResult struct {
	Branches   []string `json:"branches"`
	Verdict    string   `json:"verdict"`
	Failures   []string `json:"failures,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

// Report is the full machine-readable result of a run.
type Report struct {
	Tool         string       `json:"tool"`
	Version      string       `json:"version"`
	Repo         string       `json:"repo"`
	Base         string       `json:"base"`
	Branches     []string     `json:"branches"`
	Verdict      string       `json:"verdict"`
	TestCommand  string       `json:"test_command,omitempty"`
	TestSource   string       `json:"test_source,omitempty"`
	MergedCommit string       `json:"merged_commit,omitempty"`
	DurationMS   int64        `json:"duration_ms"`
	Failures     []string     `json:"failures,omitempty"`
	Pairs        []PairResult `json:"pairs,omitempty"`
	Message      string       `json:"message,omitempty"`
}

// combinationResult is the internal outcome of merging a set of branches and
// running the suite once.
type combinationResult struct {
	mergedCommit     string
	merged           []string
	testCmd          string
	testSource       string
	passed           bool
	timedOut         bool
	interrupted      bool
	conflict         *gitx.Conflict
	conflictBranches []string
	failures         []string
	output           string
	err              error
}

// Run executes a mergecheck run and returns the process exit code.
func Run(ctx context.Context, opts Options) int {
	start := time.Now()
	rep := &Report{Tool: "mergecheck", Version: opts.Version, Branches: opts.Branches}

	if len(opts.Branches) == 0 {
		rep.Verdict = VerdictError
		rep.Message = "no branches given"
		return finish(opts, rep, start, ExitUsage)
	}

	repo, err := gitx.TopLevel(ctx, ".")
	if err != nil {
		rep.Verdict = VerdictError
		rep.Message = "not inside a git repository"
		return finish(opts, rep, start, ExitUsage)
	}
	rep.Repo = repo

	// Resolve every ref BEFORE creating any worktree, so a typo cannot leave a
	// scratch checkout on disk.
	for _, b := range opts.Branches {
		if _, err := gitx.ResolveRef(ctx, repo, b); err != nil {
			rep.Verdict = VerdictError
			rep.Message = fmt.Sprintf("branch %q does not exist", b)
			return finish(opts, rep, start, ExitUsage)
		}
	}

	base := opts.Base
	if base == "" {
		base, err = gitx.DefaultBase(ctx, repo)
		if err != nil {
			rep.Verdict = VerdictError
			rep.Message = err.Error()
			return finish(opts, rep, start, ExitUsage)
		}
	}
	baseSHA, err := gitx.ResolveRef(ctx, repo, base)
	if err != nil {
		rep.Verdict = VerdictError
		rep.Message = fmt.Sprintf("base %q does not exist", base)
		return finish(opts, rep, start, ExitUsage)
	}
	rep.Base = base

	// The combined run: merge everything, run the suite once.
	comb := runCombination(ctx, repo, baseSHA, opts.Branches, opts.Timeout, opts.DryRun)
	rep.MergedCommit = comb.mergedCommit
	rep.TestCommand = comb.testCmd
	rep.TestSource = comb.testSource
	rep.Failures = comb.failures

	switch {
	case comb.interrupted || (opts.Interrupted != nil && opts.Interrupted()):
		rep.Verdict = VerdictInterrupted
		rep.Message = "interrupted"
		return finish(opts, rep, start, ExitInterrupt)
	case comb.err != nil:
		rep.Verdict = VerdictError
		rep.Message = comb.err.Error()
		return finish(opts, rep, start, ExitUsage)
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
		rep.Message = fmt.Sprintf("timed out after %s", opts.Timeout)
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

	// The combined suite failed. Re-run pairwise combinations to name the pair.
	rep.Pairs = attribute(ctx, repo, baseSHA, opts)
	rep.Verdict = VerdictFail
	rep.Message = "combined suite failed"
	return finish(opts, rep, start, ExitFail)
}

// runCombination merges branches into a fresh throwaway worktree at baseSHA and
// (unless dryRun) runs the repo's test command once. The worktree is removed
// before it returns, whatever happened.
func runCombination(ctx context.Context, repo, baseSHA string, branches []string, timeout time.Duration, dryRun bool) combinationResult {
	var res combinationResult

	parent, err := os.MkdirTemp("", "mergecheck-")
	if err != nil {
		res.err = fmt.Errorf("create scratch dir: %w", err)
		return res
	}
	wt := filepath.Join(parent, "wt")
	defer func() {
		// Always clean up, even if ctx was cancelled: use a fresh context so the
		// removal itself is not aborted.
		_ = gitx.WorktreeRemove(context.Background(), repo, wt)
		_ = os.RemoveAll(parent)
	}()

	if err := gitx.WorktreeAdd(ctx, repo, wt, baseSHA); err != nil {
		res.err = fmt.Errorf("create worktree: %w", err)
		return res
	}

	for _, b := range branches {
		if err := gitx.MergeInto(ctx, wt, b); err != nil {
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

	tc, ok := plan.DetectTestCommand(wt)
	if !ok {
		res.err = errors.New("no test command found: add .mergecheck.toml with `test = \"…\"`, or a package.json / go.mod / Makefile / Cargo.toml")
		return res
	}
	res.testCmd = tc.Command
	res.testSource = tc.Source

	out, passed, timedOut, interrupted := runTests(ctx, wt, tc.Command, timeout)
	res.output = out
	res.passed = passed
	res.timedOut = timedOut
	res.interrupted = interrupted
	res.failures = plan.ExtractFailures(out)
	return res
}

// attribute re-runs each pair of branches in isolation and reports which pair
// fails. With a single branch there is nothing to pair, so it tests that branch
// alone.
func attribute(ctx context.Context, repo, baseSHA string, opts Options) []PairResult {
	n := len(opts.Branches)
	var pairs [][2]int
	if n == 1 {
		pairs = [][2]int{{0, -1}}
	} else {
		pairs = plan.Pairs(n)
	}

	var out []PairResult
	for _, p := range pairs {
		var branches []string
		if p[1] < 0 {
			branches = []string{opts.Branches[p[0]]}
		} else {
			branches = []string{opts.Branches[p[0]], opts.Branches[p[1]]}
		}
		start := time.Now()
		res := runCombination(ctx, repo, baseSHA, branches, opts.Timeout, false)
		pr := PairResult{Branches: branches, DurationMS: time.Since(start).Milliseconds()}
		switch {
		case res.err != nil:
			pr.Verdict = VerdictError
		case res.conflict != nil:
			pr.Verdict = VerdictConflict
		case res.interrupted:
			pr.Verdict = VerdictInterrupted
		case res.timedOut:
			pr.Verdict = VerdictTimeout
		case res.passed:
			pr.Verdict = VerdictPass
		default:
			pr.Verdict = VerdictFail
			pr.Failures = res.failures
		}
		out = append(out, pr)
		if ctx.Err() != nil {
			break
		}
	}
	return out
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

	switch rep.Verdict {
	case VerdictError:
		fmt.Fprintf(w, "  %s %s\n\n", p.red("✖"), rep.Message)
		return
	case VerdictConflict:
		fmt.Fprintf(w, "  %s %s\n\n", p.red("✖"), rep.Message)
		return
	case VerdictInterrupted:
		fmt.Fprintf(w, "  %s %s\n\n", p.red("✖"), "interrupted — worktree cleaned up")
		return
	}

	if rep.MergedCommit != "" {
		fmt.Fprintf(w, "  %s %s\n", p.dim("merged commit:"), rep.MergedCommit)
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
		fmt.Fprintf(w, "  %s %s\n\n", p.red("✖"), rep.Message)
		return
	}

	// Failure: show the combined failure, then the attribution.
	fmt.Fprintf(w, "  %s combined suite failed in %s\n\n", p.red("✖"), dur(rep.DurationMS))
	if len(rep.Failures) > 0 {
		fmt.Fprintf(w, "  %s\n", p.bold("failing tests"))
		for _, f := range rep.Failures {
			fmt.Fprintf(w, "    %s %s\n", p.red("✖"), f)
		}
		fmt.Fprintln(w)
	}
	if len(rep.Pairs) > 0 {
		fmt.Fprintf(w, "  %s\n", p.bold("attribution"))
		for _, pr := range rep.Pairs {
			mark, col := "✔", p.green
			if pr.Verdict != VerdictPass {
				mark, col = "✖", p.red
			}
			line := strings.Join(pr.Branches, " + ")
			if len(pr.Failures) > 0 {
				line += " — " + strings.Join(pr.Failures, ", ")
			}
			fmt.Fprintf(w, "    %s %s %s\n", col(mark), line, p.dim("("+dur(pr.DurationMS)+")"))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "  %s\n\n", p.red("✖ combined suite failed (exit 1)"))
}

func dur(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return d.String()
	}
	return d.Round(time.Millisecond).String()
}
