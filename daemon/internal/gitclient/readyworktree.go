// readyworktree.go is the leaf's half of the READY worktrees
// (internal/readyworktrees): worktrees checked out ahead of the workspaces that
// take them. A take is a rename and a branch switch, so what a workspace waits
// for is not a whole tree being written.
//
// EVERY READY WORKTREE IS LOCKED IN GIT from the instant it is made until the
// instant it is handed over. `git worktree move` renames the directory and only
// then rewrites the registration's path, and a `git worktree prune` landing
// between the two reads a registration whose directory is gone and deletes it,
// leaving a tree that belongs to no repository. The daemon prunes on every
// worktree removal, so the two do meet. Git never prunes a locked registration,
// so locked, the loss cannot happen; a locked tree is moved and removed with
// the force doubled.
package gitclient

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"zettel/daemon/internal/dirpath"
	"zettel/daemon/internal/dlog"
	"zettel/logging/clock"
)

// readyLockReason is what `git worktree list` says of a ready worktree's lock.
const readyLockReason = "zettel: a ready worktree, kept for the next workspace"

// noReflog keeps git from starting a reflog. A ready worktree has none of its
// own: nobody works in it, and the landed-worktree reaper reads every
// worktree's HEAD log as somebody at work in the repository. Its log starts
// when a workspace takes it.
const noReflog = "core.logAllRefUpdates=false"

// checkoutSettings matches every setting that decides what a checkout writes,
// and those CheckoutFacts states on their own. Git prints a key's section
// and name in lower case.
const checkoutSettings = `^(core\.(autocrlf|eol|safecrlf|attributesfile|symlinks|filemode|ignorecase|precomposeunicode|protecthfs|protectntfs|hookspath|sparsecheckout)|extensions\.(worktreeconfig|relativeworktrees)|worktree\.userelativepaths|filter\..*)$`

// postCheckout is the hook git runs after a checkout, as `rev-parse
// --git-path` names it.
const postCheckout = "hooks/post-checkout"

// attributes is the repository's own attributes file, as `rev-parse --git-path`
// names it.
const attributes = "info/attributes"

// userAttributes answers the user's attributes file, as git finds it: the one
// core.attributesFile names, else the one in git's directory of the user's
// configuration. Empty when there is nowhere to look.
func userAttributes(settings map[string]string, env func(string) string) string {
	home := env("HOME")
	if path := settings["core.attributesfile"]; path != "" {
		if rest, ok := strings.CutPrefix(path, "~/"); ok {
			return filepath.Join(home, rest)
		}
		return path
	}
	config := env("XDG_CONFIG_HOME")
	if config == "" {
		if home == "" {
			return ""
		}
		config = filepath.Join(home, ".config")
	}
	return filepath.Join(config, "git", "attributes")
}

// attributesIn answers the content of the attributes files PATHS, each under
// its name, passing over an empty name and a file that does not exist.
func attributesIn(paths ...string) (string, error) {
	var written strings.Builder
	for _, path := range paths {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("gitclient: read the attributes %s: %w", path, err)
		}
		fmt.Fprintf(&written, "%s\n%s\x00", path, data)
	}
	return written.String(), nil
}

