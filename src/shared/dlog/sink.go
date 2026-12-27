package dlog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"zettel/logging"
	"zettel/logging/repeats"
)

// CapBytes is the per-workspace durable sink cap from docs/developer/logging-contract.md.
const CapBytes = 64 << 20

// HardCapBytes is the shim sink's hard ceiling. A shim target that reaches it
// refuses daemon-managed writes, records one error, and requests a process
// roll at the next free turn boundary.
const HardCapBytes = CapBytes + CapBytes/10

// SinkNames are the four per-workspace sinks the daemon manages. emacs.log is
// absent on purpose: Emacs owns it, and the daemon never creates, replaces or
// writes it.
var SinkNames = []string{"daemon", "shim", "webapp", "sidecar"}

// sinkFor names the sink a record at LEVEL of the sink NAME lands in: NAME's
// warnings twin for a warn or error record (zettel/logging warnings.go),
// NAME itself for every other.
func sinkFor(name, level string) string {
	if logging.IsWarningsLevel(level) {
		return logging.WarningsSink(name)
	}
	return name
}

// isShimSink reports whether NAME is the shim's log or its warnings twin: the
// two files the shim writes through inherited descriptors, so the daemon
// rolls them only with the shim's process.
func isShimSink(name string) bool {
	return name == "shim" || name == logging.WarningsSink("shim")
}

// linkDirRel is the canonical per-workspace log directory, relative to the
// workspace.
var linkDirRel = filepath.Join(".claude", "emacs")

// ErrPoisoned reports that a sink stopped accepting records because a write
// failed, its target could not be measured, or its canonical link names
// something else. A roll that fails is none of these (rollfailure.go). It is
// workspace-attributed and never silently downgraded into a global write.
var ErrPoisoned = errors.New("log sink poisoned")

// ErrSinkClosed reports a write reaching a sink whose descriptor has already
// been released, by eviction or by shutdown.
//
// IT IS DELIBERATELY NOT ErrPoisoned. Poison means the sink FAILED -- its cap
// maintenance or its write did -- and a poisoned sink must refuse for the rest
// of the runtime. A closed one merely has no descriptor at this instant: its
// target is remembered, and the next workspace-bound record re-opens it and
// goes on appending (see openSink). Closing used to poison, and every
// long-lived component holding an evicted workspace's logger then turned its
// ordinary records into sink_failure errors on stderr -- 21 of them in one
// realtest sweep. A record's sink is resolved through the surfaces as it is
// written, so only one that closes in that moment refuses it, and this answer
// is what sends the record to the sink opened in its place (reopening).
var ErrSinkClosed = errors.New("log sink is closed")

// sink is one workspace-owned durable JSONL file: a canonical symlink inside
// the workspace pointing at a unique target the daemon created under the state
// root's logs directory, plus the append-mode descriptor on that target.
//
// The daemon never follows a workspace-provided regular file or foreign
// symlink: it always creates its own target and atomically replaces the link,
// so whatever the workspace had there is displaced rather than written to.
type sink struct {
	// name is one of SinkNames or its warnings twin (sinkFor).
	name string
	// workspaceDir and workspaceID attribute every failure this sink reports.
	workspaceDir string
	workspaceID  string
	// dirHash is the workspace's directory hash, which a record of this sink's
	// rolls carries.
	dirHash string
	// link is the canonical symlink path inside the workspace. EMPTY for a
	// sink of a DETACHED workspace directory (Surfaces.DetachDir): the daemon
	// is removing that directory, so this sink never creates, re-points or
	// reads anything inside it and writes its target under logsDir alone.
	link string
	// target is the daemon-owned file the link names.
	target string
	// mintedTarget says this runtime CREATED the target, so its name carries
	// the daemon-minted workspace id. False means the target was already
	// named by the canonical link and is appended to as it stands -- which is
	// how a pre-existing directory-hash-named target keeps its history
	// instead of being orphaned by the rename to the minted scheme.
	mintedTarget bool

	// fold counts this file's repeated records (foldRepeats); nil for a file
	// whose every record is written.
	fold *repeats.Folder

	mu            sync.Mutex
	file          *logging.RotatingFile
	cap           int64
	size          int64
	rotatePending bool
	// hardAt is the size at which the hard ceiling holds: hardCap(cap), or
	// further on after a process roll that failed.
	hardAt       int64
	hardCeiling  bool
	hardReported bool
	poison       error
	// closed says the descriptor has been released. It is separate from
	// poison because a released handle is not a failure; see ErrSinkClosed.
	closed bool
	// closedRolls is what the file still kept of its rolls when it closed.
	closedRolls []logging.RollReport
}

