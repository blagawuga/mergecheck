package run

import (
	"context"
	"fmt"
	"strings"

	"github.com/blagawuga/mergecheck/internal/plan"
)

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