// CheckoutFacts reads what decides whether a tree checked out earlier, at
// another path, is the tree `git worktree add` would make of REF now. Every
// fact is git's own answer: its merged config, its own resolution of where the
// repository's hooks lie, and the commit's own tree.
func (c *client) CheckoutFacts(ctx context.Context, repoDir, ref string) (CheckoutFacts, error) {
	const operation = "daemon.gitclient.checkout_facts"
	settings, err := c.readCheckoutSettings(ctx, operation, repoDir)
	if err != nil {
		return CheckoutFacts{}, err
	}
	facts := CheckoutFacts{
		Settings:       settings.raw,
		WorktreeConfig: settings.on("extensions.worktreeconfig"),
		SparseCheckout: settings.on("core.sparsecheckout"),
		RelativeLinks:  settings.on("extensions.relativeworktrees") || settings.on("worktree.userelativepaths"),
	}
	out, err := c.run(ctx, operation, repoDir, "rev-parse", "--git-path", postCheckout, "--git-path", attributes, ref+"^{commit}")
	if err != nil {
		return CheckoutFacts{}, err
	}
	answers := strings.Split(out, "\n")
	if len(answers) != 3 || slices.Contains(answers, "") {
		err := fmt.Errorf("gitclient: rev-parse of the post-checkout hook, the attributes and %q in %s answered %q, not two paths and a commit", ref, repoDir, out)
		c.log.Global().Error(operation, "git's answer was not two paths and a commit", dlog.Context{"dir": repoDir, "ref": ref, "stdout": out, "cause": err.Error()})
		return CheckoutFacts{}, err
	}
	hook, own, commit := answers[0], answers[1], answers[2]
	facts.Commit = commit
	if !filepath.IsAbs(own) {
		own = filepath.Join(repoDir, own)
	}
	written, err := attributesIn(own, userAttributes(settings.values, os.Getenv))
	if err != nil {
		c.log.Global().Error(operation, "could not read the attributes a checkout goes by", dlog.Context{"dir": repoDir, "cause": err.Error()})
		return CheckoutFacts{}, err
	}
	facts.Settings += written

	// A RELATIVE core.hooksPath NAMES A DIRECTORY OF EACH WORKTREE, not of the
	// repository: the hook a new worktree would run is the one the commit
	// itself holds there. Any other path is read on disk.
	hooksPath, set := settings.values["core.hookspath"]
	inTree := ""
	if set && !filepath.IsAbs(hook) {
		inTree = filepath.ToSlash(filepath.Clean(hook))
		if !filepath.IsLocal(inTree) {
			// It climbs out of the worktree, so it names a different
			// directory for a tree at another depth: no answer holds for both.
			facts.PostCheckoutHook = hooksPath
		}
	} else {
		if !filepath.IsAbs(hook) {
			hook = filepath.Join(repoDir, hook)
		}
		runs, err := isExecutable(hook)
		if err != nil {
			c.log.Global().Error(operation, "could not tell whether the repository has a post-checkout hook", dlog.Context{"dir": repoDir, "hook": hook, "cause": err.Error()})
			return CheckoutFacts{}, err
		}
		if runs {
			facts.PostCheckoutHook = hook
		}
	}

	listing, err := c.run(ctx, operation, repoDir, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return CheckoutFacts{}, err
	}
	for entry := range strings.SplitSeq(listing, "\x00") {
		// `<mode> SP <type> SP <object> TAB <path>`: a submodule is a commit
		// in the tree.
		mode, path, _ := strings.Cut(entry, "\t")
		if strings.HasPrefix(mode, "160000 ") {
			facts.Submodules = true
		}
		if inTree != "" && path == inTree {
			facts.PostCheckoutHook = path
		}
	}
	return facts, nil
}

// repoSettings are the settings checkoutSettings matched: as git listed them,
// and by key, the last value of a key set more than once being the one in force.
type repoSettings struct {
	raw    string
	values map[string]string
	bare   map[string]bool
}

// on reports whether the boolean KEY is set to anything but git's spellings of
// false. A key with no value (`[core] sparseCheckout`) is true, as git reads it.
func (s repoSettings) on(key string) bool {
	value, set := s.values[key]
	if !set {
		return false
	}
	if s.bare[key] {
		return true
	}
	switch strings.ToLower(value) {
	case "false", "no", "off", "0", "":
		return false
	}
	return true
}

