package run

import (
	"fmt"
	"io"
	"strings"
	"time"
)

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