// openSink resolves this runtime's target for one workspace sink, opens it
// with append semantics, and atomically replaces the canonical symlink so it
// names that target.
//
// A target already minted for this workspace sink in THIS runtime is REUSED
// (target != ""): a sink evicted on close and re-opened by the next
// workspace-bound record must go on appending to the same file, or the
// workspace's whole log narrative would be replaced by whatever came after the
// eviction.
//
// AND A PREVIOUS RUNTIME'S TARGET IS REUSED TOO, for the same reason one
// instant later. A NEW daemon instance used to mint a fresh generation and
// retarget the link at it, so `<ws>/.claude/emacs/daemon.log` named only the
// CURRENT instance: realtest 1 read a workspace whose link had been retargeted
// four minutes earlier and the previous daemon's whole boot -- the adoption
// records the reader was looking for -- was on an inode nothing named any
// more. Long-lived sinks append on open and rotate only at the byte cap
// (docs/developer/logging-contract.md), so a bounce loop cannot evict history merely by
// restarting, and that rule now holds for the workspace sinks as well.
//
// A DETACHED directory (`linked` false) gets no canonical link at all: nothing
// is created inside it, no standing link is read out of it, and the target is
// the one this runtime remembers or a freshly minted one. See Surfaces.DetachDir.
func openSink(logsDir, workspaceDir, workspaceID, name, target string, linked bool) (*sink, error) {
	return openSinkSized(logsDir, workspaceDir, workspaceID, name, target, linked, CapBytes, logging.DefaultBackups)
}

// openSinkSized is the test seam for the generation cap. Production always
// supplies the contract's 64 MiB cap and shared generation count through
// openSink.
func openSinkSized(logsDir, workspaceDir, workspaceID, name, target string, linked bool, capBytes int64, backups int) (*sink, error) {
	linkDir := filepath.Join(workspaceDir, linkDirRel)
	if linked {
		if err := os.MkdirAll(linkDir, 0o755); err != nil {
			return nil, fmt.Errorf("create log directory %q: %w", linkDir, err)
		}
	}
	if target == "" && linked {
		standing, err := standingTarget(logsDir, linkDir, name, capBytes)
		if err != nil {
			return nil, err
		}
		target = standing
	}
	mintedTarget := false
	if target == "" {
		minted, err := createTarget(logsDir, workspaceID, name)
		if err != nil {
			return nil, err
		}
		target = minted
		mintedTarget = true
	}
	// A TARGET MINTED FOR AN OPEN THAT FAILS GOES WITH IT: nothing remembers it
	// and no link names it, so left behind, a directory whose link cannot be
	// placed grew one empty file for every record of its workspace.
	unmint := func(cause error) error {
		if !mintedTarget {
			return cause
		}
		return errors.Join(cause, os.Remove(target))
	}
	file, err := logging.OpenRotatingIn(target, capBytes, backups)
	if err != nil {
		return nil, unmint(fmt.Errorf("open log target %q for append: %w", target, err))
	}
	// Every file a roll puts in its place gets the mode of the one before.
	if err := file.File().Chmod(0o600); err != nil {
		return nil, unmint(errors.Join(fmt.Errorf("set log target %q permissions: %w", target, err), file.Close()))
	}
	info, err := os.Stat(target)
	if err != nil {
		file.Close()
		return nil, unmint(fmt.Errorf("stat log target %q: %w", target, err))
	}
	s := &sink{
		name:         name,
		workspaceDir: workspaceDir,
		workspaceID:  workspaceID,
		target:       target,
		mintedTarget: mintedTarget,
		file:         file,
		cap:          capBytes,
		hardAt:       hardCap(capBytes),
		size:         info.Size(),
	}
	if !linked {
		return s, nil
	}
	s.link = filepath.Join(linkDir, name+".log")
	if err := replaceLink(s.link, target); err != nil {
		file.Close()
		return nil, unmint(err)
	}
	return s, nil
}

