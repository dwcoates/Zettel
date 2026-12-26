package gitclient

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/outputtext"
)

// This file is the merge queue's CLEAN REBASE: every commit is replayed in
// git's object database, with no worktree in it, and the branch and its
// worktree move once, at the end.
//
// WHY. `git rebase` writes the worktree once per commit, and runs every hook a
// moved ref runs once per commit, so ten commits took 23 seconds on a loaded
// host. Nothing between the first commit and the last is ever read.
//
// THE RESULT IS THE ONE `git rebase` WOULD HAVE, commit for commit: the same
// trees (both merge with merge-ort, against each commit's own parent), order,
// messages and authors, the committer git itself names, a commit that becomes
// empty dropped and one empty from the start kept, and a commit already
// standing where it belongs kept as it is. Whatever only a real rebase does is
// a ReplayReason, and any commit that conflicts sends the whole rebase to
// StartRebase from the start, where a session resolves it.
//
// NOTHING IS MOVED UNTIL MoveToReplay. A stop before it leaves the branch where
// it was, with some objects no ref names; a stop after it is a finished rebase.

// Replay is a rebase worked out in the object database.
type Replay struct {
	// Head is the commit the branch stood at before its commits were listed.
	Head string
	// Replayed is the commit the branch belongs at, empty when Refused.
	Replayed string
	// Batches is how many `merge-tree` processes worked the trees out.
	Batches int
	// Refused is why the rebase must run as `git rebase` instead, empty when
	// it was worked out, and Detail says what it was refused over.
	Refused ReplayReason
	Detail  string
}

// refuse answers R refused for REASON over DETAIL.
func (r Replay) refuse(reason ReplayReason, detail string) Replay {
	r.Replayed, r.Refused, r.Detail = "", reason, detail
	return r
}

// ErrBranchMoved is what ReplayCommits, MoveToReplay and StartRebase answer when the branch
// no longer stands where its caller read it before it listed the commits. The
// branch is left as it is.
var ErrBranchMoved = errors.New("gitclient: the branch moved while its rebase was worked out, so it is left where it stands")

// movedFrom is the ErrBranchMoved of a branch that stands at AT, not at HEAD.
func movedFrom(head, at string) error {
	return fmt.Errorf("%w: it stands at %s, not at %s", ErrBranchMoved, at, head)
}

// replayPick is one commit to replay.
type replayPick struct {
	commit, tree string
	// parent and parentTree are the commit's one parent and its tree.
	parent, parentTree string
	// author is the author line and message the message, both as the commit
	// holds them.
	author, message string
}

