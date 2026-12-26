// checkout.go runs the git that makes a workspace's worktree: watched for
// progress rather than bounded by its whole length, and, when it fails,
// leaving behind nothing it made.
//
// WHY PROGRESS AND NOT LENGTH. A `worktree add`'s length follows the host's
// load: the same step took 1s at 20:21 and over 120s at 20:45 on 2026-12-23
// (load average 157 on 16 cores), and a two-minute bound on the whole step
// killed seven of them while they worked. What tells a slow git from a stuck
// one is whether it is still doing anything, so the step is stopped when NOTHING
// of it has moved for checkoutQuietBound. Its callers' own contexts stay the
// outer bound, for a hook that loops for ever and so never falls quiet.
//
// WHY NOT GIT'S OUTPUT ALONE. git reports the checkout's own progress on stderr
// ("Updating files: 41%"), and then writes the index and updates the refs,
// running the repository's hooks, in silence: on 2026-12-23 a checkout was done
// in 23s and its reference-transaction hook then worked, printing nothing, for
// over 50s. So a sign of life is any of: more output, a process newly in git's
// process group, or CPU spent by one already there.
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

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/proccpu"
	"zettel/logging/childgroup"
	"zettel/logging/clock"
)

const (
	// checkoutQuietBound is how long a watched git may show no sign of life
	// before its process group is killed. A healthy git is never idle for a
	// whole checkoutSampleEvery: it is writing files, or it or its hook is
	// running and so spending CPU, which even at the 2026-12-23 saturation (157
	// runnable processes on 16 cores, about a tenth of a core each) is about
	// half a second of CPU in every five. So the expected longest quiet spell is
	// one sample interval, and the bound is far above it, to ride out a stall of
	// the whole host (swapping, a filesystem sync) that no sample measures.
	// Every successful step records its longest quiet spell
	// (`longest_quiet_ms`), which is what to resize this from.
	checkoutQuietBound = time.Minute
	// checkoutSampleEvery is how often a watched git is looked at.
	checkoutSampleEvery = 5 * time.Second
	// minCPUProgress is the CPU one process must have spent since the last look
	// to count as working: above what a process merely woken and put back to
	// sleep is charged.
	minCPUProgress = 10 * time.Millisecond
	// cleanupBound is the outer bound on each git call that removes what a
	// failed add left. It runs the repository's hooks as the add does, so it is
	// sized as the add's own outer bound is (workspace.DefaultWorktreeBound).
	cleanupBound = 10 * time.Minute
)

// Stalled is a git this daemon killed, with everything it started, because
// nothing of it had moved for Quiet. It deliberately does NOT unwrap to a
// context error: no caller may read it as the daemon standing down.
type Stalled struct {
	// Args is the argument vector, Dir the -C directory.
	Args []string
	Dir  string
	// Quiet is how long nothing had moved.
	Quiet time.Duration
}

// Error names the subcommand and how long it had been quiet.
func (s *Stalled) Error() string {
	return fmt.Sprintf("git %s (in %s) made no progress for %s and was killed", strings.Join(s.Args, " "), s.Dir, s.Quiet)
}

// watcher is how a watched git is looked at. Tests replace its parts.
type watcher struct {
	// ticks answers the looks' channel and what stops it.
	ticks func() (<-chan time.Time, func())
	// now reads the clock the quiet spell is measured on.
	now func() time.Time
	// cpu answers the CPU each live process of group pgid has spent, its reaped
	// children's included.
	cpu func(pgid int) (map[int]time.Duration, error)
}

// checkoutWatcher is the watcher every checkout uses, a seam as gitBinary is.
var checkoutWatcher = hostWatcher()

// hostWatcher looks at the real process table on the real clock.
func hostWatcher() watcher {
	return watcher{
		ticks: func() (<-chan time.Time, func()) {
			t := clock.System{}.NewTicker(checkoutSampleEvery)
			return t.C, t.Stop
		},
		now: time.Now,
		cpu: groupCPU,
	}
}

// groupCPU reads the CPU of every live member of process group pgid. A member
// gone between the listing and its read is left out.
func groupCPU(pgid int) (map[int]time.Duration, error) {
	members, err := childgroup.LiveMembers(pgid)
	if err != nil {
		return nil, err
	}
	spent := make(map[int]time.Duration, len(members))
	for _, m := range members {
		used, err := proccpu.Spent(m.Pid)
		if errors.Is(err, proccpu.ErrGone) {
			continue
		}
		if err != nil {
			return nil, err
		}
		spent[m.Pid] = used
	}
	return spent, nil
}

// look is one reading of a watched git.
type look struct {
	output int64
	cpu    map[int]time.Duration
}

// progressed reports whether anything moved between two looks.
func progressed(before, after look) bool {
	if after.output > before.output {
		return true
	}
	for pid, spent := range after.cpu {
		was, known := before.cpu[pid]
		if !known || spent-was >= minCPUProgress {
			return true
		}
	}
	return false
}

