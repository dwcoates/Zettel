package gitclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/kernelevent"
)

// This file hands a rebase that stopped on a conflict to an agent WHOLE: the
// agent resolves the conflict and runs ContinueCommand until git says the
// rebase is done, and the daemon only reads how far it is.
//
// EVERY READ HERE STARTS NO GIT. The agent's own git runs in the same worktree
// at the same time, and a second one could take the index lock from it; the
// state git keeps of a standing rebase says all these reads need.

// rebaseTodoFile is the list, in a standing rebase's state directory, of what
// the rebase has not reached. Git replaces it whole, by a rename, before it
// runs each command.
const rebaseTodoFile = "git-rebase-todo"

// ContinueCommand is the command an agent handed a rebase continues it with:
// ContinueRebase's own, with rebaseEnv's bindings written out, so no editor
// opens and each resolution is recorded for reuse exactly as the daemon's are.
const ContinueCommand = "GIT_EDITOR=true git -c rerere.enabled=true -c rerere.autoUpdate=false rebase --continue"

// RestartCommand is the command an agent begins the rebase of the branch
// checked out again with, after it was aborted: exactly commits, oldest first,
// replayed onto onto. Git runs the sequence editor as a shell command with the todo
// list's path after it, so the list it replays is what printf writes there.
func RestartCommand(onto string, commits []string) string {
	return fmt.Sprintf(`GIT_SEQUENCE_EDITOR="printf 'pick %%s\n' %s >" git -c rerere.enabled=true -c rerere.autoUpdate=false rebase -i --empty=drop %s`, strings.Join(commits, " "), onto)
}

// HandOverRebase makes the rebase standing in dir run to its end, or to its
// next conflict, at one ContinueCommand: it takes out every break StartRebase
// put between its commits. A rebase handed over already is left as it is. It
// is called only while no git runs in dir.
func (c *client) HandOverRebase(ctx context.Context, dir string) error {
	const operation = "daemon.gitclient.hand_over_rebase"
	stateDir, err := c.rebaseStateDir(ctx, operation, dir)
	if err != nil {
		return err
	}
	path := filepath.Join(stateDir, rebaseTodoFile)
	fields := dlog.Context{"dir": dir, "path": path}
	failed := func(err error) error {
		fields["cause"] = err.Error()
		c.log.Global().Error(operation, "could not take the breaks out of the standing rebase's todo list", fields)
		return fmt.Errorf("gitclient: handing over the rebase standing in %s: %w", dir, err)
	}
	todo, err := os.ReadFile(path)
	if err != nil {
		return failed(err)
	}
	var kept bytes.Buffer
	breaks := 0
	for line := range bytes.Lines(todo) {
		if command := todoCommand(string(line)); command == "break" || command == "b" {
			breaks++
			continue
		}
		kept.Write(line)
	}
	if breaks == 0 {
		return nil
	}
	// REPLACED BY A RENAME, as git replaces it: a daemon killed here leaves
	// the whole old list or the whole new one.
	next := path + ".zettel"
	if err := os.WriteFile(next, kept.Bytes(), 0o644); err != nil {
		return failed(err)
	}
	if err := os.Rename(next, path); err != nil {
		return failed(errors.Join(err, os.Remove(next)))
	}
	fields["breaks"] = breaks
	c.log.Global().Info(operation, "the standing rebase now runs to its end or its next conflict at one continue", fields)
	return nil
}

// RebasePending answers how many commits the rebase standing in dir has yet to
// reach, the one it is stopped on or replaying left out, and whether one
// stands at all.
func (c *client) RebasePending(ctx context.Context, dir string) (pending int, standing bool, err error) {
	const operation = "daemon.gitclient.rebase_pending"
	stateDir, err := c.rebaseStateDir(ctx, operation, dir)
	if err != nil {
		return 0, false, err
	}
	todo, err := os.ReadFile(filepath.Join(stateDir, rebaseTodoFile))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		c.log.Global().Error(operation, "could not read the standing rebase's todo list", dlog.Context{"dir": dir, "state_dir": stateDir, "cause": err.Error()})
		return 0, false, fmt.Errorf("gitclient: reading what the rebase standing in %s has left: %w", dir, err)
	}
	for line := range strings.Lines(string(todo)) {
		switch todoCommand(line) {
		case "pick", "p", "reword", "r", "edit", "e", "squash", "s", "fixup", "f":
			pending++
		}
	}
	return pending, true, nil
}

// todoCommand answers the command one line of a rebase's todo list names, ""
// for a blank line; a comment's is its "#".
func todoCommand(line string) string {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// FollowRebase reports every move of the rebase standing in dir, its end
// included, as kernelevent.Follow reports a change, until ctx ends or the
// stop it answers is called.
func (c *client) FollowRebase(ctx context.Context, dir string) (<-chan error, func(), error) {
	stateDir, err := c.rebaseStateDir(ctx, "daemon.gitclient.follow_rebase", dir)
	if err != nil {
		return nil, nil, err
	}
	changes, stop := kernelevent.Follow(ctx, c.log.Global(), filepath.Dir(stateDir), stateDir)
	return changes, stop, nil
}
