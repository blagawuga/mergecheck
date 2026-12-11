package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func newRepo(t *testing.T, branch string) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", branch)
	git(t, dir, "config", "user.email", "t@t")
	git(t, dir, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "base")
	return dir
}

func TestTopLevel(t *testing.T) {
	dir := newRepo(t, "main")
	sub := filepath.Join(dir, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := TopLevel(context.Background(), sub)
	if err != nil {
		t.Fatal(err)
	}
	// macOS temp dirs are symlinked; compare resolved paths.
	want, _ := filepath.EvalSymlinks(dir)
	gotResolved, _ := filepath.EvalSymlinks(got)
	if gotResolved != want {
		t.Errorf("TopLevel = %q, want %q", gotResolved, want)
	}
}

func TestTopLevelNotARepo(t *testing.T) {
	if _, err := TopLevel(context.Background(), t.TempDir()); err == nil {
		t.Fatal("expected an error outside a repository")
	}
}

func TestResolveRef(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t, "main")
	git(t, dir, "checkout", "-qb", "feature")

	sha, err := ResolveRef(ctx, dir, "feature")
	if err != nil {
		t.Fatalf("ResolveRef(feature): %v", err)
	}
	if len(sha) != 40 || strings.Trim(sha, "0123456789abcdef") != "" {
		t.Errorf("ResolveRef(feature) = %q, want a 40-char hex sha", sha)
	}
	if !RefExists(ctx, dir, "feature") {
		t.Error("RefExists(feature) = false")
	}
	if RefExists(ctx, dir, "nope") {
		t.Error("RefExists(nope) = true")
	}
	if _, err := ResolveRef(ctx, dir, "nope"); err == nil {
		t.Error("ResolveRef(nope) succeeded")
	}
}

func TestDefaultBase(t *testing.T) {
	ctx := context.Background()

	t.Run("main", func(t *testing.T) {
		dir := newRepo(t, "main")
		got, err := DefaultBase(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got != "main" {
			t.Errorf("DefaultBase = %q, want main", got)
		}
	})

	t.Run("master", func(t *testing.T) {
		dir := newRepo(t, "master")
		got, err := DefaultBase(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got != "master" {
			t.Errorf("DefaultBase = %q, want master", got)
		}
	})

	t.Run("origin HEAD wins", func(t *testing.T) {
		src := newRepo(t, "main")
		bare := filepath.Join(t.TempDir(), "origin.git")
		git(t, t.TempDir(), "init", "-q", "--bare", "-b", "main", bare)
		git(t, src, "remote", "add", "origin", bare)
		git(t, src, "push", "-q", "-u", "origin", "main")

		clone := filepath.Join(t.TempDir(), "clone")
		git(t, t.TempDir(), "clone", "-q", bare, clone)
		got, err := DefaultBase(ctx, clone)
		if err != nil {
			t.Fatal(err)
		}
		if got != "origin/main" {
			t.Errorf("DefaultBase = %q, want origin/main", got)
		}
	})
}

func TestWorktreeAddRemove(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t, "main")
	base, err := Head(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}

	wt := filepath.Join(t.TempDir(), "wt")
	if err := WorktreeAdd(ctx, dir, wt, base); err != nil {
		t.Fatalf("WorktreeAdd: %v", err)
	}
	paths, err := WorktreeList(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("worktrees = %v, want 2", paths)
	}
	if err := WorktreeRemove(ctx, dir, wt); err != nil {
		t.Fatalf("WorktreeRemove: %v", err)
	}
	paths, err = WorktreeList(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 {
		t.Errorf("worktrees after remove = %v, want 1", paths)
	}
}

func TestMergeConflictDetection(t *testing.T) {
	ctx := context.Background()
	dir := newRepo(t, "main")
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "shared")
	base, _ := Head(ctx, dir)

	git(t, dir, "checkout", "-qb", "a")
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "a")

	git(t, dir, "checkout", "-qb", "b", "main")
	if err := os.WriteFile(filepath.Join(dir, "shared.txt"), []byte("B\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "b")
	git(t, dir, "checkout", "-q", "main")

	wt := filepath.Join(t.TempDir(), "wt")
	if err := WorktreeAdd(ctx, dir, wt, base); err != nil {
		t.Fatal(err)
	}
	defer WorktreeRemove(ctx, dir, wt)

	if err := MergeInto(ctx, wt, "a"); err != nil {
		t.Fatalf("merge a: %v", err)
	}
	if !MergePending(ctx, wt) {
		t.Fatal("expected a pending merge after --no-commit")
	}
	if err := CommitMerge(ctx, wt, "merge a"); err != nil {
		t.Fatalf("commit merge a: %v", err)
	}
	if MergePending(ctx, wt) {
		t.Error("merge still pending after commit")
	}

	err := MergeInto(ctx, wt, "b")
	if err == nil {
		t.Fatal("expected a conflict merging b")
	}
	c, ok := err.(*Conflict)
	if !ok {
		t.Fatalf("error type = %T, want *Conflict", err)
	}
	if len(c.Files) != 1 || c.Files[0] != "shared.txt" {
		t.Errorf("conflict files = %v, want [shared.txt]", c.Files)
	}
}