// readCheckoutSettings reads the settings a checkout depends on. `config
// --get-regexp` exits 1 when none is set, which is an answer.
func (c *client) readCheckoutSettings(ctx context.Context, operation, repoDir string) (repoSettings, error) {
	in, err := c.runRaw(ctx, operation, repoDir, "config", "-z", "--get-regexp", checkoutSettings)
	if err != nil {
		return repoSettings{}, err
	}
	settings := repoSettings{values: map[string]string{}, bare: map[string]bool{}}
	if in.exitCode == 1 && in.stderr == "" {
		return settings, nil
	}
	if err := c.judge(operation, in); err != nil {
		return repoSettings{}, err
	}
	settings.raw = in.stdout
	for record := range strings.SplitSeq(in.stdout, "\x00") {
		if record == "" {
			continue
		}
		key, value, valued := strings.Cut(record, "\n")
		settings.values[key], settings.bare[key] = value, !valued
	}
	return settings, nil
}

// isExecutable reports whether PATH is a file git would run as a hook.
func isExecutable(path string) (bool, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("gitclient: reading %s: %w", path, err)
	}
	return !info.IsDir() && info.Mode()&0o111 != 0, nil
}

// yieldingNiceness is the rank of the git that makes and refreshes ready
// worktrees, the lowest there is and that of the test runs (bin/background.sh):
// nobody waits for it, while a merge's gate, a deploy's build or somebody's own
// work may be running beside it.
const yieldingNiceness = 19

// lowerPriority gives process group PGID yieldingNiceness, a seam as gitBinary
// is. What the group starts later inherits it.
var lowerPriority = func(pgid int) error {
	return syscall.Setpriority(syscall.PRIO_PGRP, pgid, yieldingNiceness)
}

// yielding is checkOut for a git nobody waits for: it runs at yieldingNiceness.
// One whose priority cannot be lowered is recorded and goes on as it is.
func (c *client) yielding(ctx context.Context, operation, dir string, args ...string) error {
	_, err := c.watched(ctx, operation, dir, func(pgid int) {
		// ESRCH: the git has already ended.
		if err := lowerPriority(pgid); err != nil && !errors.Is(err, syscall.ESRCH) {
			c.log.Global().Error(operation, "a git nobody waits for could not be given the lowest priority; it runs beside everything else as an equal", dlog.Context{
				"dir": dir, "args": args, "pid": pgid, "niceness": yieldingNiceness, "cause": err.Error()})
		}
	}, args)
	return err
}

// AddReadyWorktree checks COMMIT out at DIR on a detached HEAD, locked, with no
// reflog, and settles its index.
func (c *client) AddReadyWorktree(ctx context.Context, repoDir, dir, commit string) error {
	const operation = "daemon.gitclient.add_ready_worktree"
	if err := c.yielding(ctx, operation, repoDir, checkingOut("-c", noReflog,
		"worktree", "add", "--lock", "--reason", readyLockReason, "--detach", dir, commit)...); err != nil {
		return err
	}
	return c.settleIndex(ctx, operation, dir)
}

// RefreshReadyWorktree moves the ready worktree at DIR to COMMIT, detached,
// writing only the files that differ, and settles its index.
func (c *client) RefreshReadyWorktree(ctx context.Context, dir, commit string) error {
	const operation = "daemon.gitclient.refresh_ready_worktree"
	if err := c.yielding(ctx, operation, dir, checkingOut("-c", noReflog, "switch", "--detach", commit)...); err != nil {
		return err
	}
	return c.settleIndex(ctx, operation, dir)
}

// settleIndex runs the FIRST `git status` of a tree just checked out, and lets
// it write what it learned. A checkout's files carry the same instant as its
// index, so the next status reads every one of them again to tell it unchanged
// (measured 2026-12-23: 0.38 to 0.58s, then 0.07s once the index is written).
// Paid here, neither the take's own check nor the workspace's first status
// pays it.
func (c *client) settleIndex(ctx context.Context, operation, dir string) error {
	return c.yielding(ctx, operation, dir, "status", "--porcelain")
}

