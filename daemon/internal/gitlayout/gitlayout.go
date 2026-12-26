// Package gitlayout reads what git itself wrote on disk about a repository and
// its worktrees, with no git process: a main worktree's `.git` is its git
// directory, and a linked worktree's `.git` is a FILE naming its
// administrative directory, `<repository>/.git/worktrees/<name>`, whose
// `commondir` file leads back to the repository's.
package gitlayout

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// gitdirPrefix opens the one line a `.git` file holds.
const gitdirPrefix = "gitdir: "

// LinkedWorktreeOf answers nil when DIR is a linked git worktree of the
// repository whose main worktree is REPODIR, and why not otherwise. It reads
// what git itself wrote: a linked worktree's `.git` is a FILE naming its
// administrative directory, `<repository>/.git/worktrees/<name>`.
func LinkedWorktreeOf(dir, repoDir string) error {
	data, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return fmt.Errorf("%s is no linked git worktree: %v", dir, err)
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), gitdirPrefix)
	if !ok {
		return fmt.Errorf("%s is no linked git worktree: its .git file names no gitdir", dir)
	}
	admin, err := filepath.EvalSymlinks(filepath.Dir(gitdir))
	if err != nil {
		return fmt.Errorf("%s is no linked git worktree: its gitdir %s cannot be resolved: %v", dir, gitdir, err)
	}
	worktrees, err := filepath.EvalSymlinks(filepath.Join(repoDir, ".git", "worktrees"))
	if err != nil {
		return fmt.Errorf("the repository at %s holds no linked worktrees: %v", repoDir, err)
	}
	if admin != worktrees {
		return fmt.Errorf("%s is a worktree of another repository (its gitdir is %s), not of %s", dir, gitdir, repoDir)
	}
	return nil
}

// CommonDir answers the common git directory of the repository whose worktree,
// main or linked, has its TOP at DIR, canonicalized: what `git -C DIR rev-parse
// --git-common-dir` leads to. It answers only what git's own discovery accepts
// at its first step, the `.git` of the directory it starts in, by the checks
// git makes there (setup.c: read_gitfile_gently, is_git_directory,
// ensure_valid_ownership, and the repository format).
//
// AN ERROR IS NOT GIT'S REFUSAL. It says that DIR's own `.git` does not settle
// the question: DIR lies below a worktree's top, is a bare repository, is no
// repository, belongs to another user, or carries a format this does not read.
// Only git answers those, so the caller asks it.
//
// Of git's config it reads the repository's format alone. A config git refuses
// for another reason (a syntax error, in the repository's or the user's own)
// leaves the answer standing here, and fails the next git command run in the
// repository.
func CommonDir(dir string) (string, error) {
	_, common, err := gitDirs(dir)
	return common, err
}

// GitDir answers the git directory of the worktree whose TOP is at DIR, the
// one that holds its own HEAD, index and rebase state: what `git -C DIR
// rev-parse --absolute-git-dir` leads to. A main worktree's is the
// repository's; a linked worktree's is its administrative directory. It
// answers and refuses by the same checks as CommonDir, and an error means the
// same: only git settles the question.
func GitDir(dir string) (string, error) {
	gitDir, _, err := gitDirs(dir)
	return gitDir, err
}

// gitDirs answers the git directory of the worktree whose top is at DIR, and
// the common directory of its repository, both canonicalized.
func gitDirs(dir string) (own, common string, err error) {
	// A path is read as the kernel reads it, never cleaned: cleaning `a/..`
	// away names another directory when `a` is a symlink.
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", "", fmt.Errorf("%q is no clean absolute path", dir)
	}
	dotGit := dir + "/.git"
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", "", fmt.Errorf("%s is no worktree's top: %w", dir, err)
	}
	gitDir := dotGit
	if !info.IsDir() {
		if gitDir, err = gitDirNamedBy(dir, dotGit); err != nil {
			return "", "", err
		}
	}
	if own, err = filepath.EvalSymlinks(gitDir); err != nil {
		return "", "", fmt.Errorf("the git dir %s cannot be canonicalized: %w", gitDir, err)
	}
	named, err := commonDirOf(gitDir)
	if err != nil {
		return "", "", err
	}
	if common, err = filepath.EvalSymlinks(named); err != nil {
		return "", "", fmt.Errorf("the common dir %s cannot be canonicalized: %w", named, err)
	}
	if err := checkGitDir(gitDir, common); err != nil {
		return "", "", err
	}
	if err := checkOwned(dir, dotGit, gitDir); err != nil {
		return "", "", err
	}
	if err := checkFormat(common); err != nil {
		return "", "", err
	}
	return filepath.Clean(own), filepath.Clean(common), nil
}

