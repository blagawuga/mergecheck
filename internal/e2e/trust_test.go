package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type report struct {
	Verdict  string   `json:"verdict"`
	Message  string   `json:"message"`
	Hint     string   `json:"hint"`
	Tail     string   `json:"output_tail"`
	Step     string   `json:"failed_step"`
	Branches []string `json:"branches"`
	Warnings []string `json:"warnings"`
	BaseRun  *struct {
		Verdict string `json:"verdict"`
	} `json:"base_run"`
	Pairs []struct {
		Branches []string `json:"branches"`
		Verdict  string   `json:"verdict"`
	} `json:"pairs"`
}

// repoWith makes a repo with the given base files and one branch per name, each
// adding <name>.txt.
func repoWith(t *testing.T, base map[string]string, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.email", "t@local")
	git(t, dir, "config", "user.name", "t")
	writeFiles(t, dir, base)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	for _, n := range names {
		commitOn(t, dir, n, n+".txt", n)
	}
	return dir
}

func commitOn(t *testing.T, dir, branch, file, content string) {
	t.Helper()
	git(t, dir, "checkout", "-qb", branch, "main")
	writeFile(t, dir, file, content)
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", branch)
	git(t, dir, "checkout", "-q", "main")
}

// check runs the CLI with --json and asserts the exit code and the safety property.
func check(t *testing.T, dir string, wantExit int, args ...string) report {
	t.Helper()
	before := snapshot(t, dir)
	res := runCLI(t, dir, append(args, "--json")...)
	assertUnchanged(t, dir, before)
	if res.code != wantExit {
		t.Fatalf("exit %d, want %d\n%s\n%s", res.code, wantExit, res.stdout, res.stderr)
	}
	var r report
	if err := json.Unmarshal([]byte(res.stdout), &r); err != nil {
		t.Fatalf("%v\n%s", err, res.stdout)
	}
	return r
}

func failingPairs(r report) []string {
	var out []string
	for _, p := range r.Pairs {
		if p.Verdict != "pass" {
			out = append(out, strings.Join(p.Branches, "+"))
		}
	}
	return out
}

func TestBrokenBaseBlamesNoBranch(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"echo boom; false\"\n"}, "a", "b", "c")
	r := check(t, dir, 1, "a", "b", "c")
	if r.BaseRun == nil || r.BaseRun.Verdict != "fail" || len(r.Pairs) != 0 || !strings.Contains(r.Message, "already fails") {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Tail, "boom") {
		t.Errorf("output tail %q", r.Tail)
	}
}

func TestLoneBrokenBranchIsNamedWithoutBlamingItsPartners(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"test ! -f a.txt\"\n"}, "a", "b", "c")
	r := check(t, dir, 1, "a", "b", "c")
	if r.Message != "a fails on its own" || len(failingPairs(r)) != 0 || len(r.Pairs) != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestPairIsStillNamed(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"test ! -f a.txt || test ! -f c.txt\"\n"}, "a", "b", "c")
	r := check(t, dir, 1, "a", "b", "c")
	if got := failingPairs(r); len(got) != 1 || got[0] != "a+c" {
		t.Fatalf("%v %+v", got, r)
	}
}

func TestIgnoredDependencyNeedsSetupOrCopy(t *testing.T) {
	const testCmd = "test = \"test -f deps/lib && test -f .env\"\n"
	untracked := func(dir string) {
		writeFile(t, dir, "deps/lib", "x")
		writeFile(t, dir, ".env", "KEY=1")
	}
	base := map[string]string{".gitignore": "deps\n.env\n", ".mergecheck.toml": testCmd}

	dir := repoWith(t, base, "a", "b")
	untracked(dir)
	r := check(t, dir, 1, "a", "b")
	if !strings.Contains(r.Hint, ".env") {
		t.Errorf("hint %q", r.Hint)
	}

	base[".mergecheck.toml"] = testCmd + "copy = [\"deps\", \".env\", \"absent\"]\n"
	dir = repoWith(t, base, "a", "b")
	untracked(dir)
	r = check(t, dir, 0, "a", "b")
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "absent is not in your checkout") {
		t.Errorf("warnings %v", r.Warnings)
	}

	base[".mergecheck.toml"] = testCmd + "setup = \"mkdir deps && touch deps/lib .env\"\n"
	check(t, repoWith(t, base, "a", "b"), 0, "a", "b")
}