// MoveReadyWorktree moves the ready worktree at FROM to the workspace directory
// TO with one `git worktree move`, after dating its birth to now: the admin
// directory's `commondir`, which `worktree add` writes once and the reaper
// reads as the tree's birth, would otherwise make a workspace as old as the
// tree it was given. The tree stays locked (HandOverReadyWorktree).
//
// GIT MOVES A TREE *INTO* A DIRECTORY THAT STANDS AT ITS DESTINATION, under the
// tree's own name. So a TO that stands is refused before the move, and the move
// is believed only once the tree is seen at TO.
func (c *client) MoveReadyWorktree(ctx context.Context, repoDir, from, to string) error {
	const operation = "daemon.gitclient.move_ready_worktree"
	fail := func(cause error) error {
		c.forWorktree(to).Error(operation, "the ready worktree could not be moved to the workspace's directory", dlog.Context{
			"dir": repoDir, "from": from, "to": to, "cause": cause.Error()})
		return cause
	}
	present, err := pathPresent(to)
	if err != nil {
		return fail(err)
	}
	if present {
		return fail(fmt.Errorf("gitclient: move the ready worktree %s: something already stands at %s", from, to))
	}
	admin, err := linkedAdminDir(from)
	if err != nil {
		return fail(err)
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(admin, "commondir"), now, now); err != nil {
		return fail(fmt.Errorf("gitclient: date the birth of the worktree %s: %w", from, err))
	}
	if _, err := c.run(ctx, operation, repoDir, "worktree", "move", "--force", "--force", from, to); err != nil {
		return err
	}
	moved, err := c.ReadyWorktreeAt(to, filepath.Base(admin))
	if err != nil {
		return fail(err)
	}
	if !moved {
		return fail(fmt.Errorf("gitclient: the ready worktree %s was moved but is not at %s", from, to))
	}
	return nil
}

// SwitchToNewBranch creates BRANCH at BASEREF and checks it out in DIR, a ready
// worktree of the repository at REPODIR. `git switch -c` makes the branch as
// `worktree add -b` does, upstream included.
//
// A SWITCH THAT FAILS LEAVES NO BRANCH IT MADE. Git makes the branch before it
// moves HEAD, with the repository's hooks run between the two, so a switch
// killed there leaves a branch no worktree is on, which nobody could tell from
// one cut by hand afterwards. What stood is therefore read first, as an add's is
// (beforeAdd).
func (c *client) SwitchToNewBranch(ctx context.Context, repoDir, dir, branch, baseRef string) error {
	const operation = "daemon.gitclient.switch_to_new_branch"
	made, head, err := c.branchToMake(ctx, operation, dir, branch, baseRef)
	if err != nil {
		return err
	}
	if _, err := c.checkOut(ctx, operation, dir, checkingOut("switch", "-c", branch, baseRef)...); err != nil {
		return c.discardFailedSwitch(ctx, operation, added{repoDir: repoDir, worktreeDir: dir, branch: made, head: head}, err)
	}
	return nil
}

// discardFailedSwitch deletes the branch the switch that failed with CAUSE made,
// and answers CAUSE, joined with the deletion's own failure. The tree is its
// caller's to remove. Like discardFailedAdd it outlives CTX.
func (c *client) discardFailedSwitch(ctx context.Context, operation string, before added, cause error) error {
	ctx, cancel := clock.System{}.WithTimeout(context.WithoutCancel(ctx), cleanupBound)
	defer cancel()
	fields := dlog.Context{"dir": before.repoDir, "worktree_dir": before.worktreeDir, "branch": before.branch, "cause": cause.Error()}
	removed, err := c.discardBranch(ctx, before)
	fields["branch_removed"] = removed
	if err != nil {
		fields["cleanup_cause"] = err.Error()
		c.log.Global().Error(operation, "the branch a failed switch made could not be removed", fields)
		return errors.Join(cause, fmt.Errorf("gitclient: remove what the failed switch of %s made: %w", before.worktreeDir, err))
	}
	c.log.Global().Info(operation, "removed what a failed switch made", fields)
	return cause
}

