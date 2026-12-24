// Command shim-lock TAKES one kernel file lock on behalf of a parent that
// cannot take one itself, and leaves the parent holding it.
//
// # Why this binary exists
//
// The shim's session and workspace claims are `flock(2)` locks, because the
// daemon PROBES them with Go's `syscall.Flock(LOCK_EX|LOCK_NB)` and only a real
// kernel lock on the same path answers that probe. Node has no flock: the shim
// used to take one through `open(2)`'s `O_EXLOCK`, which is macOS/BSD only, so
// on Linux the shim refused to start ANY session and every Linux deployment was
// dead in the water.
//
// A tiny Go child closes that gap with ONE code path on both platforms. The
// shim opens the lock file and spawns `shim-lock --inherited <lock-path>` with
// that descriptor as the child's descriptor 3. A flock belongs to the OPEN FILE
// DESCRIPTION, which the two processes share, so the lock this process takes is
// still held, by the shim, once this process has exited.
//
// # The two properties the shim's lock module documents
//
//   - KERNEL-ENFORCED. The lock is a real `flock`, taken on the same path the
//     daemon probes, so exclusion is arbitration rather than bookkeeping.
//   - RELEASED ON DEATH, HOWEVER DEATH COMES. The shim's descriptor is the
//     lock's only holder. When the shim exits -- cleanly, on a crash, on
//     SIGKILL -- the kernel closes it and drops the lock. There is no stale
//     lock to reap, no PID-reuse hazard, and no second process whose own death
//     could free the lock under a live session.
//
// # The protocol, which the shim's locks.ts is the only speaker of
//
//	argv:    --inherited and the absolute lock file path
//	fd 3:    that file, opened by the shim
//	stdout:  the single line "locked" once the lock is HELD, and nothing else
//	stderr:  structured JSON diagnostic records (internal/logging)
//	exit 0:  the lock is held on the inherited descriptor
//	exit 2:  the arguments were neither form
//	exit 3:  the lock is HELD BY ANOTHER PROCESS (EWOULDBLOCK)
//	exit 1:  anything else failed
//
// # Taking the lock is announced on the file too
//
// The kernel tells a process watching the lock file when the lock is let go,
// and says nothing when it is taken. So a claim that succeeded sets the file's
// times, which the kernel does report: the sidecar learns that a session has
// begun from that, instead of asking every lock once a second.
//
// Exit 3 is spelled distinctly because the shim must tell "another shim owns
// this conversation" (a typed `conversation_owned` refusal) apart from "the
// claim could not be attempted" (a hard failure). Collapsing them would make an
// unwritable lock directory look like a live duplicate.
//
// # The form a shim of an earlier build speaks
//
// `shim-lock <lock-path>`, with no descriptor: this process opens the file
// itself and holds the lock for as long as it lives, reading stdin until its
// EOF. A shim outlives the deploy that replaces this binary, and one that had
// started no session yet still claims its locks this way.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"zettel/shim-lock/internal/logging"
)

// The exit codes the protocol above fixes. They are the shim's only structured
// channel for WHY a claim did not happen, so nothing here may be reordered.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
	exitHeld  = 3
)

// ReadyLine is the one line stdout ever carries, written only once the lock is
// actually held.
const ReadyLine = "locked"

// inheritedFlag says the lock file is already open, on inheritedFD.
const inheritedFlag = "--inherited"

// inheritedFD is the descriptor the shim hands its open lock file down on.
const inheritedFD = 3

// setFileTimes sets the times of the open file FD names. It is a variable only
// so a test can have it refused, which no file this process opened itself is.
var setFileTimes = syscall.Futimes

func main() {
	os.Exit(run(os.Args[1:], inheritedFD, os.Stdin, os.Stdout, os.Stderr))
}

// run is main with its process boundaries injected, so the suite drives every
// branch without reading the real argv or the real standard streams. INHERITED
// is a bare descriptor and never an os.File, whose finalizer would close it:
// in the form that opens the file itself, that number may be the lock file's.
func run(args []string, inherited int, stdin io.Reader, stdout, stderr io.Writer) int {
	log := logging.New(stderr)
	switch {
	case len(args) == 2 && args[0] == inheritedFlag && strings.TrimSpace(args[1]) != "":
		return take(inherited, stdout, log.With(logging.Context{"lock_path": args[1]}))
	case len(args) == 1 && args[0] != inheritedFlag && strings.TrimSpace(args[0]) != "":
		return hold(args[0], stdin, stdout, log.With(logging.Context{"lock_path": args[0]}))
	default:
		log.Error("shim-lock.usage",
			"shim-lock takes the lock file path, after --inherited when descriptor 3 is that file",
			logging.Context{"args": args})
		return withSinkStatus(log, exitUsage)
	}
}

// take locks the shim's own open file and exits, which leaves the lock with
// the shim: the kernel keeps it until the last descriptor of that open file
// closes, and the shim's is the last.
func take(inherited int, stdout io.Writer, log *logging.Logger) int {
	// A claim cut short by a stop meant for the shim would read as a broken
	// helper, and this process is about to exit by itself.
	ignoreGroupStops()
	if code := claim(inherited, stdout, log); code != exitOK {
		return withSinkStatus(log, code)
	}
	log.Info("shim-lock.take", "took the lock on the inherited descriptor", nil)
	return withSinkStatus(log, exitOK)
}

