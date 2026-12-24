// Package worktreedir is where a repository's linked worktrees are made: the
// one placement rule that the daemon's workspace creation
// (workspace.WorktreeDir) and the Resource Manager's landed-worktree reaper,
// which finds the leftovers lying beside them, both read; and where the READY
// worktrees, which are no workspace's yet, are kept. It reads only the
// filesystem, so it sits in both programs' closures.
package worktreedir

import (
	"fmt"
	"os"
	"path/filepath"
)

// Suffix is appended to a repository's own directory name to form the
// SIBLING worktrees directory new worktrees are created in. It is the
// spelling `zettel-worktree-dir-suffix' has carried all along.
const Suffix = "-worktrees"

// ReadyDirName is the hidden directory, inside a repository's worktrees
// directory, that the READY worktrees are kept in (internal/readyworktrees):
// worktrees made ahead of the workspaces that will take them, which are no
// workspace's until one is moved out. It is a child of the worktrees directory
// so that the move is one rename on one volume.
const ReadyDirName = ".zettel-ready"

// ReadyDir answers the directory repoDir's ready worktrees are kept in.
func ReadyDir(repoDir string) (string, error) {
	parent, err := Parent(repoDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, ReadyDirName), nil
}

// IsReady reports whether DIR is where a ready worktree is kept: a direct
// child of a ReadyDirName directory. It is a question about the path alone, so
// it answers the same for a tree half made, whole or already gone.
func IsReady(dir string) bool {
	return filepath.Base(filepath.Dir(filepath.Clean(dir))) == ReadyDirName
}

// Parent answers the directory repoDir's new worktrees are made in: the
// SIBLING "<repo basename>-worktrees" of a main worktree, or a linked
// worktree's own parent.
func Parent(repoDir string) (string, error) {
	repoDir = Main(repoDir)
	gitPath := filepath.Join(repoDir, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return "", fmt.Errorf("stat %s: %w", gitPath, err)
	}
	parent := filepath.Dir(repoDir)
	if !info.Mode().IsRegular() {
		parent = filepath.Join(parent, filepath.Base(repoDir)+Suffix)
	}
	return parent, nil
}

// Main answers the worktree a repository directory names: a common dir
// ("<repo>/.git", the spelling the registry keys repositories by) reads back
// to "<repo>"; anything else is already a worktree and is answered as it
// stands.
func Main(repoDir string) string {
	if filepath.Base(repoDir) == ".git" {
		return filepath.Dir(repoDir)
	}
	return repoDir
}
