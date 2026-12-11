// Package e2e builds the real mergecheck binary and runs it against scratch git
// repositories created in t.TempDir(). Every case also asserts the safety
// property the product exists for: the calling checkout is byte-identical
// afterwards and no worktree is left behind.
package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- binary ------------------------------------------------------------------

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// binary builds the CLI once per test binary and returns its path.
func binary(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mcbuild-")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "mergecheck")
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/mergecheck")
		cmd.Dir = repoRoot(t)
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("build: %v\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binPath
}

// ---- git helpers -------------------------------------------------------------

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		writeFile(t, dir, rel, content)
	}
}

// ---- fixtures ----------------------------------------------------------------

type branch struct {
	name string
	edit func(dir string)
}

// makeRepo builds a scratch repo whose default branch is main, commits `base`,
// then creates each branch off main and applies its edit. It leaves main
// checked out.
func makeRepo(t *testing.T, base map[string]string, branches []branch) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.email", "t@t")
	git(t, dir, "config", "user.name", "t")
	writeFiles(t, dir, base)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	for _, b := range branches {
		git(t, dir, "checkout", "-q", "-b", b.name, "main")
		b.edit(dir)
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-qm", b.name)
	}
	git(t, dir, "checkout", "-q", "main")
	return dir
}

// addTest installs a Makefile whose `test` target runs test.sh, plus the script
// body. The script must exit non-zero to fail. This keeps the fixtures fast and
// hermetic: no npm/pnpm/cargo required.
func addTest(base map[string]string, script string) {
	base["Makefile"] = "test:\n\t@sh test.sh\n"
	base["test.sh"] = script + "\n"
}

// ---- CLI ---------------------------------------------------------------------

type cliResult struct {
	stdout, stderr string
	code           int
}

func runCLI(t *testing.T, dir string, args ...string) cliResult {
	t.Helper()
	cmd := exec.Command(binary(t), args...)
	cmd.Dir = dir
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run %v: %v", args, err)
		}
		code = ee.ExitCode()
	}
	return cliResult{stdout: out.String(), stderr: errb.String(), code: code}
}

// ---- safety property ---------------------------------------------------------

type checkoutState struct {
	head      string
	porcelain string
	worktrees []string
}

func snapshot(t *testing.T, repo string) checkoutState {
	t.Helper()
	return checkoutState{
		head:      strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")),
		porcelain: git(t, repo, "status", "--porcelain"),
		worktrees: worktreePaths(t, repo),
	}
}

func worktreePaths(t *testing.T, repo string) []string {
	t.Helper()
	out := git(t, repo, "worktree", "list", "--porcelain")
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(line, "worktree "); ok {
			paths = append(paths, strings.TrimSpace(s))
		}
	}
	return paths
}

// scratchDirs lists leftover mergecheck scratch directories in TMPDIR.
func scratchDirs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "mergecheck-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// assertUnchanged is the product's whole reason to exist: after any run the
// calling checkout's HEAD and `git status --porcelain` are byte-identical, no
// worktree remains, and no scratch directory is left in TMPDIR.
func assertUnchanged(t *testing.T, repo string, before checkoutState) {
	t.Helper()
	after := snapshot(t, repo)
	if after.head != before.head {
		t.Errorf("HEAD changed: %s -> %s", before.head, after.head)
	}
	if after.porcelain != before.porcelain {
		t.Errorf("git status --porcelain changed:\n before: %q\n after:  %q", before.porcelain, after.porcelain)
	}
	if len(after.worktrees) != 1 {
		t.Errorf("worktrees left behind: %v", after.worktrees)
	} else if after.worktrees[0] != before.worktrees[0] {
		t.Errorf("main worktree path changed: %v -> %v", before.worktrees, after.worktrees)
	}
	if dirs := scratchDirs(t); len(dirs) > 0 {
		t.Errorf("scratch dirs left in TMPDIR: %v", dirs)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}

// ---- case 1: clean merge, combined suite green -> exit 0 ---------------------

func TestCleanMergeGreen(t *testing.T) {
	base := map[string]string{"app.txt": "MARKER_OK\n"}
	addTest(base, `if grep -q MARKER_OK app.txt; then echo "ok - TestMarkerPresent"; exit 0; fi
echo "--- FAIL: TestMarkerPresent"; exit 1`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "a.txt", "a\n") }},
		{"feat-b", func(d string) { writeFile(t, d, "b.txt", "b\n") }},
	})

	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "feat-b")
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "passed") {
		t.Errorf("expected a pass verdict, got:\n%s", r.stdout)
	}
	if !strings.Contains(r.stdout, "merged commit:") {
		t.Errorf("expected the merged commit printed, got:\n%s", r.stdout)
	}
	assertUnchanged(t, repo, before)
}