// ReplayCommits works out commits, in order, replayed onto onto, moving
// nothing. commits are the branch's own, up to head, the commit it stood at
// before they were listed; an empty list is refused, as StartRebase refuses
// one.
//
// A COMMIT MADE SINCE IS NEVER DROPPED: it is in no list a caller read before
// it, so a branch that stands anywhere but at head fails as ErrBranchMoved.
//
// The processes it starts do not grow with the commits: one each for the
// settings, the hooks' directory, the commits, the attributes, the committer
// and the writing, and as many `merge-tree` batches as settleTrees takes,
// which is two when every guess holds. `git version` runs once per daemon.
func (c *client) ReplayCommits(ctx context.Context, dir, onto string, commits []string, head string) (Replay, error) {
	const operation = "daemon.gitclient.replay"
	if len(commits) == 0 {
		c.log.Global().Error(operation, "refused a replay with no commits", dlog.Context{"dir": dir, "onto": onto})
		return Replay{}, fmt.Errorf("gitclient: a replay onto %s in %s was asked for no commits", onto, dir)
	}
	installed, err := c.gitVersion(ctx, dir)
	if err != nil {
		if IsCancelled(err) {
			return Replay{}, err
		}
		return Replay{}.refuse(ReplayGitUnread, err.Error()), nil
	}
	if installed.before(replayGit) {
		return Replay{}.refuse(ReplayGitTooOld, fmt.Sprintf("git %d.%d", installed.major, installed.minor)), nil
	}
	setting, err := c.changedSetting(ctx, dir)
	if err != nil {
		return Replay{}, err
	}
	if setting != "" {
		return Replay{}.refuse(ReplaySetting, setting), nil
	}
	hook, err := c.standingHook(ctx, dir)
	if err != nil {
		return Replay{}, err
	}
	if hook != "" {
		return Replay{}.refuse(ReplayHook, hook), nil
	}

	read, err := c.readPicks(ctx, dir, onto, commits)
	if err != nil {
		return Replay{}, err
	}
	if read.head.id != head {
		c.log.Global().Error(operation, "the branch moved before its rebase was worked out; it is left where it stands", dlog.Context{"dir": dir, "onto": onto, "head": read.head.id, "listed_from": head})
		return Replay{}, movedFrom(head, read.head.id)
	}
	replay := Replay{Head: head}
	if read.unusual != "" {
		return replay.refuse(ReplayUnusualCommit, read.unusual), nil
	}
	differ, err := c.attributesDiffer(ctx, dir, read.head.tree, read.onto.tree, read.picks)
	if err != nil {
		return Replay{}, err
	}
	if differ {
		return replay.refuse(ReplayAttributes, attributesFile), nil
	}

	merged, err := settleTrees(read.onto.tree, read.picks, func(merges []treeMerge) ([]mergedTree, error) {
		return c.mergeTrees(ctx, dir, merges)
	})
	if err != nil {
		var failure *Error
		if !errors.As(err, &failure) && !IsCancelled(err) {
			c.log.Global().Error(operation, "the replayed trees could not be worked out", dlog.Context{"dir": dir, "onto": onto, "commits": len(commits), "cause": err.Error()})
		}
		return Replay{}, err
	}
	replay.Batches = merged.batches
	if merged.conflict {
		at, paths := read.picks[len(merged.trees)].commit, "git named no path"
		if len(merged.conflicted) > 0 {
			paths = strings.Join(merged.conflicted, ", ")
		}
		return replay.refuse(ReplayConflict, at+": "+paths), nil
	}

	committer, err := c.run(ctx, "daemon.gitclient.replay_committer", dir, "var", "GIT_COMMITTER_IDENT")
	if err != nil {
		return Replay{}, err
	}
	built := buildReplay(read.onto, read.picks, merged.trees, committer)
	if built.unusual != "" {
		return replay.refuse(ReplayUnusualCommit, built.unusual), nil
	}
	if err := c.writeCommits(ctx, dir, built.commits); err != nil {
		return Replay{}, err
	}
	replay.Replayed = built.head
	return replay, nil
}

// readCommits is what one read of the object database answered of a replay.
type readCommits struct {
	head, onto commitObject
	picks      []replayPick
	// unusual names the first commit a replay does not copy, and why; the
	// picks are then incomplete.
	unusual string
}

// commitObject is one commit as git stores it.
type commitObject struct {
	id, tree string
	parents  []string
	author   string
	// encoded reports a header naming an encoding other than git's default.
	encoded bool
	message string
}

// readPicks reads HEAD, onto and every commit to replay with its parent, in
// one git process.
func (c *client) readPicks(ctx context.Context, dir, onto string, commits []string) (readCommits, error) {
	const operation = "daemon.gitclient.replay_read_commits"
	asked := []string{"HEAD", onto + "^{commit}"}
	for _, sha := range commits {
		asked = append(asked, sha, sha+"^")
	}
	out, err := c.runWithInput(ctx, operation, dir, nil, strings.Join(asked, "\n")+"\n", "cat-file", "--batch")
	if err != nil {
		return readCommits{}, err
	}
	objects, err := parseCommitObjects(out, asked)
	if err != nil {
		return readCommits{}, c.unreadable(operation, dir, err)
	}
	read := readCommits{}
	for i, object := range objects[:2] {
		if object == nil {
			return readCommits{}, c.unreadable(operation, dir, fmt.Errorf("gitclient: git holds no commit %s", asked[i]))
		}
	}
	read.head, read.onto = *objects[0], *objects[1]
	for i, sha := range commits {
		commit, parent := objects[2+2*i], objects[3+2*i]
		if commit == nil {
			return readCommits{}, c.unreadable(operation, dir, fmt.Errorf("gitclient: git holds no commit %s", sha))
		}
		pick, unusual := readPick(*commit, parent)
		if unusual != "" {
			read.unusual = commit.id + ": " + unusual
			return read, nil
		}
		read.picks = append(read.picks, pick)
	}
	return read, nil
}

