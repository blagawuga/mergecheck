---
name: mergecheck
description: Check that several git branches still pass their tests when merged together. Use when parallel agents or worktrees have finished and before any of their branches is merged.
---

# Check branches together with mergecheck

Run this from the repository. It tests committed work only, in a throwaway
worktree, and leaves the checkout alone.

It needs a build from the source on `main`
(`go install github.com/blagawuga/mergecheck/cmd/mergecheck@main`). The v0.1.0
release has no `--worktrees` and gives less detail.

1. Commit the work you want checked. Uncommitted changes are not tested.
2. Run `mergecheck --worktrees --json`, or name the branches:
   `mergecheck feat-a feat-b --json`. A worktree with only uncommitted work is
   not tested; `warnings` names it.
3. Read `verdict`, `message` and `warnings` before anything else.

| Exit | Meaning | What to do |
| --- | --- | --- |
| 0 | The combined tree passes | Say which `merged_commit` was tested |
| 1 | Tests or setup failed | Read `message`, `output_tail`, `base_run`, `singles`, `pairs` |
| 2 | Usage error, merge conflict, bad config or setup of the run | Fix what `message` names |
| 130 | Interrupted | Run it again |

When it fails:

- If `base_run` did not pass, the base is already broken. Do not blame a branch.
- A branch that fails in `singles` is broken on its own.
- A failing entry in `pairs` is two branches that pass alone and fail together.
- A `hint` about missing files means the scratch tree needs `setup` or `copy`
  in `.mergecheck.toml` on the base branch. Ask before adding it.

Never edit `.mergecheck.toml` or the test script to get a pass. Report the
warnings mergecheck prints about either of them.