// hold takes the lock at LOCKPATH and holds it until STDIN ends.
func hold(lockPath string, stdin io.Reader, stdout io.Writer, log *logging.Logger) int {
	// The lock DIRECTORY is created here rather than assumed. A holder that
	// refused for want of a directory would be indistinguishable, to a reader,
	// from one that refused because a live shim owns the workspace.
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		log.Error("shim-lock.acquire", "the lock directory could not be created: {cause}", logging.Context{"cause": err.Error()})
		return withSinkStatus(log, exitError)
	}

	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		log.Error("shim-lock.acquire", "the lock file could not be opened: {cause}", logging.Context{"cause": err.Error()})
		return withSinkStatus(log, exitError)
	}
	// Held for the whole of this process's life; the close is what drops the
	// flock on the deliberate-release path, and the kernel does it on every
	// other path.
	defer file.Close()

	// THE LOCK OUTLIVES A SIGNAL TO ITS PROCESS GROUP. This process is in the
	// shim's group (the shim leads one of its own), so a stop the daemon sends
	// the group -- SIGTERM, which starts the shim's GRACEFUL stand-down -- used
	// to end this holder at once: the lock was released while the shim went on
	// serving its session for seconds, and a daemon booting in that window read
	// "lock free, socket live" and adopted a running session as an inert shim
	// (live bounce 2026-10-03 14:11, shim pid 26015). The lock is the shim's,
	// so only the shim's end ends it: stdin's EOF (its exit or its deliberate
	// release). SIGKILL, which cannot be ignored, still releases it with the
	// process, as the kernel lock always did.
	ignoreGroupStops()

	if code := claim(int(file.Fd()), stdout, log); code != exitOK {
		return withSinkStatus(log, code)
	}
	log.Info("shim-lock.hold", "holding the lock until stdin closes", nil)

	// The hold. Nothing is ever sent on stdin; the read exists solely so that
	// the parent's death -- which closes the pipe -- ends this process and
	// therefore the lock.
	if _, err := io.Copy(io.Discard, stdin); err != nil {
		log.Error("shim-lock.hold", "reading stdin failed: {cause}", logging.Context{"cause": err.Error()})
		return withSinkStatus(log, exitError)
	}

	log.Info("shim-lock.release", "stdin reached EOF; releasing the lock", nil)
	return withSinkStatus(log, exitOK)
}

// ignoreGroupStops makes this process outlast a stop sent to the shim's process
// group, which this process is in. SIGKILL still ends it.
func ignoreGroupStops() {
	signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
}

// claim takes the kernel lock on the open file FD names and announces it.
func claim(fd int, stdout io.Writer, log *logging.Logger) int {
	// LOCK_NB so an already-held lock answers immediately instead of parking
	// this process behind whichever shim owns the claim -- the shim turns a
	// refusal into a typed StartSession answer and stays serving.
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			log.Error("shim-lock.acquire", "the lock is already held by another process", nil)
			return exitHeld
		}
		log.Error("shim-lock.acquire", "flock failed: {cause}", logging.Context{"cause": err.Error()})
		return exitError
	}
	announceTaken(fd, log)
	// THE READY LINE COMES AFTER THE FLOCK, NEVER BEFORE IT. The shim treats
	// this line as proof the claim is made; announcing intent would let it
	// start a session over a lock it does not hold.
	if _, err := fmt.Fprintln(stdout, ReadyLine); err != nil {
		log.Error("shim-lock.acquire", "the ready line could not be written: {cause}", logging.Context{"cause": err.Error()})
		return exitError
	}
	return exitOK
}

// announceTaken sets the times of the lock file FD names to now, which is what
// tells a process watching the file that its lock was taken.
//
// ONLY A CLAIM THAT SUCCEEDED REACHES IT, AND BEFORE THE READY LINE, so the
// change is on record before the shim's session does anything at all. A refused
// claim must not touch the file: its watchers would be told of a start that did
// not happen.
//
// A FAILURE DOES NOT UNDO THE CLAIM. The lock is held, which is all the shim
// asked for, and a watcher that heard nothing finds it at its next full scan.
func announceTaken(fd int, log *logging.Logger) {
	now := syscall.NsecToTimeval(time.Now().UnixNano())
	if err := setFileTimes(fd, []syscall.Timeval{now, now}); err != nil {
		log.Error("shim-lock.announce", "the lock is held, but the lock file's times could not be set, so nothing watching the file is told: {cause}", logging.Context{"cause": err.Error()})
	}
}

// withSinkStatus answers code, or exitError when a diagnostic never reached
// stderr. A holder whose records went nowhere has no other way to say so.
func withSinkStatus(log *logging.Logger, code int) int {
	if code == exitOK && log.SinkFailed() {
		return exitError
	}
	return code
}