// authorPattern is an author line git's own check of a new commit accepts
// (fsck.c, fsck_ident). A rebase copies any line as it stands; the check
// refuses to store a malformed one.
var authorPattern = regexp.MustCompile(`^author [^<>]* <[^<>]*> (0|[1-9][0-9]{0,11}) [+-][0-9]{4}$`)

// readPick answers COMMIT, whose parent is PARENT, as a commit to replay, or
// why a rebase would do more than copy it.
func readPick(commit commitObject, parent *commitObject) (pick replayPick, unusual string) {
	switch {
	case len(commit.parents) != 1 || parent == nil:
		return replayPick{}, fmt.Sprintf("it has %d parents", len(commit.parents))
	case commit.encoded:
		return replayPick{}, "its message is in another encoding, which a rebase converts"
	case !authorPattern.MatchString(commit.author):
		return replayPick{}, "git would refuse to store its author line again"
	}
	// A rebase skips the blank lines a message opens with, and stops on an
	// empty message.
	if first, _, _ := strings.Cut(commit.message, "\n"); strings.TrimSpace(first) == "" {
		return replayPick{}, "its message opens on a blank line"
	}
	return replayPick{commit: commit.id, tree: commit.tree, parent: parent.id, parentTree: parent.tree,
		author: commit.author, message: commit.message}, ""
}

// parseCommitObjects reads what `cat-file --batch` answered to ASKED, in
// order: `<id> commit <size>`, the object, and a newline each, or `<asked>
// missing`, which is nil here.
func parseCommitObjects(out string, asked []string) ([]*commitObject, error) {
	objects := make([]*commitObject, 0, len(asked))
	for _, name := range asked {
		header, rest, whole := strings.Cut(out, "\n")
		if !whole {
			return nil, fmt.Errorf("gitclient: cat-file's answer ends before %s", name)
		}
		if header == name+" missing" {
			objects, out = append(objects, nil), rest
			continue
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || !isObjectID(fields[0]) || fields[1] != "commit" {
			return nil, fmt.Errorf("gitclient: cat-file answered %q for the commit %s", header, name)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("gitclient: cat-file's answer for %s is not the %s bytes it states", name, fields[2])
		}
		object, err := parseCommitObject(fields[0], rest[:size])
		if err != nil {
			return nil, err
		}
		objects, out = append(objects, &object), rest[size+1:]
	}
	if out != "" {
		return nil, fmt.Errorf("gitclient: cat-file answered more than was asked: %q", outputtext.End(out, quotedBytes))
	}
	return objects, nil
}

// parseCommitObject reads the commit ID, whose stored bytes are RAW: header
// lines, a blank line, and the message. A header's continuation lines open
// with a space.
func parseCommitObject(id, raw string) (commitObject, error) {
	header, message, _ := strings.Cut(raw, "\n\n")
	object := commitObject{id: id, message: message}
	for line := range strings.SplitSeq(strings.TrimSuffix(header, "\n"), "\n") {
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "tree":
			object.tree = value
		case "parent":
			object.parents = append(object.parents, value)
		case "author":
			object.author = line
		case "encoding":
			object.encoded = true
		}
	}
	if !isObjectID(object.tree) {
		return commitObject{}, fmt.Errorf("gitclient: the commit %s names no tree", id)
	}
	return object, nil
}

// objectIDPattern is an object's full id, SHA-1 or SHA-256.
var objectIDPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func isObjectID(s string) bool { return objectIDPattern.MatchString(s) }

// newCommit is one commit a replay makes: its stored bytes and the id they
// have.
type newCommit struct {
	id, body string
}

