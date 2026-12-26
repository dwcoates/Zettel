package wsm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/kernelevent"
)

// Changes implements DB.
//
// A FILE IS FOLLOWED IN THE KERNEL. In WAL mode every commit, this process's
// or another daemon's, appends to the -wal file; the directory is followed
// too, so a -wal file made again after the last connection removed it is
// watched once it exists (kernelevent.Follow). A reader's own reads write
// neither, so a wait never wakes itself.
//
// THE DATABASE FILE ITSELF IS NEVER FOLLOWED, nor its -shm file. Following
// holds a descriptor on each path and closes it once the path names another
// file or the follow ends, and closing ANY descriptor on a file drops every
// POSIX lock this process holds on it, SQLite's own included, which SQLite
// never learns of. With its shared lock on the database gone, another daemon's
// closing connection took itself for the last one, checkpointed and deleted
// the -wal this daemon was still writing, and the commits in it were lost: the
// 2026-11-11 corruption, a zeroed sessions page. A checkpoint changes no
// committed content, so nothing a follower reads is lost by not following the
// file.
//
// THE -wal WRITES COME BEFORE THE COMMIT CAN BE READ. SQLite appends a
// commit's frames to the -wal file and only then publishes them in the
// mmapped -shm index, a step that raises no file event. A follower woken by
// the last frame could read data_version before the commit was visible, see
// nothing new, and then get no further event: another daemon's selection went
// unseen until some unrelated commit woke it (TestASelectOnTheSuccessor-
// ReachesTheIncumbentsRosterMidHandover, 30s, under a loaded merge gate). So
// every write that commits also writes the -commits signal file once the
// commit has returned (signalCommit). The last event a commit raises therefore
// comes after the commit is readable, and any read it wakes sees the commit.
//
// AN IN-MEMORY DATABASE IS THIS HANDLE'S ALONE, so its commits are the ones
// write makes, each signaled by noteCommit.
func (s *store) Changes(ctx context.Context) (<-chan error, func()) {
	if s.keeper == nil {
		return kernelevent.Follow(ctx, s.log, CommitPaths(s.path)...)
	}
	return s.followMemoryCommits(ctx)
}

// CommitPaths answers what a commit to the WAL-mode database at PATH changes:
// its directory, its -wal file, and the commit signal written after every
// commit (CommitSignalPath). Never the database or its -shm file, which SQLite
// locks (Changes).
func CommitPaths(path string) []string {
	return []string{filepath.Dir(path), path + "-wal", CommitSignalPath(path)}
}

// CommitSignalPath is the file every committed write of the database at PATH
// writes once the commit is readable (signalCommit).
func CommitSignalPath(path string) string {
	return path + "-commits"
}

// opSignalCommit names the commit signal's failure record.
const opSignalCommit = "daemon.wsm.signal_commit"

// signalCommit writes the commit signal of a file database. The commit has
// already landed, so a failure is not the write's: it is recorded at ERROR,
// because another daemon following this file may miss the commit until the
// next one.
func (s *store) signalCommit() {
	if s.keeper != nil {
		return
	}
	path := CommitSignalPath(s.path)
	if err := s.signal.write(path); err != nil {
		s.log.Error(opSignalCommit, "could not write the commit signal; a daemon following this file may miss the commit until the next one",
			withError(dlog.Context{"path": path}, err))
	}
}

// commitSignal writes one handle's commit signal.
//
// THE FILE STAYS OPEN BETWEEN COMMITS, so a signal needs no new descriptor and
// a host briefly out of them loses none. Opening it for each commit lost one on
// 2026-12-23 at 21:35:51, in the ENFILE shortage hostshortage describes. Only
// the handle's first commit, and one after the file was removed or replaced,
// opens it.
type commitSignal struct {
	mu   sync.Mutex
	file *os.File
	// open is openCommitSignal, a test's to refuse.
	open func(path string) (*os.File, error)
}

// openCommitSignal opens the signal file at PATH, creating it if needed.
func openCommitSignal(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
}

// write writes one byte at the start of the signal file at PATH. The file never
// grows: only the write's event matters.
func (c *commitSignal) write(path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.hold(path); err != nil {
		return err
	}
	if _, err := c.file.WriteAt([]byte{1}, 0); err != nil {
		return fmt.Errorf("wsm: write the commit signal %s: %w", path, err)
	}
	return nil
}

// hold makes the held file the one PATH names now, opening it only when none is
// held or PATH names another. Neither stat takes a descriptor. Caller holds mu.
func (c *commitSignal) hold(path string) error {
	if c.file != nil {
		held, err := c.file.Stat()
		if err != nil {
			return fmt.Errorf("wsm: read the held commit signal %s: %w", path, err)
		}
		named, err := os.Stat(path)
		if err == nil && os.SameFile(held, named) {
			return nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("wsm: read the commit signal %s: %w", path, err)
		}
	}
	f, err := c.open(path)
	if err != nil {
		return fmt.Errorf("wsm: open the commit signal %s: %w", path, err)
	}
	stale := c.file
	c.file = f
	if stale != nil {
		if err := stale.Close(); err != nil {
			return fmt.Errorf("wsm: close the replaced commit signal %s: %w", path, err)
		}
	}
	return nil
}

// Close closes the held file. A write after it opens the file again.
func (c *commitSignal) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file == nil {
		return nil
	}
	f := c.file
	c.file = nil
	if err := f.Close(); err != nil {
		return fmt.Errorf("wsm: close the commit signal: %w", err)
	}
	return nil
}

// noteCommit says a write of this handle committed.
func (s *store) noteCommit() {
	s.signalCommit()
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	if s.committed != nil {
		close(s.committed)
	}
	s.committed = make(chan struct{})
}

// nextCommit answers a channel that closes at this handle's next commit.
func (s *store) nextCommit() <-chan struct{} {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	if s.committed == nil {
		s.committed = make(chan struct{})
	}
	return s.committed
}

// followMemoryCommits is Changes for an in-memory database.
func (s *store) followMemoryCommits(ctx context.Context) (<-chan error, func()) {
	ctx, cancel := context.WithCancel(ctx)
	out := make(chan error, 1)
	done := make(chan struct{})
	// TAKEN BEFORE Changes RETURNS, so a commit after the return is seen.
	next := s.nextCommit()
	inflight.Standing(func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-next:
			}
			next = s.nextCommit()
			select {
			case out <- nil:
			default:
				// A commit is already waiting to be read: this one is in it.
			}
		}
	})
	return out, func() {
		cancel()
		<-done
	}
}