// detach stops this sink from touching its workspace directory: the canonical
// link is forgotten, so a rotation neither verifies nor re-points it. The
// target and the descriptor are untouched, so every later record still lands
// in the same file.
func (s *sink) detach() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.link = ""
}

// standingTarget answers the daemon-owned target the workspace's canonical
// link already names, so a new instance APPENDS to the file the last one wrote
// instead of starting a generation nothing before it is in. It answers the
// empty string when there is nothing safe to append to, which is the caller's
// signal to mint.
//
// THE SAME THREE THINGS THAT MAKE A TARGET OURS ARE CHECKED HERE. The
// canonical path must be a SYMLINK -- a regular file or a foreign symlink the
// workspace put there is displaced, never written to -- it must name a regular
// file DIRECTLY INSIDE the daemon's own logs directory, and that file must be
// under the cap, because a target already at the cap is a generation to roll
// rather than one to join.
//
// An absent link and a path that is not a symlink are ordinary answers; any
// other failure to read it is returned, because "could not tell whose file
// that is" must never be answered by writing into it.
func standingTarget(logsDir, linkDir, name string, capBytes int64) (string, error) {
	link := filepath.Join(linkDir, name+".log")
	dest, err := os.Readlink(link)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EINVAL) {
			return "", nil
		}
		return "", fmt.Errorf("read canonical link %q for a standing target: %w", link, err)
	}
	if !filepath.IsAbs(dest) || filepath.Dir(dest) != filepath.Clean(logsDir) {
		return "", nil
	}
	info, err := os.Lstat(dest)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("stat the standing log target %q: %w", dest, err)
	}
	if !info.Mode().IsRegular() || info.Size() >= capBytes {
		return "", nil
	}
	return dest, nil
}

// createTarget makes a fresh, uniquely named target under the STATE ROOT's
// logs directory, per ARCHITECTURE.md's "State root layout". It is reached
// only when the workspace has no daemon-owned target to append to, and the
// result is remembered in memory for the rest of this runtime.
//
// THE NAME CARRIES THE DAEMON-MINTED ids.WorkspaceID, the same 16 hex
// characters every runtime's records carry. A target minted by an older
// daemon under the 8-character directory hash is NOT renamed: the canonical
// link still names it, standingTarget joins it, and only a genuinely new
// target gets the minted name.
//
// IT IS NOT THE OS TEMP DIR. A durable log a person is asked to read must not
// live where the operating system may sweep it, must not be scattered across a
// TMPDIR that differs per launcher, and must not accumulate one orphan per run
// in a directory nothing owns.
func createTarget(logsDir, workspaceID, name string) (string, error) {
	if logsDir == "" {
		return "", fmt.Errorf("create log target for %s.log: no logs directory was resolved", name)
	}
	// THE LOGS DIRECTORY IS NEVER MADE HERE: it was made when the surfaces
	// opened, and one that is gone went with the state root, which no log may
	// put back.
	f, err := os.CreateTemp(logsDir, "zettel-"+workspaceID+"-"+name+"-*.log")
	if err != nil {
		return "", fmt.Errorf("create log target for %s.log: %w", name, err)
	}
	target := f.Name()
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close freshly created log target %q: %w", target, err)
	}
	return target, nil
}

// replaceLink points link at target atomically: a symlink is made at a
// temporary name in the same directory and renamed onto the canonical path, so
// a reader either sees the old link or the new one and never an absent path.
func replaceLink(link, target string) error {
	dir := filepath.Dir(link)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(link)+".*")
	if err != nil {
		return fmt.Errorf("create temporary link name beside %q: %w", link, err)
	}
	tmpName := tmp.Name()
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary link placeholder %q: %w", tmpName, err)
	}
	// os.Symlink refuses an existing path, so the placeholder goes first.
	if err := os.Remove(tmpName); err != nil {
		return fmt.Errorf("remove temporary link placeholder %q: %w", tmpName, err)
	}
	if err := os.Symlink(target, tmpName); err != nil {
		return fmt.Errorf("link %q -> %q: %w", tmpName, target, err)
	}
	if err := os.Rename(tmpName, link); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("atomically replace %q with the link to %q: %w", link, target, err)
	}
	return nil
}