// SwitchToBranch checks the EXISTING branch BRANCH out in DIR. `--no-guess`
// keeps git from making a branch of that name out of a remote's when it is
// gone, and git refuses one another worktree has checked out, both as `worktree
// add` does.
func (c *client) SwitchToBranch(ctx context.Context, dir, branch string) error {
	_, err := c.checkOut(ctx, "daemon.gitclient.switch_to_branch", dir, checkingOut("switch", "--no-guess", branch)...)
	return err
}

// ReadyWorktreeUntouched reports whether the ready worktree at DIR holds what
// git checked out and nothing else. IT COUNTS THE FILES GIT IGNORES, as IsClean
// does not: a build's or an install's output is somebody's too, and a worktree
// `worktree add` makes has none.
func (c *client) ReadyWorktreeUntouched(ctx context.Context, dir string) (bool, error) {
	return c.statusEmpty(ctx, "daemon.gitclient.ready_worktree_untouched", dir, "--ignored")
}

// WorktreeRegistered reports whether git holds a worktree at DIR, whether or not
// its directory stands, or the directory that one is in. Git and the daemon may
// spell one path differently, so the directories the two are in are compared by
// their canonical spelling, and their own names whatever their case: a missing
// one's case cannot be read off the disk, and git ignores it on a volume that
// does. Where case counts, a name in another case is answered as registered
// too, which costs its caller only a worktree made the ordinary way.
func (c *client) WorktreeRegistered(ctx context.Context, repoDir, dir string) (bool, error) {
	const operation = "daemon.gitclient.worktree_registered"
	fail := func(cause error) (bool, error) {
		c.log.Global().Error(operation, "could not tell whether git holds a worktree at a directory", dlog.Context{"dir": repoDir, "worktree_dir": dir, "cause": cause.Error()})
		return false, cause
	}
	parent, err := dirpath.Canonical(filepath.Dir(dir))
	if err != nil {
		return fail(err)
	}
	worktrees, err := c.ListWorktrees(ctx, repoDir)
	if err != nil {
		return false, err
	}
	for _, wt := range worktrees {
		if !strings.EqualFold(filepath.Base(wt.Dir), filepath.Base(dir)) {
			continue
		}
		in, err := dirpath.Canonical(filepath.Dir(wt.Dir))
		if err != nil {
			return fail(err)
		}
		if in == parent {
			return true, nil
		}
	}
	return false, nil
}

// OnBranch reports whether the worktree at DIR is on BRANCH. It asks for HEAD's
// own ref, since the short name `rev-parse --abbrev-ref` answers is another one
// when a tag has the branch's name.
func (c *client) OnBranch(ctx context.Context, dir, branch string) (bool, error) {
	const operation = "daemon.gitclient.on_branch"
	in, err := c.runRaw(ctx, operation, dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return false, err
	}
	if in.exitCode == 1 && in.stderr == "" {
		// HEAD is detached.
		return false, nil
	}
	if err := c.judge(operation, in); err != nil {
		return false, err
	}
	return strings.TrimSpace(in.stdout) == "refs/heads/"+branch, nil
}

// HandOverReadyWorktree makes the moved tree at DIR a workspace's like any
// other: it unlocks it, and attaches the directory to its log sinks as
// CreateWorktree does. The lock is git's documented `locked` file
// (gitrepository-layout), and `git worktree unlock` is its removal.
func (c *client) HandOverReadyWorktree(dir string) error {
	const operation = "daemon.gitclient.hand_over_ready_worktree"
	fail := func(cause error) error {
		c.forWorktree(dir).Error(operation, "the taken worktree could not be handed over", dlog.Context{"worktree_dir": dir, "cause": cause.Error()})
		return cause
	}
	admin, err := linkedAdminDir(dir)
	if err != nil {
		return fail(err)
	}
	if err := os.Remove(filepath.Join(admin, "locked")); err != nil {
		return fail(fmt.Errorf("gitclient: unlock the worktree at %s: %w", dir, err))
	}
	if err := c.log.AttachDir(dir); err != nil {
		return fail(fmt.Errorf("gitclient: attach the log sinks of %s: %w", dir, err))
	}
	return nil
}

