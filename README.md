# mergecheck

Do these branches pass when merged together — and if not, which pair breaks it?

`mergecheck` merges N git branches into a throwaway worktree, runs the repo's own
test command on the combined tree, and reports a verdict. When the combination
fails it re-runs each pair of branches in isolation and names the two that are
responsible, along with the failing test names.

```console
$ mergecheck feat-a feat-b
 mergecheck v0.1.0 — do these branches pass when merged together?
 repo: /home/you/app
 base: main
 branches: feat-a feat-b

  merged commit: 1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b
  test: make test (from Makefile)

  ✖ combined suite failed

  failing tests
    ✖ TestBuild

  output (last lines)
    │ --- FAIL: TestBuild
    │ ./app.go:3:28: undefined: helper

  attribution
    ✔ main without the branches (0.2s)
    ✔ feat-a alone (0.4s)
    ✔ feat-b alone (0.4s)
    ✖ feat-a + feat-b — TestBuild (0.4s)

  ✖ branches that pass alone fail together (exit 1)
```

## Why this exists

You have three branches that each pass CI on their own. You want to know whether
they still pass *together* before you queue them. The manual workaround — check
out a scratch branch, merge, run the suite — has two failure modes that make it
worse than useless:

1. **It runs on the wrong tree.** If the merge is skipped or the checkout is
   stale, the suite runs on a branch that is not the combination. It changes
   nothing and proves nothing.
2. **It leaves a mess.** A forgotten worktree, a half-finished merge, a dirty
   checkout. The next person inherits it.

`mergecheck` does the merge in a **throwaway worktree** and guarantees, on every
exit path — normal, error, timeout or `Ctrl-C` — that your checkout's `HEAD` and
`git status --porcelain` are byte-identical to before, and that no worktree is
left behind. It never pushes and never touches your working tree.

## Install

```bash
# Go (any platform)
go install github.com/blagawuga/mergecheck/cmd/mergecheck@latest

# Homebrew
brew install blagawuga/tap/mergecheck

# Scoop (Windows)
scoop bucket add blagawuga https://github.com/blagawuga/scoop-bucket
scoop install mergecheck

# Docker
docker run --rm -v "$PWD:/repo" -w /repo ghcr.io/blagawuga/mergecheck feat-a feat-b
```

Prebuilt binaries for Linux, macOS and Windows (amd64/arm64), plus `.deb`, `.rpm`
and `.apk`, are on the releases page.

Requires Go 1.27+ to build. No runtime dependencies, no network calls, no
telemetry.

## Usage

```bash
mergecheck feat-a feat-b              # merge both, run the suite, verdict
mergecheck feat-a feat-b --dry-run    # merge only, no tests
mergecheck feat-a feat-b --json
mergecheck a b c --base main --timeout 10m
mergecheck --worktrees                # every branch checked out in a worktree
```

This README describes the source on `main`. The v0.1.0 release does not have
`--worktrees`, `setup`, `copy`, the base-branch config rule, the warnings, the
output tail, the newer test-name formats, or the base and single-branch checks.

