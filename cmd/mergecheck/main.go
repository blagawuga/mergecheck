// Command mergecheck merges N git branches into a throwaway worktree, runs the
// repo's own test command on the combined tree, and — when the combination
// fails — names the branch pair responsible.
//
// Usage:
//
//	mergecheck feat-a feat-b              merge both, run the suite, verdict
//	mergecheck feat-a feat-b --dry-run    merge only, no tests
//	mergecheck feat-a feat-b --json
//	mergecheck a b c --base main --timeout 10m
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"runtime/debug"
	"syscall"

	"github.com/blagawuga/mergecheck/internal/run"
)

// version is set at build time by goreleaser via -ldflags "-X main.version=…".
// It is a var, not a const, so the linker can overwrite it.
//
// `go install pkg@vX.Y.Z` applies no ldflags, so it would always print this
// default instead of the tag. resolveVersion consults the build info for that
// case; the same bug shipped in agentscan and had to be fixed after release.
var version = "0.1.0"

// cleanSemver matches a bare version like "v0.1.3" or "0.1.3". Local VCS-stamped
// builds produce values such as "0.1.3+dirty" or "0.1.3-4-gabc123", which are not
// release versions and must never be displayed.
var cleanSemver = regexp.MustCompile(`^v?(\d+\.\d+\.\d+)$`)

// pickVersion chooses what --version prints. ldflags is authoritative when
// goreleaser stamped it; a clean semver from build info wins otherwise, which is
// what `go install pkg@vX.Y.Z` provides.
func pickVersion(ldflags, moduleVersion string) string {
	if m := cleanSemver.FindStringSubmatch(moduleVersion); m != nil {
		return m[1]
	}
	return ldflags
}

func resolveVersion(ldflags string) string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ldflags
	}
	return pickVersion(ldflags, bi.Main.Version)
}

func main() {
	version = resolveVersion(version)
	os.Exit(realMain(os.Args[1:]))
}

func realMain(args []string) int {
	opts := run.Options{Version: version, Out: os.Stdout}
	colorMode := "auto"
	var showVersion bool

	fs := flag.NewFlagSet("mergecheck", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are printed by usageErr
	fs.StringVar(&opts.Base, "base", "", "")
	fs.DurationVar(&opts.Timeout, "timeout", 0, "")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "")
	fs.BoolVar(&opts.Worktrees, "worktrees", false, "")
	fs.BoolVar(&opts.JSON, "json", false, "")
	fs.StringVar(&colorMode, "color", colorMode, "")
	fs.BoolFunc("no-color", "", func(string) error { colorMode = "never"; return nil })
	fs.BoolVar(&showVersion, "version", false, "")
	fs.BoolVar(&showVersion, "v", false, "")

	// The flag package stops at the first branch name, so parse again after it.
	for rest := args; ; rest = fs.Args()[1:] {
		err := fs.Parse(rest)
		if errors.Is(err, flag.ErrHelp) {
			usage(os.Stdout)
			return run.ExitPass
		}
		if err != nil {
			return usageErr(err.Error())
		}
		if fs.NArg() == 0 {
			break
		}
		opts.Branches = append(opts.Branches, fs.Arg(0))
	}

	if showVersion {
		fmt.Printf("mergecheck %s\n", version)
		return run.ExitPass
	}
	if len(opts.Branches) == 0 && !opts.Worktrees {
		usage(os.Stderr)
		return run.ExitUsage
	}
	opts.Color = colorEnabled(colorMode)

	// These signals cancel the context. Every git command and the test run honour
	// it, and the deferred worktree cleanup in the run package still executes, so
	// an interrupt leaves nothing behind.
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// Leave SIGHUP alone under nohup, where it is already ignored.
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()

	return run.Run(ctx, opts)
}

func usageErr(msg string) int {
	fmt.Fprintf(os.Stderr, "mergecheck: %s\n\n", msg)
	usage(os.Stderr)
	return run.ExitUsage
}

func colorEnabled(mode string) bool {
	switch mode {
	case "always":
		return true
	case "never":
		return false
	}
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func usage(w io.Writer) {
	fmt.Fprintf(w, `mergecheck %s — do these branches pass when merged together?

USAGE
  mergecheck <branch> <branch> [...]        merge, run the suite, verdict
  mergecheck --worktrees                    every branch checked out in a worktree
  mergecheck a b c --base main --timeout 10m
  mergecheck a b --dry-run                  merge only, no tests
  mergecheck a b --json                     machine-readable output
  mergecheck --version

FLAGS
  --base REF          base to merge onto (default: the repo's default branch)
  --worktrees         also take the branch of every git worktree
  --timeout DUR       kill setup or tests after DUR (e.g. 10m); a timeout is exit 1
  --dry-run           merge the branches but do not run the tests
  --json              emit JSON instead of human output
  --color MODE        auto | always | never
  --no-color          same as --color never

TEST COMMAND
  .mergecheck.toml with  test = "pnpm test"  wins; otherwise auto-detected from
  package.json (npm test), go.mod (go test ./...), Makefile (make test),
  Cargo.toml (cargo test).

SCRATCH TREE
  Ignored files are not there. In .mergecheck.toml on the base branch:
    setup = "npm ci"      run before the tests
    copy  = [".env"]      carried over from your checkout

EXIT CODES
  0 pass   1 tests or setup failed or timed out   130 interrupted
  2 usage, missing ref, merge conflict, bad config, or the run could not be set up
`, version)
}