// write appends one already-rendered JSONL line. Daemon-owned sinks rotate
// synchronously before a record would cross the cap; the record of one that
// fails goes to the file the sink is on. The shim's inherited
// descriptor cannot be swapped beneath it, so daemon-managed shim writes mark
// the target at the soft cap and are refused at the hard ceiling until the
// next shim roll installs a fresh descriptor.
func (s *sink) write(line []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked(line)
}

// folder implements lineFile.
func (s *sink) folder() *repeats.Folder { return s.fold }

// takeRolls implements lineFile. A closed sink still answers what its file kept.
func (s *sink) takeRolls() []logging.RollReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file != nil {
		return s.file.TakeRollReports()
	}
	kept := s.closedRolls
	s.closedRolls = nil
	return kept
}

// foldRepeats has this sink count its repeated records from here on, their
// counts written as OWNER's records are.
func (s *sink) foldRepeats(owner *surfaces) {
	s.fold = owner.newFolder(s, func(take func() (repeats.Count, bool)) (*repeats.Count, []byte, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		c, ok := take()
		if !ok {
			return nil, nil, nil
		}
		line := owner.countLine(c)
		return &c, line, s.writeLocked(line)
	})
	// Every roll and close of the file is made under s.mu.
	owner.flushOnRelease(s.file, s.fold, func() error { return s.poison })
}

func (s *sink) writeLocked(line []byte) error {
	if s.poison != nil {
		return s.poison
	}
	if s.closed {
		return s.closedErrLocked()
	}
	if isShimSink(s.name) {
		return s.writeShimLocked(line)
	}
	if s.file.RollsBefore(len(line)) {
		if err := s.verifyLinkLocked("size rotation"); err != nil {
			return err
		}
	}
	held := s.file.File()
	n, err := s.file.Write(line)
	if err != nil {
		s.poisonLocked(fmt.Errorf("append to log target %q: %w", s.target, err))
		return s.poison
	}
	if n != len(line) {
		s.poisonLocked(fmt.Errorf("append to log target %q: wrote %d of %d bytes", s.target, n, len(line)))
		return s.poison
	}
	s.size = s.file.Size()
	if s.file.File() != held {
		return s.repointAfterRollLocked()
	}
	return nil
}

// writeShimLocked is the daemon-controlled write path for shim.log. Production
// shim records arrive through the inherited descriptor instead, but keeping
// this path bounded makes the sink's contract complete for every caller.
func (s *sink) writeShimLocked(line []byte) error {
	if s.hardCeiling || s.size+int64(len(line)) > s.hardAt {
		s.rotatePending = true
		s.hardCeiling = true
		return fmt.Errorf("shim log target %q reached its hard ceiling of %d bytes", s.target, s.hardAt)
	}
	n, err := s.file.File().Write(line)
	s.size += int64(n)
	if err != nil {
		s.poisonLocked(fmt.Errorf("append to shim log target %q: %w", s.target, err))
		return s.poison
	}
	if n != len(line) {
		s.poisonLocked(fmt.Errorf("append to shim log target %q: wrote %d of %d bytes", s.target, n, len(line)))
		return s.poison
	}
	if s.size >= s.cap {
		s.rotatePending = true
	}
	return nil
}

// scan re-reads the target's real size and enforces the cap. The shim writes
// to the same inode through inherited fd 3, so the daemon's own byte count is
// only a lower bound and a periodic scan is the only thing that sees those
// writes.
func (s *sink) scan() (scanResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poison != nil {
		return scanResult{}, s.poison
	}
	if s.closed {
		// Released since the pass listed it: there is no cap left to keep.
		return scanResult{}, nil
	}
	if !isShimSink(s.name) {
		return scanResult{}, nil
	}
	info, err := s.file.File().Stat()
	if err != nil {
		s.poisonLocked(fmt.Errorf("stat log target %q during cap maintenance: %w", s.target, err))
		return scanResult{}, s.poison
	}
	s.size = info.Size()
	result := scanResult{size: s.size, hardAt: s.hardAt}
	if s.size >= s.cap && !s.rotatePending {
		s.rotatePending = true
		result.marked = true
	}
	if s.size >= s.hardAt {
		s.hardCeiling = true
		if !s.hardReported {
			s.hardReported = true
			result.hardFirst = true
		}
	}
	return result, nil
}