// ReadyWorktreeAt reports whether the tree at DIR is the ready worktree ID,
// whose name git's admin directory keeps wherever the tree is moved.
func (c *client) ReadyWorktreeAt(dir, id string) (bool, error) {
	link, err := os.Lstat(filepath.Join(dir, ".git"))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gitclient: read the .git file of %s: %w", dir, err)
	}
	if link.IsDir() {
		// A repository of its own, and no linked worktree.
		return false, nil
	}
	admin, err := linkedAdminDir(dir)
	if err != nil {
		return false, err
	}
	return filepath.Base(admin) == id, nil
}

// FinishReadyWorktreeMove finishes, for a take that died, what stood between
// its move and its hand-over, for the tree at DIR: git's record of where the
// tree is (the admin directory's documented `gitdir` file), which `worktree
// move` writes only after its rename, and the lock. A tree already handed over
// is unlocked, and is left as it is.
func (c *client) FinishReadyWorktreeMove(dir string) error {
	const operation = "daemon.gitclient.finish_ready_worktree_move"
	fail := func(cause error) error {
		c.forWorktree(dir).Error(operation, "the move of a worktree whose take died could not be finished", dlog.Context{"worktree_dir": dir, "cause": cause.Error()})
		return cause
	}
	admin, err := linkedAdminDir(dir)
	if err != nil {
		return fail(err)
	}
	lock := filepath.Join(admin, "locked")
	locked, err := pathPresent(lock)
	if err != nil {
		return fail(err)
	}
	if !locked {
		return nil
	}
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(filepath.Join(dir, ".git")+"\n"), 0o644); err != nil {
		return fail(fmt.Errorf("gitclient: record where the worktree at %s is: %w", dir, err))
	}
	if err := os.Remove(lock); err != nil {
		return fail(fmt.Errorf("gitclient: unlock the worktree at %s: %w", dir, err))
	}
	return nil
}

// RemoveReadyWorktree removes the ready worktree at DIR and its registration,
// whatever state it is in: whole, half written by a git that was killed (which
// git leaves locked as "initializing"), registered with its directory gone, or
// never registered. The postcondition decides: nothing at DIR.
//
// A KILLED `worktree add` LEAVES ITS CHECKOUT WORKERS WRITING for a moment, so
// git's own delete can end on "Directory not empty" with the registration
// already gone. The directory is then removed here, and git is asked once more
// for a registration it may still hold.
//
// A REPOSITORY GIT NO LONGER READS AS ONE holds no registration to remove, so
// there too the tree is gone once its directory is.
func (c *client) RemoveReadyWorktree(ctx context.Context, repoDir, dir string) error {
	const operation = "daemon.gitclient.remove_ready_worktree"
	var last invocation
	for range 2 {
		in, err := c.runRaw(ctx, operation, repoDir, "worktree", "remove", "--force", "--force", dir)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(dir); err != nil {
			err = fmt.Errorf("gitclient: remove the ready worktree %s: %w", dir, err)
			c.log.Global().Error(operation, "a ready worktree's directory could not be removed", dlog.Context{"dir": repoDir, "worktree_dir": dir, "stderr": in.stderr, "cause": err.Error()})
			return err
		}
		if in.exitCode == 0 || strings.Contains(in.stderr, "is not a working tree") || strings.Contains(in.stderr, "not a git repository") {
			return nil
		}
		last = in
	}
	return c.judge(operation, last)
}

// linkedAdminDir reads the admin directory of the linked worktree at DIR from
// the `.git` file git writes in it ("gitdir: <path>").
func linkedAdminDir(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return "", fmt.Errorf("gitclient: read the .git file of %s: %w", dir, err)
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok {
		return "", fmt.Errorf("gitclient: the .git file of %s names no gitdir", dir)
	}
	// extensions.relativeWorktrees writes it relative to the tree.
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(dir, admin)
	}
	return admin, nil
}