// watchCheckout looks at process group pgid until stop is closed or the group has been
// quiet for checkoutQuietBound, in which case it calls stall with the quiet
// spell. It answers the longest quiet spell it saw. A look that cannot be taken
// is recorded and shows nothing moved.
func (c *client) watchCheckout(operation string, args []string, pgid int, output func() (int64, error), stop <-chan struct{}, stall func(time.Duration)) time.Duration {
	w := checkoutWatcher
	ticks, stopTicks := w.ticks()
	defer stopTicks()
	last := look{}
	moved := w.now()
	var longest time.Duration
	for {
		select {
		case <-stop:
			return longest
		case <-ticks:
		}
		size, sizeErr := output()
		cpu, cpuErr := w.cpu(pgid)
		if err := errors.Join(sizeErr, cpuErr); err != nil {
			c.log.Global().Error(operation, "a running git could not be looked at for progress", dlog.Context{
				"args": args, "pid": pgid, "cause": err.Error(),
			})
		}
		now := w.now()
		next := look{output: size, cpu: cpu}
		if progressed(last, next) {
			moved = now
		}
		last = next
		quiet := now.Sub(moved)
		longest = max(longest, quiet)
		if quiet >= checkoutQuietBound {
			stall(quiet)
			return longest
		}
	}
}

// checkOut is run for a git that checks files out and may run hooks: its own
// process group, killed whole when the caller's context ends or when it stops
// making progress (*Stalled), so no hook it started is left writing into a tree
// about to be removed. Its caller's context is the outer bound.
func (c *client) checkOut(ctx context.Context, operation, dir string, args ...string) (string, error) {
	return c.watched(ctx, operation, dir, nil, args)
}

// watched is checkOut, with BEGUN, when set, called with the git's process group
// as soon as it runs.
func (c *client) watched(ctx context.Context, operation, dir string, begun func(pgid int), args []string) (string, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	spec := gitSpec(gitBinary, dir, nil, args)
	spec.group = true

	var longestQuiet time.Duration
	spec.watch = func(pgid int, output func() (int64, error)) (finished func()) {
		if begun != nil {
			begun(pgid)
		}
		stop, done := make(chan struct{}), make(chan struct{})
		// inflight: joined: the function returned below waits for it.
		go func() {
			defer close(done)
			longestQuiet = c.watchCheckout(operation, args, pgid, output, stop, func(quiet time.Duration) {
				cancel(&Stalled{Args: args, Dir: dir, Quiet: quiet})
			})
		}()
		return func() { close(stop); <-done }
	}
	in, err := c.invokeSpec(ctx, operation, spec, dir, args)
	var stalled *Stalled
	if err != nil && errors.As(context.Cause(ctx), &stalled) {
		fields := in.logContext()
		fields["quiet_ms"] = stalled.Quiet.Milliseconds()
		c.log.Global().Info(operation, "git made no progress and its process group was killed", fields)
		return "", stalled
	}
	if err := c.logRun(operation, in, err); err != nil {
		return "", err
	}
	out, err := c.answer(operation, in)
	if err != nil {
		return "", err
	}
	c.log.Global().Debug(operation, "the checkout stayed within its quiet bound", dlog.Context{
		"dir": dir, "args": args, "duration_ms": in.duration.Milliseconds(), "longest_quiet_ms": longestQuiet.Milliseconds(),
	})
	return out, nil
}

// dirBefore is what stood at a worktree's directory before an add.
type dirBefore int

const (
	dirAbsent dirBefore = iota
	dirEmpty
	dirOccupied
)

// added is what stood before a `worktree add`, which is what decides what a
// failed one may remove: only what the add itself made.
type added struct {
	repoDir, worktreeDir string
	dir                  dirBefore
	// registered: git already held a registration for worktreeDir.
	registered bool
	// branch is the branch the add creates, empty when it creates none, and
	// head the commit it is created at.
	branch, head string
}

// beforeAdd reads what stands at repoDir before an add at worktreeDir that
// creates branch at baseRef; both are empty for an add that creates none.
func (c *client) beforeAdd(ctx context.Context, operation, repoDir, worktreeDir, branch, baseRef string) (added, error) {
	before := added{repoDir: repoDir, worktreeDir: worktreeDir, dir: dirOccupied}
	entries, err := os.ReadDir(worktreeDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		before.dir = dirAbsent
	case err == nil && len(entries) == 0:
		before.dir = dirEmpty
	case err != nil && !errors.Is(err, syscall.ENOTDIR):
		c.forWorktree(worktreeDir).Error(operation, "the worktree's directory could not be read before the add", dlog.Context{
			"dir": repoDir, "worktree_dir": worktreeDir, "cause": err.Error(),
		})
		return added{}, fmt.Errorf("gitclient: read %s before the add: %w", worktreeDir, err)
	}
	if before.registered, err = c.worktreeRegistered(ctx, repoDir, worktreeDir); err != nil {
		return added{}, err
	}
	if branch == "" {
		return before, nil
	}
	stood, err := c.branchExists(ctx, operation, repoDir, branch)
	if err != nil || stood {
		// A branch that stands is not this add's to remove; git refuses the add.
		return before, err
	}
	head, err := c.ResolveRef(ctx, repoDir, baseRef)
	if err != nil {
		return added{}, err
	}
	before.branch, before.head = branch, head
	return before, nil
}

