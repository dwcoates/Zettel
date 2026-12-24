package gitclient

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"zettel/daemon/internal/dlog"
)

// This file answers whether a rebase may be worked out in the object database
// (replay.go) with exactly the result `git rebase` would have: the installed
// git, the settings, the hooks and the attributes a real rebase would obey.
// Every "no" is a ReplayReason, and the rebase then runs as `git rebase` runs
// it, from the start.

// ReplayReason is why a rebase was not worked out in the object database.
type ReplayReason string

const (
	// ReplayGitTooOld: the installed git's `merge-tree` lacks what the replay
	// needs (replayGit).
	ReplayGitTooOld ReplayReason = "git_too_old"
	// ReplayGitUnread: the installed git's version could not be read, which is
	// recorded at ERROR.
	ReplayGitUnread ReplayReason = "git_unread"
	// ReplaySetting: git's configuration holds a setting only `git rebase`
	// obeys (replaySettings).
	ReplaySetting ReplayReason = "setting"
	// ReplayHook: the repository has a hook `git rebase` runs (rebaseHooks).
	ReplayHook ReplayReason = "hook"
	// ReplayAttributes: the branch and the tip differ in a .gitattributes, or
	// a replayed commit changes one, so the merge's rules would change on the
	// way.
	ReplayAttributes ReplayReason = "attributes"
	// ReplayUnusualCommit: a commit `git rebase` would not simply copy
	// (readPick, commitBody).
	ReplayUnusualCommit ReplayReason = "unusual_commit"
	// ReplayConflict: a commit conflicts, and a session resolves it in the
	// rebase git leaves standing.
	ReplayConflict ReplayReason = "conflict"
	// ReplayMoveRefused: git refused to move the branch and its worktree to
	// the replayed commits and the branch stands where it was: over
	// uncommitted changes, an untracked file, or anything else that stops a
	// `git rebase`, such as a lock another git holds. `git rebase` then gives
	// its own refusal, or does the rebase when what stopped the move is gone.
	ReplayMoveRefused ReplayReason = "move_refused"
)

// ReplayReasons is every ReplayReason, the values a count by reason can take.
var ReplayReasons = []ReplayReason{ReplayGitTooOld, ReplayGitUnread, ReplaySetting, ReplayHook,
	ReplayAttributes, ReplayUnusualCommit, ReplayConflict, ReplayMoveRefused}

// gitVersion is an installed git's version, as far as this package judges it.
type gitVersion struct {
	major, minor int
}

// replayGit is the oldest git a replay runs on: `merge-tree --stdin` with a
// base of its own is new in 2.40, and trees rather than commits as what it
// merges in 2.45.
var replayGit = gitVersion{major: 2, minor: 45}

// before reports whether V is older than THAN.
func (v gitVersion) before(than gitVersion) bool {
	return v.major < than.major || v.major == than.major && v.minor < than.minor
}

// versionPattern is what `git version` opens with, whatever a vendor adds
// after it ("git version 2.39.5 (Apple Git-154)").
var versionPattern = regexp.MustCompile(`^git version (\d+)\.(\d+)`)

// installedGit holds the version of the installed git once it was read: a
// daemon runs one git for its life. A read that failed is not kept, so the
// next one asks again.
type installedGit struct {
	mu      sync.Mutex
	version *gitVersion
}

// gitVersion answers the installed git's version, asked for in DIR the first
// time only. An answer that states no version is recorded at ERROR, as git's
// own failure to answer is.
func (c *client) gitVersion(ctx context.Context, dir string) (gitVersion, error) {
	const operation = "daemon.gitclient.git_version"
	c.installed.mu.Lock()
	defer c.installed.mu.Unlock()
	if c.installed.version != nil {
		return *c.installed.version, nil
	}
	out, err := c.run(ctx, operation, dir, "version")
	if err != nil {
		return gitVersion{}, err
	}
	stated := versionPattern.FindStringSubmatch(out)
	if stated == nil {
		c.log.Global().Error(operation, "git's version cannot be read from its answer", dlog.Context{"dir": dir, "answer": out})
		return gitVersion{}, fmt.Errorf("gitclient: git states no version: %q", out)
	}
	// The pattern leaves digits alone; a number too large to hold is refused.
	major, majorErr := strconv.Atoi(stated[1])
	minor, minorErr := strconv.Atoi(stated[2])
	if err := errors.Join(majorErr, minorErr); err != nil {
		c.log.Global().Error(operation, "git's version is no number this can hold", dlog.Context{"dir": dir, "answer": out, "cause": err.Error()})
		return gitVersion{}, fmt.Errorf("gitclient: git's version %q: %w", out, err)
	}
	c.installed.version = &gitVersion{major: major, minor: minor}
	return *c.installed.version, nil
}