// builtReplay is a replay's commits, made but not yet stored.
type builtReplay struct {
	// head is the last commit standing on the tip: a new one, one kept as it
	// is, or the tip itself when every commit was dropped.
	head    string
	commits []newCommit
	// unusual names the commit a replay cannot make as a rebase would, and
	// why.
	unusual string
}

// buildReplay makes the commits of PICKS, whose replayed trees are TREES, on
// top of ONTO, as `git rebase --empty=drop` makes them (sequencer.c,
// do_pick_commit).
func buildReplay(onto commitObject, picks []replayPick, trees []string, committer string) builtReplay {
	built := builtReplay{head: onto.id}
	headTree := onto.tree
	for i, p := range picks {
		if p.parent == built.head {
			// It stands where it belongs already.
			built.head, headTree = p.commit, p.tree
			continue
		}
		if trees[i] == headTree && p.tree != p.parentTree {
			// It became empty: the tip holds its change. A commit empty from
			// the start is kept.
			continue
		}
		body, unusual := commitBody(trees[i], built.head, p, committer)
		if unusual != "" {
			return builtReplay{unusual: p.commit + ": " + unusual}
		}
		commit := newCommit{id: commitID(body, len(onto.id)), body: body}
		built.commits = append(built.commits, commit)
		built.head, headTree = commit.id, trees[i]
	}
	return built
}

// commitBody is the stored form of P replayed onto PARENT with TREE: the
// author line and the message as they were, a new committer, and none of the
// original's other headers, a signature of the original's bytes among them. It
// answers why instead when git would alter or refuse the text.
func commitBody(tree, parent string, p replayPick, committer string) (body, unusual string) {
	body = "tree " + tree + "\nparent " + parent + "\n" + p.author + "\ncommitter " + committer + "\n\n" + p.message
	if strings.Contains(body, "\x00") {
		return "", "it holds a NUL byte"
	}
	// git rewrites a commit whose bytes are not UTF-8 by its own test, which
	// refuses Unicode's noncharacters too (commit.c, find_invalid_utf8).
	if !utf8.ValidString(body) || strings.ContainsFunc(body, isNoncharacter) {
		return "", "it is not UTF-8 by git's own test"
	}
	return body, ""
}

// isNoncharacter reports whether R is one of Unicode's noncharacters.
func isNoncharacter(r rune) bool {
	return r >= 0xfdd0 && r <= 0xfdef || r&0xfffe == 0xfffe
}

// commitID is the id of the commit whose stored bytes are BODY, in the object
// format whose ids are LENGTH hexadecimal digits.
func commitID(body string, length int) string {
	object := []byte("commit " + strconv.Itoa(len(body)) + "\x00" + body)
	if length == sha256.Size*2 {
		sum := sha256.Sum256(object)
		return hex.EncodeToString(sum[:])
	}
	sum := sha1.Sum(object)
	return hex.EncodeToString(sum[:])
}

// writeCommits stores COMMITS in one git process, which reads each from a file
// of its own, and holds the ids git answers against the ones they were built
// with: every commit names the one before it by its id.
func (c *client) writeCommits(ctx context.Context, dir string, commits []newCommit) error {
	const operation = "daemon.gitclient.replay_write_commits"
	if len(commits) == 0 {
		return nil
	}
	files, err := os.MkdirTemp("", "zettel-replay-*")
	if err != nil {
		return c.unwritable(dir, err)
	}
	defer func() {
		if err := os.RemoveAll(files); err != nil {
			c.log.Global().Error(operation, "could not remove the replayed commits' files", dlog.Context{"dir": dir, "files": files, "cause": err.Error()})
		}
	}()
	var paths strings.Builder
	want := make([]string, len(commits))
	for i, commit := range commits {
		path := filepath.Join(files, strconv.Itoa(i))
		if err := os.WriteFile(path, []byte(commit.body), 0o600); err != nil {
			return c.unwritable(dir, err)
		}
		paths.WriteString(path + "\n")
		want[i] = commit.id
	}
	out, err := c.runWithInput(ctx, operation, dir, nil, paths.String(), "hash-object", "-t", "commit", "-w", "--no-filters", "--stdin-paths")
	if err != nil {
		return err
	}
	if out != strings.Join(want, "\n")+"\n" {
		return c.unreadable(operation, dir, fmt.Errorf("gitclient: git stored the replayed commits as %q, not as %q", outputtext.End(out, quotedBytes), want))
	}
	return nil
}