// sinkExpiry is what one sink's expiry did.
type sinkExpiry struct {
	// rolled says a daemon-written target was past the retention and was
	// rolled, so its next record starts a fresh file.
	rolled bool
	// marked says a shim target was past the retention and was marked to roll
	// with the workspace's next shim process: the shim's inherited descriptor
	// cannot be swapped beneath it.
	marked bool
	// removed are the generations removed.
	removed []string
}

// expire ages this sink's family by logging.DefaultRetention. A target past
// it is rolled exactly as the cap rolls it -- the link verified first and
// re-pointed after -- or, for the shim, marked to roll at the next process
// boundary; then every generation past it is removed.
//
// Neither a failed roll nor a failed generation removal poisons the sink: it
// still holds a sound current file, and the next pass tries again. The roll's
// report is kept (takeRolls), and the removal's failure is returned for the
// caller to record.
func (s *sink) expire(now time.Time) (sinkExpiry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poison != nil {
		return sinkExpiry{}, s.poison
	}
	if s.closed {
		// A released handle holds no lock, so the directory prune ages it.
		return sinkExpiry{}, nil
	}
	expired, err := s.file.CurrentExpired(now)
	if err != nil {
		s.poisonLocked(fmt.Errorf("age log target %q: %w", s.target, err))
		return sinkExpiry{}, s.poison
	}
	var out sinkExpiry
	if expired {
		if isShimSink(s.name) {
			if !s.rotatePending {
				s.rotatePending = true
				out.marked = true
			}
		} else {
			if err := s.verifyLinkLocked("age rotation"); err != nil {
				return sinkExpiry{}, err
			}
			outcome, err := s.rollLocked("roll the expired log target")
			if err != nil {
				return sinkExpiry{}, err
			}
			out.rolled = outcome == logging.RollMade
		}
	}
	removed, err := s.file.ExpireGenerations(now)
	out.removed = removed
	if err != nil {
		return out, fmt.Errorf("expire the generations of log target %q: %w", s.target, err)
	}
	return out, nil
}

// rollLocked rolls the target now, refreshes its link when the sink is on another
// file, and answers which. A roll that did not finish leaves the sink in service,
// and its report is kept (takeRolls). The error is the sink's poison.
func (s *sink) rollLocked(doing string) (logging.RollOutcome, error) {
	outcome, err := s.file.TryRoll()
	if err != nil {
		s.poisonLocked(fmt.Errorf("%s %q: %w", doing, s.target, err))
		return outcome, s.poison
	}
	s.size = s.file.Size()
	if outcome == logging.RollStayed {
		return outcome, nil
	}
	return outcome, s.repointAfterRollLocked()
}

// retryHardReport lets the next cap scan retry the canonical error record and
// roll request after acquiring the workspace logger failed. The hard ceiling
// remains active, so no daemon-managed byte is accepted while reporting is
// retried.
func (s *sink) retryHardReport() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hardReported = false
}

type scanResult struct {
	size int64
	// hardAt is the hard ceiling in force.
	hardAt    int64
	marked    bool
	hardFirst bool
}

// rotateShim rolls a marked shim target at the process boundary where a fresh
// fd 3 is being requested, and answers whether this process rolled it. The
// retiring shim's duplicated descriptor stays on generation .1 while the
// replacement inherits the fresh current descriptor.
//
// After a roll that did not finish, the replacement shim inherits the file the
// sink is on. The target stays marked for the next process boundary, and the hard
// ceiling moves on by the distance every such roll waits, so the sink takes
// records again and does not force one process roll after another while the
// shortage lasts.
func (s *sink) rotateShim() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poison != nil {
		return false, s.poison
	}
	if s.closed {
		return false, s.closedErrLocked()
	}
	if !isShimSink(s.name) || !s.rotatePending {
		return false, nil
	}
	if err := s.verifyLinkLocked("shim process roll"); err != nil {
		return false, err
	}
	outcome, err := s.rollLocked("roll at process replacement the shim log target")
	if err != nil {
		return false, err
	}
	stayed := outcome == logging.RollStayed
	s.rotatePending = stayed
	s.hardAt = hardCap(s.cap)
	if stayed {
		s.hardAt = max(s.hardAt, s.size+logging.RollRetryDistance(s.cap))
	}
	s.hardCeiling = false
	s.hardReported = false
	return outcome == logging.RollMade, nil
}

