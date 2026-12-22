package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// copyUntracked copies the configured paths from the checkout into the scratch
// tree. Files the merged tree already has are left alone. It returns the paths
// that do not exist in the checkout.
func copyUntracked(ctx context.Context, repo, wt string, paths []string) (missing []string, err error) {
	for _, p := range paths {
		rel := filepath.Clean(filepath.FromSlash(p))
		first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		if rel == "." || !filepath.IsLocal(rel) || strings.EqualFold(first, ".git") {
			return nil, fmt.Errorf("%q is not a path inside the repository", p)
		}
		src := filepath.Join(repo, rel)
		if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, p)
			continue
		}
		// A symlink committed on a branch must not redirect the copy elsewhere.
		if err := noSymlinks(wt, filepath.Dir(rel)); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Join(wt, filepath.Dir(rel)), 0o755); err != nil {
			return nil, err
		}
		if err := copyTree(ctx, repo, src, filepath.Join(wt, rel)); err != nil {
			return nil, err
		}
	}
	return missing, nil
}

func noSymlinks(root, rel string) error {
	cur := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		cur = filepath.Join(cur, part)
		if fi, err := os.Lstat(cur); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink in the merged tree", cur)
		}
	}
	return nil
}

func copyTree(ctx context.Context, repo, src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		existing, statErr := os.Lstat(target)
		switch {
		case d.IsDir():
			if statErr == nil {
				if !existing.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			// Owner-writable so the contents can be copied and later removed.
			return os.Mkdir(target, 0o755)
		case statErr == nil:
			return nil // the merged tree's version wins
		case d.Type()&fs.ModeSymlink != 0:
			link, err := scratchLink(repo, path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.Type().IsRegular():
			return copyFile(path, target)
		}
		return nil // sockets, pipes and devices are not copied
	})
}

// scratchLink returns the target to give the copy of the symlink at path. A
// link into the checkout becomes a relative one, so that it lands in the scratch
// tree and nothing is read from or written to the checkout through it.
func scratchLink(repo, path string) (string, error) {
	link, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	target := link
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return "", err
	}
	for _, root := range []string{repo, real} {
		if rel, err := filepath.Rel(root, target); err == nil && filepath.IsLocal(rel) {
			return filepath.Rel(filepath.Dir(path), filepath.Join(repo, rel))
		}
	}
	return target, nil // outside the repository
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm()|0o200)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
