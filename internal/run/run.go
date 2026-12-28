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
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/blagawuga/mergecheck/internal/plan"
)

// Exit codes.
const (
	ExitPass      = 0
	ExitFail      = 1
	ExitUsage     = 2
	ExitInterrupt = 130
)

// Options configures a run.
type Options struct {
	Branches  []string
	Base      string        // empty = auto-detect the default branch
	Timeout   time.Duration // 0 = no timeout
	DryRun    bool
	Worktrees bool // add the branch of every worktree to Branches
	JSON      bool
	Color     bool
	Version   string
	Out       io.Writer
}

// Run executes a mergecheck run, writes the report, and returns the process exit code.
func Run(ctx context.Context, opts Options) int {
	start := time.Now()
	rep := &Report{Tool: "mergecheck", Version: opts.Version, Branches: opts.Branches}
	code := check(ctx, opts, rep)
	rep.DurationMS = time.Since(start).Milliseconds()

	if opts.JSON {
		enc := json.NewEncoder(opts.Out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
	} else {
		renderHuman(opts.Out, rep, opts.Color)
	}
	return code
}

// check tests the combined tree, explains a failure, and records both in rep.
func check(ctx context.Context, opts Options, rep *Report) int {
	fail := func(err error) int {
		rep.Verdict = VerdictError
		rep.Message = err.Error()
		return ExitUsage
	}
	interrupted := func() int {
		rep.Verdict = VerdictInterrupted
		rep.Message = "interrupted"
		return ExitInterrupt
	}

	pr, err := newProject(ctx, opts, rep)
	if err != nil {
		return fail(err)
	}

	// The combined run: merge everything, run the suite once.
	combStart := time.Now()
	comb := pr.run(ctx, rep.Branches, opts.DryRun)
	comb.durationMS = time.Since(combStart).Milliseconds()
	rep.MergedCommit = comb.mergedCommit
	rep.TestCommand = comb.test.Command
	rep.TestSource = comb.test.Source
	rep.SetupCommand = comb.cfg.Setup
	rep.Warnings = append(rep.Warnings, comb.warnings...)

	switch {
	case ctx.Err() != nil:
		return interrupted()
	case comb.err != nil:
		return fail(comb.err)
	case comb.conflict != nil:
		rep.Verdict = VerdictConflict
		names := make([]string, 0, len(comb.conflictBranches))
		for _, b := range comb.conflictBranches {
			names = append(names, fmt.Sprintf("%q", b))
		}
		rep.Message = fmt.Sprintf("merge conflict merging %s: %s",
			strings.Join(names, " + "), strings.Join(comb.conflict.Files, ", "))
		return ExitUsage
	case opts.DryRun:
		rep.Verdict = VerdictPass
		rep.Message = "dry run: branches merged cleanly, tests not run"
		return ExitPass
	case comb.verdict == VerdictPass:
		rep.Verdict = VerdictPass
		rep.Message = "combined suite passed"
		return ExitPass
	}

	rep.Verdict = comb.verdict
	rep.FailedStep = comb.failedStep
	rep.OutputTail = plan.Tail(comb.output, tailLines, tailBytes)
	if comb.verdict == VerdictTimeout {
		rep.Message = fmt.Sprintf("%s timed out after %s", comb.failedStep, opts.Timeout)
		return ExitFail
	}

	rep.Failures = plan.ExtractFailures(comb.output)
	rep.Hint = pr.hint(comb)
	pr.pinned, pr.cfg, pr.test = true, comb.cfg, comb.test
	rep.Message = attribute(ctx, pr, rep.Branches, comb, rep)
	if ctx.Err() != nil {
		return interrupted()
	}
	return ExitFail
}