// replaySettings maps each setting `git rebase` obeys and a replay does not to
// whether a VALUE of it changes what a rebase does. Read in the source of git
// 2.45.1 (sequencer.c, builtin/rebase.c); every other setting a merge obeys
// (rename detection and its limits, directory renames, renormalize) is read by
// `merge-tree` and by a rebase through one function (init_merge_options), and
// neither reads diff.algorithm.
//
//   - commit.gpgSign signs every replayed commit.
//   - commit.cleanup rewrites every message.
//   - i18n.commitEncoding re-encodes every commit.
//   - pull.twohead names another merge strategy.
//   - notes.rewriteRef copies a commit's notes to its replacement.
//   - attr.tree reads attributes from a tree that may move with HEAD.
//   - rebase.autoStash rebases a worktree with uncommitted changes.
//   - rebase.missingCommitsCheck judges the todo list.
//   - submodule.recurse moves the submodules with the worktree.
//   - merge.default and merge.<driver>.driver run a merge driver of the
//     user's, which is handed other labels and can read the worktree.
//   - hook.<name>.* are hooks a newer git reads from its settings.
var replaySettings = []struct {
	key     *regexp.Regexp
	changes func(value string) bool
}{
	{regexp.MustCompile(`^commit\.gpgsign$`), isTrue},
	{regexp.MustCompile(`^i18n\.commitencoding$`), func(v string) bool {
		return !strings.EqualFold(v, "utf-8") && !strings.EqualFold(v, "utf8")
	}},
	{regexp.MustCompile(`^rebase\.autostash$`), isTrue},
	{regexp.MustCompile(`^rebase\.missingcommitscheck$`), func(v string) bool { return !strings.EqualFold(v, "ignore") }},
	{regexp.MustCompile(`^submodule\.recurse$`), isTrue},
	{regexp.MustCompile(`^(commit\.cleanup|pull\.twohead|notes\.rewriteref|attr\.tree|merge\.default|merge\..*\.driver|hook\..*)$`),
		func(string) bool { return true }},
}

// isTrue reports whether a boolean setting's VALUE is anything but false, by
// git's own words for false. A setting with no value is true, and
// changedSetting reads one as "true".
func isTrue(value string) bool {
	return !slices.Contains([]string{"", "0", "false", "no", "off"}, strings.ToLower(value))
}

// settingsPattern asks git for every setting of replaySettings at once.
func settingsPattern() string {
	keys := make([]string, len(replaySettings))
	for i, s := range replaySettings {
		keys[i] = strings.TrimSuffix(strings.TrimPrefix(s.key.String(), "^"), "$")
	}
	return "^(" + strings.Join(keys, "|") + ")$"
}

// rewriteNotesEnv is git's own binding for notes.rewriteRef.
const rewriteNotesEnv = "GIT_NOTES_REWRITE_REF"

// changedSetting names the setting under which `git rebase` would do what a
// replay does not, empty when there is none. All are read by one git process.
func (c *client) changedSetting(ctx context.Context, dir string) (string, error) {
	const operation = "daemon.gitclient.replay_settings"
	if os.Getenv(rewriteNotesEnv) != "" {
		return rewriteNotesEnv, nil
	}
	in, err := c.runRaw(ctx, operation, dir, "config", "-z", "--get-regexp", settingsPattern())
	if err != nil {
		return "", err
	}
	// Exit 1 with nothing said is git's answer that none is set.
	if in.exitCode == 1 && in.stdout == "" && in.stderr == "" {
		return "", nil
	}
	if err := c.judge(operation, in); err != nil {
		return "", err
	}
	// THE LAST VALUE OF A KEY IS THE ONE THAT HOLDS, as git reads one.
	values := map[string]string{}
	var order []string
	for _, entry := range strings.Split(strings.TrimSuffix(in.stdout, "\x00"), "\x00") {
		key, value, valued := strings.Cut(entry, "\n")
		if !valued {
			value = "true"
		}
		if _, seen := values[key]; !seen {
			order = append(order, key)
		}
		values[key] = value
	}
	for _, key := range order {
		known := false
		for _, s := range replaySettings {
			if !s.key.MatchString(key) {
				continue
			}
			known = true
			if s.changes(values[key]) {
				return key + "=" + values[key], nil
			}
		}
		if !known {
			return "", c.unreadable(operation, dir, fmt.Errorf("gitclient: git answered the setting %q, which was not asked for", key))
		}
	}
	return "", nil
}

// rebaseHooks are the hooks `git rebase` runs and a replay does not. The
// reference-transaction hook is not one of them: the replay's one move of the
// branch runs it as any move does.
var rebaseHooks = []string{"pre-rebase", "post-checkout", "prepare-commit-msg", "post-commit", "post-rewrite", "post-index-change"}

// standingHook names the first of rebaseHooks the repository has, empty when
// it has none.
func (c *client) standingHook(ctx context.Context, dir string) (string, error) {
	const operation = "daemon.gitclient.replay_hooks"
	hooks, err := c.gitPath(ctx, operation, dir, "hooks")
	if err != nil {
		return "", err
	}
	for _, name := range rebaseHooks {
		path := filepath.Join(hooks, name)
		_, err := os.Stat(path)
		// A hooks path that is no directory, such as /dev/null, holds none.
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			c.log.Global().Error(operation, "could not tell whether the repository has a hook a rebase runs", dlog.Context{"dir": dir, "path": path, "cause": err.Error()})
			return "", fmt.Errorf("gitclient: reading whether the hook %s stands: %w", path, err)
		}
		return name, nil
	}
	return "", nil
}

// attributesDiffer reports whether a .gitattributes differs between the trees
// HEAD and ONTO, or is changed by one of PICKS.
//
// A merge reads its attributes from the worktree's files, which a real rebase
// moves with every commit. When none of these commits touches one, the files
// in the worktree now are the ones every step of the real rebase would read,
// untracked ones included.
func (c *client) attributesDiffer(ctx context.Context, dir, head, onto string, picks []replayPick) (bool, error) {
	var input strings.Builder
	input.WriteString(head + " " + onto + "\n")
	for _, p := range picks {
		input.WriteString(p.commit + "\n")
	}
	out, err := c.runWithInput(ctx, "daemon.gitclient.replay_attributes", dir, nil, input.String(),
		"diff-tree", "--stdin", "-r", "--name-only", "--", ":(glob,icase)**/"+attributesFile)
	if err != nil {
		return false, err
	}
	// It prints the ids of what it compared and the paths that differ, and
	// only such a path can hold the name.
	return strings.Contains(strings.ToLower(out), attributesFile), nil
}

// attributesFile is the file git reads a directory's attributes from.
const attributesFile = ".gitattributes"