// LinkedGitDir answers the administrative directory the `.git` FILE of the
// linked worktree whose top is at DIR names, an absolute path when DIR is one.
// It reads that file alone and checks nothing else, so it answers for a tree
// whose repository's record of it is stale or half written; GitDir answers for
// a whole one.
func LinkedGitDir(dir string) (string, error) {
	return gitDirNamedBy(dir, filepath.Join(dir, ".git"))
}

// gitDirNamedBy answers the git directory the `.git` file FILE of the worktree
// DIR names, a relative one read from DIR.
func gitDirNamedBy(dir, file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("%s cannot be read: %w", file, err)
	}
	named, ok := strings.CutPrefix(strings.TrimRight(string(data), "\r\n"), gitdirPrefix)
	if !ok || named == "" {
		return "", fmt.Errorf("%s names no gitdir", file)
	}
	return from(dir, named), nil
}

// commonDirOf answers the common directory of the git directory GITDIR: the
// one its `commondir` file names, a relative one read from GITDIR, or GITDIR
// itself when it holds no such file.
func commonDirOf(gitDir string) (string, error) {
	data, err := os.ReadFile(gitDir + "/commondir")
	if errors.Is(err, fs.ErrNotExist) {
		return gitDir, nil
	}
	if err != nil {
		return "", fmt.Errorf("the commondir of %s cannot be read: %w", gitDir, err)
	}
	named := strings.TrimRight(string(data), "\r\n")
	if named == "" {
		return "", fmt.Errorf("the commondir of %s names nothing", gitDir)
	}
	return from(gitDir, named), nil
}

// from is PATH as read from BASE, joined as the kernel resolves it.
func from(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return base + "/" + path
}

// checkGitDir answers why GITDIR, whose common directory is COMMON, is no git
// directory, by git's own test: a HEAD that names a ref or a commit, and
// searchable objects and refs.
func checkGitDir(gitDir, common string) error {
	head := gitDir + "/HEAD"
	if target, err := os.Readlink(head); err == nil {
		// A symlinked HEAD is judged by its target alone, never read through.
		if !strings.HasPrefix(target, "refs/") {
			return fmt.Errorf("the HEAD of %s is a symlink to no ref", gitDir)
		}
	} else if data, err := os.ReadFile(head); err != nil {
		return fmt.Errorf("%s has no readable HEAD: %w", gitDir, err)
	} else if !namesRefOrCommit(string(data)) {
		return fmt.Errorf("the HEAD of %s names no ref and no commit", gitDir)
	}
	for _, name := range []string{"objects", "refs"} {
		// 1 is X_OK, which package syscall does not name.
		if err := syscall.Access(common+"/"+name, 1); err != nil {
			return fmt.Errorf("%s has no searchable %s: %w", common, name, err)
		}
	}
	return nil
}

// namesRefOrCommit reports whether HEAD's content is a ref under refs/ or
// opens with a commit's id.
func namesRefOrCommit(head string) bool {
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		return strings.HasPrefix(strings.TrimLeft(ref, " \t\r\n"), "refs/")
	}
	const shortestID = 40
	if len(head) < shortestID {
		return false
	}
	_, err := hex.DecodeString(head[:shortestID])
	return err == nil
}

// checkOwned answers which of PATHS this process's user does not own, a
// symlink and what it leads to alike. Git accepts a repository whose worktree
// and git directory its user owns; whether it accepts another is its
// safe.directory setting, which only git reads.
func checkOwned(paths ...string) error {
	for _, path := range paths {
		for _, stat := range []func(string) (fs.FileInfo, error){os.Lstat, os.Stat} {
			info, err := stat(path)
			if err != nil {
				return fmt.Errorf("the owner of %s cannot be read: %w", path, err)
			}
			if owner := info.Sys().(*syscall.Stat_t).Uid; int(owner) != geteuid() {
				return fmt.Errorf("%s belongs to user %d, not to this one", path, owner)
			}
		}
	}
	return nil
}

// geteuid is os.Geteuid, a variable so a test can stand as another user.
var geteuid = os.Geteuid

// checkFormat answers why the repository whose common directory is COMMON may
// be of a format git refuses: it states a version other than 0, or an
// extension.
func checkFormat(common string) error {
	data, err := os.ReadFile(common + "/config")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the config of %s cannot be read: %w", common, err)
	}
	for line := range strings.Lines(strings.ToLower(string(data))) {
		stated := strings.Join(strings.Fields(line), "")
		if strings.Contains(stated, "[extensions") ||
			strings.Contains(stated, "repositoryformatversion") && stated != "repositoryformatversion=0" {
			return fmt.Errorf("the config of %s states a repository format only git judges", common)
		}
	}
	return nil
}
