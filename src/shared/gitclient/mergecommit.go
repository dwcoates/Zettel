package gitclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"zettel/daemon/internal/dlog"
)

// MergeCommit is a merge of Head into Base where Head already descends from
// Base, so the merged tree is Head's own.
type MergeCommit struct {
	// Dir is a worktree of the repository with Head checked out: every git
	// here runs in it, and so does a merge hook the repository configures.
	Dir string
	// Base is the first parent: the tip the merge lands on.
	Base string
	// Head is the second parent, whose tree the commit records.
	Head string
	// Message is the commit's message.
	Message string
}

// NotDescendedError is a merge commit refused because its Base is not an
// ancestor of its Head: Head's tree would undo what Base holds and Head does
// not, so it is not the tree of their merge.
type NotDescendedError struct {
	Base, Head string
}

func (e *NotDescendedError) Error() string {
	return fmt.Sprintf("gitclient: %s does not descend from %s, so its tree is not the tree of their merge", e.Head, e.Base)
}

// The hooks `git merge` runs while it makes a merge commit, in its order.
const (
	hookPreMergeCommit   = "pre-merge-commit"
	hookPrepareCommitMsg = "prepare-commit-msg"
	hookCommitMsg        = "commit-msg"
)

// The settings `git merge` reads that `commit-tree` does not, lowercase as
// git prints a key.
const (
	keySignCommits      = "commit.gpgsign"
	keyVerifySignatures = "merge.verifysignatures"
)

// CommitMerge records MERGE as a commit and answers its full sha. It writes
// objects only: no worktree is made or checked out, and no ref or index
// moves, so nothing carries the commit until a ref is moved to it.
//
// BASE MUST BE AN ANCESTOR OF HEAD, which is what makes Head's tree the
// merge's tree. It is asked of git first, and a Head that does not descend
// from Base is a *NotDescendedError with no commit made.
//
// IT KEEPS WHAT `git merge --no-ff` DOES FOR THE REPOSITORY and `commit-tree`
// leaves out: commit.gpgSign signs the commit, merge.verifySignatures refuses
// a Head with no good signature, and the pre-merge-commit, prepare-commit-msg
// and commit-msg hooks run, the last two free to rewrite the message, whose
// ends alone are trimmed (commit.cleanup is not read). post-merge is not run
// here: the fast-forward that lands the commit runs it in the target.
// merge.log is not read: the message is the caller's.
//
// ONE DIFFERENCE IS THE HOOKS' SURROUNDINGS. `git merge` in a scratch checkout
// ran them there, detached, with the merge staged; here they run in merge.Dir,
// on its branch, with nothing staged and no merge in progress. So a
// pre-merge-commit that reads the staged files sees none, and a hook sees the
// branch's name. The tree is Head's whatever a hook stages, because that is
// the tree the caller tested.
//
// A HOOK IS A FILE of the repository's hooks directory, the one kind the
// installed git (2.45) knows: one that a later git let its config define would
// not be run here.
//
// NO MERGE DRIVER AND NO CONFLICT CAN ARISE, under `git merge` either: the
// merge base is Base itself, so every path is taken from Head.
func (c *client) CommitMerge(ctx context.Context, merge MergeCommit) (string, error) {
	const operation = "daemon.gitclient.commit_merge"

	fields := dlog.Context{"dir": merge.Dir, dlog.KeyWorkspaceDir: merge.Dir, "base": merge.Base, "head": merge.Head}
	descends, err := c.IsAncestor(ctx, merge.Dir, merge.Base, merge.Head)
	if err != nil {
		return "", err
	}
	if !descends {
		err := &NotDescendedError{Base: merge.Base, Head: merge.Head}
		c.log.Global().Error(operation, "the merge's head does not descend from its base; no merge commit is made", dlog.Merge(fields, dlog.Context{"error": err.Error()}))
		return "", err
	}
	settings, err := c.mergeSettings(ctx, operation, merge.Dir)
	if err != nil {
		return "", err
	}
	if settings[keyVerifySignatures] {
		if err := c.verifyMergedHead(ctx, operation, merge); err != nil {
			return "", err
		}
	}
	hooks, err := c.mergeHooks(ctx, operation, merge.Dir)
	if err != nil {
		return "", err
	}
	message, err := c.runMergeHooks(ctx, operation, merge, hooks)
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree"}
	if settings[keySignCommits] {
		args = append(args, "-S")
	}
	args = append(args, "-p", merge.Base, "-p", merge.Head, "-m", message, merge.Head+"^{tree}")
	sha, err := c.run(ctx, operation, merge.Dir, args...)
	if err != nil {
		return "", err
	}
	c.log.Global().Debug(operation, "the merge commit was made of the head's own tree", dlog.Merge(fields, dlog.Context{
		"sha": sha, "signed": settings[keySignCommits], "hooks": hooks}))
	return sha, nil
}