// ---- case 2: clean merge, combined suite red -> exit 1, names pair + test ----

func TestCleanMergeRed(t *testing.T) {
	base := map[string]string{}
	addTest(base, `if [ -f break.txt ]; then echo "--- FAIL: TestNoBreakFile"; exit 1; fi
echo "ok - TestNoBreakFile"; exit 0`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "break.txt", "boom\n") }},
		{"feat-b", func(d string) { writeFile(t, d, "b.txt", "b\n") }},
	})

	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "feat-b")
	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "feat-a") || !strings.Contains(r.stdout, "feat-b") {
		t.Errorf("expected both branches named, got:\n%s", r.stdout)
	}
	if !strings.Contains(r.stdout, "TestNoBreakFile") {
		t.Errorf("expected the failing test named, got:\n%s", r.stdout)
	}
	assertUnchanged(t, repo, before)
}

// ---- case 3: conflicting branches -> exit 2, names branches + files ----------

func TestConflict(t *testing.T) {
	base := map[string]string{"shared.txt": "base\n"}
	addTest(base, `exit 0`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "shared.txt", "A\n") }},
		{"feat-b", func(d string) { writeFile(t, d, "shared.txt", "B\n") }},
	})

	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "feat-b")
	if r.code != 2 {
		t.Fatalf("exit = %d, want 2\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	blob := r.stdout + r.stderr
	for _, want := range []string{"feat-a", "feat-b", "shared.txt"} {
		if !strings.Contains(blob, want) {
			t.Errorf("expected %q named, got:\n%s\n%s", want, r.stdout, r.stderr)
		}
	}
	assertUnchanged(t, repo, before)
}

// ---- case 4: a branch that does not exist -> exit 2, no worktree ever made ---

func TestMissingBranchCreatesNoWorktree(t *testing.T) {
	base := map[string]string{"app.txt": "x\n"}
	addTest(base, `exit 0`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "a.txt", "a\n") }},
	})

	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "does-not-exist")
	if r.code != 2 {
		t.Fatalf("exit = %d, want 2\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout+r.stderr, "does-not-exist") {
		t.Errorf("expected the missing ref named, got:\n%s\n%s", r.stdout, r.stderr)
	}
	// assertUnchanged proves no worktree remains; the refs are resolved before
	// any worktree is created, so none was ever made.
	assertUnchanged(t, repo, before)
}

// ---- case 5: the real case — caller added, callee removed --------------------

func TestRealCaseCallerAddedCalleeRemoved(t *testing.T) {
	base := map[string]string{
		"go.mod":           "module scratch\n\ngo 1.27\n",
		"main.go":          "package main\n\nfunc main() {}\n",
		"lib.go":           "package main\n\nfunc helper() string { return \"hi\" }\n",
		"app.go":           "package main\n\nfunc app() string { return \"app\" }\n",
		".mergecheck.toml": "test = \"make test\"\n",
		"Makefile": "test:\n	@if go build ./... 2>build.err; then echo \"ok - TestBuild\"; " +
			"else echo \"--- FAIL: TestBuild\"; cat build.err; exit 1; fi\n",
	}
	repo := makeRepo(t, base, []branch{
		// feat-a starts calling helper().
		{"feat-a", func(d string) { writeFile(t, d, "app.go", "package main\n\nfunc app() string { return helper() }\n") }},
		// feat-b removes helper().
		{"feat-b", func(d string) { writeFile(t, d, "lib.go", "package main\n") }},
	})

	// Each branch's own suite passes alone.
	for _, b := range []string{"feat-a", "feat-b"} {
		before := snapshot(t, repo)
		r := runCLI(t, repo, b)
		if r.code != 0 {
			t.Fatalf("%s alone: exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", b, r.code, r.stdout, r.stderr)
		}
		assertUnchanged(t, repo, before)
	}

	// The combination fails.
	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "feat-b")
	if r.code != 1 {
		t.Fatalf("combined: exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "feat-a") || !strings.Contains(r.stdout, "feat-b") {
		t.Errorf("expected both branches named, got:\n%s", r.stdout)
	}
	if !strings.Contains(r.stdout, "TestBuild") {
		t.Errorf("expected the failing test named, got:\n%s", r.stdout)
	}
	assertUnchanged(t, repo, before)
}