| flag | meaning |
| --- | --- |
| `--base REF` | base to merge onto (default: the repo's default branch) |
| `--worktrees` | also take the branch of every git worktree that has commits the base lacks |
| `--timeout DUR` | kill setup or tests after `DUR` (e.g. `10m`), each run; a timeout is exit 1 |
| `--dry-run` | merge the branches but do not run the tests |
| `--json` | machine-readable output |
| `--color MODE` | `auto` \| `always` \| `never` |

Exit codes: `0` pass, `1` tests or setup failed **or timed out**, `2` usage error,
missing ref, merge conflict, bad config or a run that could not be set up, `130`
interrupted.

### What it does, in order

1. Resolves every ref. If any does not exist it exits `2` **before creating any
   worktree**.
2. Creates a scratch `git worktree` in a temp dir, detached at the resolved base.
3. Merges each branch in order with `git merge --no-ff --no-commit` and commits
   the result. On conflict it names the branches and the conflicting files and
   exits `2`.
4. Copies the `copy` paths in, runs `setup`, then runs the repo's test command,
   all in that worktree.
5. **Pass** → exit `0`, printing the merged commit tested and the wall time.
   **Fail** → exit `1`, showing the end of the output, then working out who is
   responsible:
   - the base without any branch. If that fails, no branch is blamed.
   - each branch alone.
   - each pair of the branches that pass alone.
6. Cleans up on every exit path, including `SIGINT`. A timeout produces an
   explicit `timed out` verdict — never a silent pass.

### Configuration

`.mergecheck.toml`, committed on the base branch:

```toml
setup = "npm ci"            # run in the scratch tree before the tests
test  = "npm test"
copy  = [".env"]            # untracked files or folders to carry over
```

The scratch tree holds only committed files, so ignored ones such as
`node_modules` or `.env` are missing unless `setup` creates them or `copy` brings
them from your checkout.

The base branch decides how branches are judged. Its copy of this file wins. If
it has no such file but does define tests (below), a copy on a branch is ignored.
Only when the base defines no tests at all is the branches' version used, and
then mergecheck warns you and blames nobody for a failure.

mergecheck warns when branches change the `test` script in `package.json` or the
`Makefile` that defines the tests. It does not detect other ways a branch can
weaken its own tests.

Without a `test` key, the first of these on the base that defines tests decides:

| file | command |
| --- | --- |
| `package.json` | `npm test` |
| `go.mod` | `go test ./...` |
| `Makefile` | `make test` |
| `Cargo.toml` | `cargo test` |

### Use it from a coding agent

[`skills/mergecheck/SKILL.md`](skills/mergecheck/SKILL.md) teaches an agent when
to run mergecheck and how to read the result. For Claude Code, copy that folder
into your project's `.claude/skills/`.

### JSON output

```json
{
  "tool": "mergecheck",
  "version": "0.1.0",
  "base": "main",
  "branches": ["feat-a", "feat-b"],
  "verdict": "fail",
  "test_command": "make test",
  "test_source": "Makefile",
  "merged_commit": "1a2b3c4…",
  "duration_ms": 1234,
  "failures": ["TestBuild"],
  "output_tail": "--- FAIL: TestBuild\n…",
  "base_run": { "branches": [], "verdict": "pass", "duration_ms": 201 },
  "singles": [
    { "branches": ["feat-a"], "verdict": "pass", "duration_ms": 398 },
    { "branches": ["feat-b"], "verdict": "pass", "duration_ms": 402 }
  ],
  "message": "branches that pass alone fail together",
  "pairs": [
    { "branches": ["feat-a", "feat-b"], "verdict": "fail", "failures": ["TestBuild"], "duration_ms": 412 }
  ]
}
```

## One-command demo

```bash
make build && ./scripts/demo.sh
```

This builds a throwaway repo in which `feat-a` starts calling a function that
`feat-b` removes. Each branch passes alone; the combination fails. Nothing
touches your real checkout.

## What this does not do

`mergecheck` is a focused tool. Known limits, stated plainly:

* **Attribution stops at pairs.** A failure that needs three branches together is
  reported, but no culprit is named. A flaky test can look the same.
* **A failure costs more runs.** The base, each branch and each pair are tested,
  and `setup` runs every time.
* **Failing-test extraction is heuristic.** It reads Go, pytest, Cargo, Jest,
  Vitest, Mocha, Node's test runner, TAP and a generic `FAIL:`. An unrecognised
  runner still gets a verdict and the end of the output, but no test names.
* **Do not `copy` virtualenvs or other folders that record absolute paths.** They
  can run your checkout's code instead of the merged code. Recreate them with
  `setup`. Symlinks into your checkout are redirected into the scratch tree.
* **The test command runs through a shell** (`sh -c` on Unix, `cmd /C` on
  Windows). It is a shell line, not a sandbox. `mergecheck` runs your suite the
  same way you would.
* **`.mergecheck.toml` is parsed by a tiny hand-written reader** for the `test`,
  `setup` and `copy` keys. It is not a general TOML parser.
* **No remote refs are fetched.** Branches must already exist locally.
* **It does not push, tag, or open a PR.** It only reports.
* **Merge commits are authored as `mergecheck <mergecheck@localhost>`** in the
  throwaway worktree, so it works in a repo with no `user.email` configured.
* Tested on Linux. macOS should work; Windows is untested.

## Development

```bash
make test      # go test ./...
make vet       # go vet ./...
make build     # ./bin/mergecheck
make e2e       # build + run the demo against a scratch repo
```

The e2e suite (`internal/e2e`) builds the real binary and runs it against scratch
git repos created in `t.TempDir()`. Every case also asserts the safety property:
after the run the calling checkout's `HEAD` and `git status --porcelain` are
byte-identical, no worktree remains, and no scratch dir is left in `TMPDIR` —
including after a deliberately timed-out run and after `SIGINT`.

## License

MIT — see [LICENSE](LICENSE).