func TestFailedSetupIsReportedAsSetup(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"true\"\nsetup = \"test ! -f a.txt\"\n"}, "a", "b")
	r := check(t, dir, 1, "a", "b")
	if r.Step != "setup" || r.Message != "a fails on its own" {
		t.Fatalf("%+v", r)
	}
}

func TestCopyRefusesPathsOutsideTheRepo(t *testing.T) {
	for _, p := range []string{"../x", "/etc/hosts", ".git/config", "."} {
		dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"true\"\ncopy = [\"" + p + "\"]\n"}, "a")
		check(t, dir, 2, "a")
	}
}

func TestCopyDoesNotFollowASymlinkFromABranch(t *testing.T) {
	outside := t.TempDir()
	dir := repoWith(t, map[string]string{".gitignore": "cfg/secret\n", ".mergecheck.toml": "test = \"true\"\ncopy = [\"cfg/secret\"]\n"})
	git(t, dir, "checkout", "-qb", "a")
	if err := os.Symlink(outside, filepath.Join(dir, "cfg")); err != nil {
		t.Skip(err)
	}
	git(t, dir, "add", "cfg")
	git(t, dir, "commit", "-qm", "link")
	git(t, dir, "checkout", "-q", "main")
	writeFile(t, dir, "cfg/secret", "s")
	check(t, dir, 2, "a")
	if _, err := os.Stat(filepath.Join(outside, "secret")); err == nil {
		t.Fatal("copied through the symlink")
	}
}

func TestBranchCannotChangeTheTestCommand(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"false\"\n"}, "a")
	commitOn(t, dir, "cheat", ".mergecheck.toml", "test = \"true\"\n")
	r := check(t, dir, 1, "a", "cheat")
	if !strings.Contains(strings.Join(r.Warnings, "\n"), "base version is used") {
		t.Errorf("warnings %v", r.Warnings)
	}
}

func TestConfigOnlyOnBranchesIsUsedWithAWarning(t *testing.T) {
	dir := repoWith(t, map[string]string{"README": "x"}, "b")
	commitOn(t, dir, "a", ".mergecheck.toml", "setup = \"touch ready\"\ntest = \"test -f ready && { test ! -f a.txt -o ! -f b.txt; }\"\n")
	writeConfigBranch := check(t, dir, 0, "a", "b")
	if !strings.Contains(strings.Join(writeConfigBranch.Warnings, "\n"), "not the base") {
		t.Errorf("warnings %v", writeConfigBranch.Warnings)
	}
}

func TestWorktreesAndUncommittedWarning(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"true\"\n"}, "a", "b", "merged-already")
	git(t, dir, "branch", "-f", "merged-already", "main")
	trees := t.TempDir()
	for _, b := range []string{"a", "b", "merged-already"} {
		git(t, dir, "worktree", "add", "-q", filepath.Join(trees, b), b)
	}
	writeFile(t, filepath.Join(trees, "b"), "wip.txt", "x")

	res := runCLI(t, dir, "--worktrees", "--json")
	var r report
	if err := json.Unmarshal([]byte(res.stdout), &r); err != nil || res.code != 0 {
		t.Fatalf("exit %d %v\n%s", res.code, err, res.stdout)
	}
	if strings.Join(r.Branches, ",") != "a,b" {
		t.Errorf("branches %v", r.Branches)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "b has uncommitted changes") {
		t.Errorf("warnings %v", r.Warnings)
	}
	if n := len(worktreePaths(t, dir)); n != 4 {
		t.Errorf("%d worktrees, want the original 4", n)
	}
}

func warned(r report, s string) bool { return strings.Contains(strings.Join(r.Warnings, "\n"), s) }