// repointAfterRollLocked atomically refreshes the canonical link after the
// current path has acquired a fresh inode. The target spelling is stable for
// one runtime, but replacing the link makes the generation switch itself an
// atomic workspace-directory operation rather than trusting an old link, and
// keeps the link as young as the target (tools/diagnose/logs-reader.go linkAgedOut).
//
// The link names the target whether or not it could be refreshed, so a refresh
// that fails (it needs a descriptor and room for a link) is kept as the failed end
// of the roll (takeRolls), and the sink stays in service.
func (s *sink) repointAfterRollLocked() error {
	if err := s.verifyLinkLocked("canonical re-point"); err != nil {
		return err
	}
	if s.link == "" {
		// A detached directory's sink has no link to re-point.
		return nil
	}
	if err := replaceLink(s.link, s.target); err != nil {
		s.file.KeepOwnStep("refresh_link", fmt.Errorf("re-point canonical link after rotating %q: %w", s.target, err))
	}
	return nil
}

func (s *sink) verifyLinkLocked(operation string) error {
	if s.link == "" {
		// A detached directory's sink owns no link, so there is nothing a
		// workspace could have displaced.
		return nil
	}
	dest, err := os.Readlink(s.link)
	if err != nil {
		s.poisonLocked(fmt.Errorf("read canonical link %q during %s: %w", s.link, operation, err))
		return s.poison
	}
	if dest != s.target {
		s.poisonLocked(fmt.Errorf(
			"canonical link %q names %q, not the manager-owned target %q: refusing %s",
			s.link, dest, s.target, operation))
		return s.poison
	}
	return nil
}

func hardCap(capBytes int64) int64 { return capBytes + capBytes/10 }

// poisonLocked records the failure that took this sink out of service.
func (s *sink) poisonLocked(cause error) {
	if s.poison != nil {
		return
	}
	s.poison = fmt.Errorf("%w: workspace %s (%s) sink %s.log: %w",
		ErrPoisoned, s.workspaceID, s.workspaceDir, s.name, cause)
}

// closedErrLocked is the workspace-attributed refusal of a released handle.
func (s *sink) closedErrLocked() error {
	return fmt.Errorf("%w: workspace %s (%s) sink %s.log",
		ErrSinkClosed, s.workspaceID, s.workspaceDir, s.name)
}

// poisoned reports the sink's poison, or nil while it is healthy.
func (s *sink) poisoned() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.poison
}

// borrowFile is the current descriptor a borrower inherits as fd 3.
func (s *sink) borrowFile() (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poison != nil {
		return nil, s.poison
	}
	if s.closed {
		return nil, s.closedErrLocked()
	}
	f := s.file.File()
	if f == nil {
		return nil, fmt.Errorf("borrow shim log target %q: the rotating file is closed", s.target)
	}
	return f, nil
}

// close releases the descriptor. The canonical link and the target are left in
// place: readers keep resolving them, and a later runtime makes its own
// target rather than trusting this one.
//
// A CLOSE DOES NOT POISON. The sink is marked closed, which is a statement
// about the handle and not about the file: the surfaces remember the target,
// and the workspace's next record re-opens it and appends. A poison outlives
// the runtime by design and is reserved for what ErrPoisoned documents, so a
// close that set it turned every later record of an evicted workspace into a
// reported failure.
func (s *sink) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		s.closed = true
		return nil
	}
	if s.fold != nil {
		// Before the file writes its open counts, so that none is begun
		// behind them for a file that will not be there to take it.
		s.fold.Close()
	}
	// A roll that failed is no failure of this close. Its report is recorded as
	// an open sink's is, by whoever wrote last or let the sink go (takeRolls).
	s.closedRolls = s.file.TakeRollReports()
	err := s.file.Close()
	s.file = nil
	s.closed = true
	if err != nil {
		return fmt.Errorf("close log target %q: %w", s.target, err)
	}
	return nil
}