// ---- case 6a: a timeout is an explicit verdict, and cleans up ----------------

func TestTimeoutIsExplicitAndCleansUp(t *testing.T) {
	base := map[string]string{}
	addTest(base, `echo "starting"; sleep 30; echo "ok"; exit 0`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "a.txt", "a\n") }},
		{"feat-b", func(d string) { writeFile(t, d, "b.txt", "b\n") }},
	})

	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "feat-b", "--timeout", "1s")
	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(strings.ToLower(r.stdout), "timed out") {
		t.Errorf("expected an explicit timed-out verdict, got:\n%s", r.stdout)
	}
	assertUnchanged(t, repo, before)
}

// ---- case 6b: SIGINT cleans up ----------------------------------------------

func TestSIGINTCleansUp(t *testing.T) {
	base := map[string]string{}
	addTest(base, `echo "starting"; sleep 30; echo "ok"; exit 0`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "a.txt", "a\n") }},
		{"feat-b", func(d string) { writeFile(t, d, "b.txt", "b\n") }},
	})

	before := snapshot(t, repo)

	var buf strings.Builder
	cmd := exec.Command(binary(t), "feat-a", "feat-b")
	cmd.Dir = repo
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Wait until the scratch worktree exists (merge done, suite running).
	if !waitFor(t, 10*time.Second, func() bool { return len(worktreePaths(t, repo)) > 1 }) {
		_ = cmd.Process.Kill()
		t.Fatalf("scratch worktree never appeared\noutput:\n%s", buf.String())
	}
	time.Sleep(500 * time.Millisecond)

	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("wait: %v", err)
		}
		code = ee.ExitCode()
	}
	if code == 0 {
		t.Errorf("expected a non-zero exit after SIGINT, got 0\noutput:\n%s", buf.String())
	}
	assertUnchanged(t, repo, before)
}

// ---- CLI surface -------------------------------------------------------------

var semverLine = regexp.MustCompile(`(?m)^mergecheck \d+\.\d+\.\d+$`)

func TestCLIVersion(t *testing.T) {
	r := runCLI(t, t.TempDir(), "--version")
	if r.code != 0 {
		t.Fatalf("exit = %d", r.code)
	}
	if !semverLine.MatchString(r.stdout) {
		t.Errorf("version output = %q, want `mergecheck <major>.<minor>.<patch>`", r.stdout)
	}
}

func TestJSONOutput(t *testing.T) {
	base := map[string]string{"app.txt": "MARKER_OK\n"}
	addTest(base, `grep -q MARKER_OK app.txt && { echo "ok"; exit 0; }
echo "--- FAIL: TestMarkerPresent"; exit 1`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "a.txt", "a\n") }},
		{"feat-b", func(d string) { writeFile(t, d, "b.txt", "b\n") }},
	})

	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "feat-b", "--json")
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	var doc struct {
		Tool         string   `json:"tool"`
		Version      string   `json:"version"`
		Base         string   `json:"base"`
		Branches     []string `json:"branches"`
		Verdict      string   `json:"verdict"`
		MergedCommit string   `json:"merged_commit"`
		TestCommand  string   `json:"test_command"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, r.stdout)
	}
	if doc.Tool != "mergecheck" || doc.Verdict != "pass" {
		t.Errorf("bad header: %+v", doc)
	}
	if doc.Base != "main" || len(doc.Branches) != 2 {
		t.Errorf("bad base/branches: %+v", doc)
	}
	if len(doc.MergedCommit) != 40 {
		t.Errorf("merged_commit = %q, want a 40-char sha", doc.MergedCommit)
	}
	if doc.TestCommand != "make test" {
		t.Errorf("test_command = %q, want `make test`", doc.TestCommand)
	}
	assertUnchanged(t, repo, before)
}

func TestDryRunSkipsTests(t *testing.T) {
	base := map[string]string{}
	// A test command that would fail loudly if it ran.
	addTest(base, `echo "--- FAIL: ShouldNotRun"; exit 1`)
	repo := makeRepo(t, base, []branch{
		{"feat-a", func(d string) { writeFile(t, d, "a.txt", "a\n") }},
		{"feat-b", func(d string) { writeFile(t, d, "b.txt", "b\n") }},
	})

	before := snapshot(t, repo)
	r := runCLI(t, repo, "feat-a", "feat-b", "--dry-run")
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if strings.Contains(r.stdout, "ShouldNotRun") {
		t.Errorf("dry run executed the test command:\n%s", r.stdout)
	}
	assertUnchanged(t, repo, before)
}