// mergeSettings reads the settings CommitMerge keeps for the repository at
// DIR, each false when unset. `config --get-regexp` exits 1 when none is set,
// which is an answer.
func (c *client) mergeSettings(ctx context.Context, operation, dir string) (map[string]bool, error) {
	in, err := c.runRaw(ctx, operation, dir, "config", "--type=bool", "--get-regexp", `^(commit\.gpgsign|merge\.verifysignatures)$`)
	if err != nil {
		return nil, err
	}
	settings := map[string]bool{}
	if in.exitCode == 1 {
		return settings, nil
	}
	if err := c.judge(operation, in); err != nil {
		return nil, err
	}
	// A KEY SET IN SEVERAL FILES IS PRINTED ONCE FOR EACH, the one that
	// counts last.
	for _, line := range strings.Split(strings.TrimSpace(in.stdout), "\n") {
		key, value, ok := strings.Cut(line, " ")
		if !ok || (value != "true" && value != "false") {
			c.log.Global().Error(operation, "git printed a setting that is no yes or no", in.logContext())
			return nil, fmt.Errorf("gitclient: read the merge settings of %s: %q is no boolean setting", dir, line)
		}
		settings[key] = value == "true"
	}
	return settings, nil
}

// verifyMergedHead refuses a MERGE whose Head has no good signature by a key
// trusted as `git merge` requires: marginally at least, unless
// gpg.minTrustLevel names another level. `verify-commit` alone takes a good
// signature by an untrusted key.
func (c *client) verifyMergedHead(ctx context.Context, operation string, merge MergeCommit) error {
	in, err := c.runRaw(ctx, operation, merge.Dir, "config", "--get", "gpg.minTrustLevel")
	if err != nil {
		return err
	}
	verify := []string{"verify-commit", merge.Head}
	if in.exitCode == 1 {
		verify = append([]string{"-c", "gpg.minTrustLevel=marginal"}, verify...)
	} else if err := c.judge(operation, in); err != nil {
		return err
	}
	_, err = c.run(ctx, operation, merge.Dir, verify...)
	return err
}

// mergeHooks answers which of `git merge`'s commit hooks the repository at
// DIR has, in the order git runs them. Git names the files, since
// core.hooksPath moves them.
func (c *client) mergeHooks(ctx context.Context, operation, dir string) ([]string, error) {
	names := []string{hookPreMergeCommit, hookPrepareCommitMsg, hookCommitMsg}
	args := []string{"rev-parse"}
	for _, name := range names {
		args = append(args, "--git-path", "hooks/"+name)
	}
	out, err := c.run(ctx, operation, dir, args...)
	if err != nil {
		return nil, err
	}
	paths := strings.Split(out, "\n")
	if len(paths) != len(names) {
		err := fmt.Errorf("gitclient: git named %d hook paths in %s, want %d: %q", len(paths), dir, len(names), out)
		c.log.Global().Error(operation, "git did not name every merge hook's path", dlog.Context{"dir": dir, "stdout": out, "error": err.Error()})
		return nil, err
	}
	var present []string
	for i, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		switch _, err := os.Stat(path); {
		case err == nil:
			present = append(present, names[i])
		case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
			// ABSENT, as git reads it. A path through a file is how hooks are
			// turned off: core.hooksPath=/dev/null names /dev/null/commit-msg.
		default:
			c.log.Global().Error(operation, "a merge hook could not be looked for; no merge commit is made", dlog.Context{"dir": dir, "hook": names[i], "path": path, "error": err.Error()})
			return nil, fmt.Errorf("gitclient: look for the %s hook of %s: %w", names[i], dir, err)
		}
	}
	return present, nil
}

// runMergeHooks runs HOOKS for MERGE as `git merge` runs them and answers the
// message they leave, which is MERGE's own when none may rewrite it. A hook
// that fails refuses the merge. `git hook run` skips a hook that is not
// executable, as git does.
func (c *client) runMergeHooks(ctx context.Context, operation string, merge MergeCommit, hooks []string) (string, error) {
	if len(hooks) == 0 {
		return merge.Message, nil
	}
	fail := func(what string, err error) (string, error) {
		c.log.Global().Error(operation, "the message of a merge commit could not be handed to its hooks", dlog.Context{
			"dir": merge.Dir, "step": what, "error": err.Error()})
		return "", fmt.Errorf("gitclient: %s for the merge hooks of %s: %w", what, merge.Dir, err)
	}
	scratch, err := os.MkdirTemp("", "zettel-merge-message-")
	if err != nil {
		return fail("make a directory", err)
	}
	defer func() {
		if err := os.RemoveAll(scratch); err != nil {
			c.log.Global().Error(operation, "a merge message's directory could not be removed", dlog.Context{
				"dir": merge.Dir, "scratch": scratch, "error": err.Error()})
		}
	}()
	path := filepath.Join(scratch, "MERGE_MSG")
	if err := os.WriteFile(path, []byte(merge.Message+"\n"), 0o600); err != nil {
		return fail("write the message", err)
	}
	for _, hook := range hooks {
		args := []string{"hook", "run", "--ignore-missing", hook}
		switch hook {
		case hookPrepareCommitMsg:
			args = append(args, "--", path, "merge")
		case hookCommitMsg:
			args = append(args, "--", path)
		}
		// NO EDITOR IS OPENED: git says so to its commit hooks this way.
		if _, err := c.runWithEnv(ctx, operation, merge.Dir, []string{"GIT_EDITOR=:"}, args...); err != nil {
			return "", err
		}
	}
	written, err := os.ReadFile(path)
	if err != nil {
		return fail("read the message back", err)
	}
	message := strings.TrimSpace(string(written))
	if message == "" {
		return fail("read the message back", errors.New("the hooks left the message empty"))
	}
	return message, nil
}