// unwritable records and answers that a replayed commit's file could not be
// made.
func (c *client) unwritable(dir string, cause error) error {
	c.log.Global().Error("daemon.gitclient.replay_write_commits", "could not write the replayed commits for git to store", dlog.Context{"dir": dir, "cause": cause.Error()})
	return fmt.Errorf("gitclient: writing the replayed commits: %w", cause)
}

// unreadable records at ERROR, and answers, an answer of git's this package
// cannot take for what it asked.
func (c *client) unreadable(operation, dir string, cause error) error {
	c.log.Global().Error(operation, "git's answer is not what was asked of it", dlog.Context{"dir": dir, "cause": cause.Error()})
	return cause
}

// moveEnv are the bindings the one move carries. It opens no editor, and it
// starts no maintenance of the repository, which every commit an agent makes
// starts anyway.
var moveEnv = []string{
	"GIT_EDITOR=true",
	"GIT_CONFIG_COUNT=1",
	"GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
}

// MoveToReplay moves the branch checked out in dir, and its worktree, to the
// commits REPLAY worked out: `git rebase --onto <replayed> <head>`, a rebase
// with nothing left to replay. It answers REPLAY, refused when git would not
// move the worktree; the branch then stands where it was.
//
// GIT ITSELF GUARDS THE MOVE, as it guards every rebase. It refuses a worktree
// with uncommitted changes, and an untracked file a commit would overwrite,
// before it moves anything, and it moves the branch only from the commit it
// started at. The sequence editor closes the time before that start: git runs
// it before it touches anything, with the commit the branch stands at beside
// the todo list, and it refuses any commit but the one the replay began at. So
// a commit made while the replay was worked out is not lost. One made in the
// moment after that check stops git from moving the branch, and the rebase is
// left standing.
func (c *client) MoveToReplay(ctx context.Context, dir string, replay Replay) (Replay, error) {
	const operation = "daemon.gitclient.replay_move"
	if !isObjectID(replay.Head) || !isObjectID(replay.Replayed) {
		c.log.Global().Error(operation, "refused to move a branch to a replay that was not worked out", dlog.Context{"dir": dir, "head": replay.Head, "replayed": replay.Replayed})
		return Replay{}, fmt.Errorf("gitclient: moving %s to a replay that was not worked out", dir)
	}
	env := append([]string{"GIT_SEQUENCE_EDITOR=" + unmovedEditor(replay.Head)}, moveEnv...)
	in, err := c.runRawWithEnv(ctx, operation, dir, env, "rebase", "-i", "--empty=drop", "--onto", replay.Replayed, replay.Head)
	if err != nil {
		return Replay{}, err
	}
	standing, err := c.RebaseInProgress(ctx, dir)
	if err != nil {
		return Replay{}, err
	}
	if standing {
		c.log.Global().Error(operation, "the move to the replayed commits stopped halfway; its rebase is left standing", c.stopEvidence(ctx, dir, in.logContext()))
		return Replay{}, fmt.Errorf("gitclient: the move to %s left a rebase standing in %s: %w", replay.Replayed, dir, in.fail())
	}
	if in.exitCode == 0 {
		return replay, nil
	}
	head, err := c.ResolveRef(ctx, dir, "HEAD")
	if err != nil {
		return Replay{}, err
	}
	if head != replay.Head {
		fields := in.logContext()
		fields["head"], fields["replayed_from"] = head, replay.Head
		c.log.Global().Error(operation, "the branch moved while its rebase was worked out; it is left where it stands", fields)
		return Replay{}, fmt.Errorf("%w: %w", movedFrom(replay.Head, head), in.fail())
	}
	return replay.refuse(ReplayMoveRefused, strings.TrimSpace(in.stderr)), nil
}

// unmovedEditor is a sequence editor that changes nothing, and fails unless
// the rebase it is run for starts at HEAD.
func unmovedEditor(head string) string { return editorStartingAt(head, "true") }
