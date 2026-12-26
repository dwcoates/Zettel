package confine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Checkouts is every checkout of the repository at repo that LISTED, the
// output of `git worktree list --porcelain`, names, resolved through symlinks:
// the roots a profile denies (Profile). It is this package's, whose code every
// unit's reuse key holds, because a profile that denied less let a pass read
// what its key does not name.
func Checkouts(repo string, listed []byte) ([]string, error) {
	var roots []string
	for line := range strings.SplitSeq(string(listed), "\n") {
		p, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			// A worktree git still lists but whose directory is gone holds no
			// files to read: nothing to deny.
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("confine: resolve the checkout %s: %w", p, err)
		}
		roots = append(roots, real)
	}
	if !slices.Contains(roots, repo) {
		return nil, fmt.Errorf("confine: git worktree list does not name the checkout %s", repo)
	}
	return roots, nil
}