func TestBranchCannotSwapADetectedTestCommand(t *testing.T) {
	dir := repoWith(t, map[string]string{"Makefile": "test:\n\t@test ! -f a.txt\n"}, "a")
	commitOn(t, dir, "swap", "package.json", `{"scripts":{"test":"true"}}`)
	check(t, dir, 1, "a", "swap")
	commitOn(t, dir, "toml", ".mergecheck.toml", "test = \"true\"\n")
	if r := check(t, dir, 1, "a", "toml"); !warned(r, "ignored") {
		t.Errorf("warnings %v", r.Warnings)
	}
	commitOn(t, dir, "recipe", "Makefile", "test:\n\t@true\n")
	if r := check(t, dir, 0, "a", "recipe"); !warned(r, "Makefile") {
		t.Errorf("warnings %v", r.Warnings)
	}
}

func TestHEADMeansTheCallersHEAD(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"test ! -f a.txt\"\n"}, "a", "b")
	git(t, dir, "checkout", "-q", "a")
	check(t, dir, 1, "HEAD", "b")
}

func TestBranchesArePinnedForTheWholeRun(t *testing.T) {
	// The test command moves both branches back to main during the first run.
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"git branch -f a main; git branch -f b main; test ! -f a.txt\"\n"}, "a", "b")
	if r := check(t, dir, 1, "a", "b"); r.Message != "a fails on its own" {
		t.Fatalf("%q", r.Message)
	}
}

func TestNobodyIsBlamedWhenOnlyBranchesDefineTheTests(t *testing.T) {
	dir := repoWith(t, map[string]string{"Makefile": "build:\n\t@true\n"}, "b")
	commitOn(t, dir, "a", "Makefile", "build:\n\t@true\ntest:\n\t@test ! -f b.txt\n")
	r := check(t, dir, 1, "a", "b")
	if r.BaseRun != nil || len(r.Pairs) != 0 || !strings.Contains(r.Message, "no branch is blamed") {
		t.Fatalf("%+v", r)
	}
}

func TestConflictAloneIsNotCalledAFailure(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"test ! -f boom\"\n", "f": "base\n"})
	commitOn(t, dir, "a", "f", "a\n")
	git(t, dir, "checkout", "-qb", "b", "a")
	writeFile(t, dir, "f", "b\n")
	writeFile(t, dir, "boom", "x")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "b")
	git(t, dir, "checkout", "-q", "main")
	writeFile(t, dir, "f", "main\n")
	git(t, dir, "commit", "-qam", "main moves")
	// Both conflict with main, so the combination already stops at the merge.
	check(t, dir, 2, "a", "b")
}

func TestWorktreeWithOnlyUncommittedWorkIsReported(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"true\"\n"}, "a")
	git(t, dir, "branch", "wip", "main")
	trees := t.TempDir()
	git(t, dir, "worktree", "add", "-q", filepath.Join(trees, "wip"), "wip")
	writeFile(t, filepath.Join(trees, "wip"), "new.txt", "x")
	git(t, dir, "worktree", "add", "-q", filepath.Join(trees, "a"), "a")
	res := runCLI(t, dir, "--worktrees", "--json")
	if res.code != 0 || !strings.Contains(res.stdout, "wip has uncommitted changes") {
		t.Fatalf("%d\n%s", res.code, res.stdout)
	}
}

func TestBackgroundProcessDoesNotFailAPassingSuite(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"sleep 30 & echo ok\"\n"}, "a")
	check(t, dir, 0, "a")
}

func TestSIGTERMCleansUp(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = \"kill -TERM $PPID; sleep 30\"\n"}, "a")
	check(t, dir, 130, "a")
	if left := scratchDirs(t); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}

func TestCopiedSymlinkIntoCheckoutCannotBeWrittenThrough(t *testing.T) {
	dir := repoWith(t, map[string]string{".gitignore": "deps\nreal\n", ".mergecheck.toml": "test = \"echo changed > deps/lock\"\ncopy = [\"deps\"]\n"}, "a")
	writeFile(t, dir, "real/lock", "orig")
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "deps")); err != nil {
		t.Skip(err)
	}
	check(t, dir, 1, "a")
	if b, _ := os.ReadFile(filepath.Join(dir, "real/lock")); string(b) != "orig" {
		t.Fatalf("checkout changed to %q", b)
	}
}

func TestUnquotedCommandIsAnError(t *testing.T) {
	dir := repoWith(t, map[string]string{".mergecheck.toml": "test = make check\n"}, "a")
	check(t, dir, 2, "a")
}