// worktreeRegistered reports whether git holds a registration in repoDir for a
// worktree at worktreeDir, whether or not the directory stands.
func (c *client) worktreeRegistered(ctx context.Context, repoDir, worktreeDir string) (bool, error) {
	worktrees, err := c.ListWorktrees(ctx, repoDir)
	if err != nil {
		return false, err
	}
	want := resolvedPath(worktreeDir)
	return slices.ContainsFunc(worktrees, func(wt Worktree) bool { return resolvedPath(wt.Dir) == want }), nil
}

// resolvedPath is path with its parent's links resolved, as git prints a
// worktree's directory; the path itself may not exist.
func resolvedPath(path string) string {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Join(parent, filepath.Base(path))
}

// discardFailedAdd removes what the add that failed with cause made, and
// answers cause, joined with the removal's own failure when it failed. It runs
// whether or not the caller's context still stands: a cancelled add leaves the
// most behind.
func (c *client) discardFailedAdd(ctx context.Context, operation string, before added, cause error) error {
	ctx, cancel := clock.System{}.WithTimeout(context.WithoutCancel(ctx), cleanupBound)
	defer cancel()
	log := c.forWorktree(before.worktreeDir)
	fields := dlog.Context{
		"dir": before.repoDir, "worktree_dir": before.worktreeDir, "branch": before.branch, "cause": cause.Error(),
	}
	treeRemoved, treeErr := c.discardTree(ctx, before)
	// The branch goes after the tree, and even when the tree could not: each is
	// removed or reported on its own.
	branchRemoved, branchErr := c.discardBranch(ctx, before)
	fields["tree_removed"], fields["branch_removed"] = treeRemoved, branchRemoved
	if err := errors.Join(treeErr, branchErr); err != nil {
		fields["cleanup_cause"] = err.Error()
		log.Error(operation, "what the failed worktree add made could not all be removed", fields)
		return errors.Join(cause, fmt.Errorf("gitclient: remove what the failed add of %s made: %w", before.worktreeDir, err))
	}
	log.Info(operation, "removed what the failed worktree add made", fields)
	return cause
}

// discardTree removes the directory and registration the add made, and reports
// whether there was either. A directory or registration that stood before is
// left alone.
func (c *client) discardTree(ctx context.Context, before added) (bool, error) {
	const operation = "daemon.gitclient.discard_failed_add"
	if before.dir == dirOccupied {
		return false, nil
	}
	present, err := pathPresent(before.worktreeDir)
	if err != nil {
		return false, err
	}
	if present {
		if err := os.RemoveAll(before.worktreeDir); err != nil {
			return false, fmt.Errorf("remove the directory: %w", err)
		}
	}
	removed := present
	// AN ADD CUT BEFORE IT REGISTERED ANYTHING LEFT NOTHING TO REMOVE, and git
	// refuses to remove what it does not hold, which is recorded as a failed
	// git: so the registration is looked for first.
	registered, err := c.worktreeRegistered(ctx, before.repoDir, before.worktreeDir)
	if err != nil {
		return removed, fmt.Errorf("look for the registration: %w", err)
	}
	if registered && !before.registered {
		// FORCED TWICE: a killed add leaves its tree locked "initializing".
		if _, err := c.checkOut(ctx, operation, before.repoDir, "worktree", "remove", "--force", "--force", before.worktreeDir); err != nil {
			return removed, fmt.Errorf("remove the registration: %w", err)
		}
		removed = true
	}
	if before.dir == dirEmpty {
		if err := os.Mkdir(before.worktreeDir, 0o755); err != nil {
			return removed, fmt.Errorf("put the empty directory back: %w", err)
		}
	}
	return removed, nil
}

// discardBranch deletes the branch the add made, only while it still points at
// the commit the add cut it at, and reports whether it did.
func (c *client) discardBranch(ctx context.Context, before added) (bool, error) {
	const operation = "daemon.gitclient.discard_failed_add"
	if before.branch == "" {
		return false, nil
	}
	exists, err := c.branchExists(ctx, operation, before.repoDir, before.branch)
	if err != nil || !exists {
		return false, err
	}
	if _, err := c.checkOut(ctx, operation, before.repoDir, "update-ref", "-d", "refs/heads/"+before.branch, before.head); err != nil {
		return false, fmt.Errorf("delete the branch: %w", err)
	}
	return true, nil
}
