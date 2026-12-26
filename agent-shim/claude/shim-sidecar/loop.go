package main

// loop.go — THE LOOP: A FILE IS READ BECAUSE IT CHANGED.
//
// The assistant's answer text reaches the store only through this process, so
// how soon a line is read is how soon a person sees it. Until 2026-12-24 every
// watched file was polled once a second, and the median line waited 0.52s for
// its turn. Now the kernel says which paths changed (watches.go) and each turn
// of the loop reads those.
//
// ONE TURN does everything that is due, in the order it must happen: the
// reports are taken, the cycle's periodic work runs if its instant has come
// (the rescan, the LOST sweep, the look), new files are discovered, the kernel
// is asked about every path wanted now, and only then is anything read. THE
// PATH IS WATCHED BEFORE IT IS READ, so a write between the two is reported.
//
// THE NEXT TURN'S INSTANT IS WORKED OUT FROM STATE, AFRESH, EVERY TIME
// (untilNext). Nothing schedules an event, so nothing can lose one: a single
// lost re-arm of a timer once silenced the recovery ladder for good after a
// store bounce. Work that is still pending makes the instant now.
//
// THE LOOK, a second after something needs it and once a second while it does, is
// for what can change with no event (needsLook):
//
//   - a path the kernel refused to watch (watches.go);
//   - what could not be read or asked about when its event came: a directory, an
//     identity record, a workspace's lock, the opening of a held transcript, the
//     backfill requests;
//   - a transcript held as it was found, whose hold is stated if it still stands
//     (discover/change.go);
//   - a change the rescan found, stated if its report never comes (stateMissed);
//   - a lock that was still held when its event came (locks.go).
//
// WITH NONE OF THOSE NOTHING IS DUE BUT THE RESCAN AND THE SWEEP, so a machine
// nobody writes on wakes this process twice a minute. A session's start and end
// are events like any other (locks.go).
//
// A BURST DOES NOT FLOOD THE STORE. A quiet file's first change is read at
// once. After a write, that file is read again no sooner than writeSpacing
// times as long as the write took, and the kernel's reports of it are paused
// until then, so a file written without rest takes a fifth of the store's time
// however fast it is written. The bound is a ratio and not a window: it is
// milliseconds on a store that answers in milliseconds, and never over a second.
//
// A HELD RECORD IS NOT HURRIED (internal/tail, "the hold"). Its one redelivery
// is forced, so it waits for a record to follow it, or for one lookInterval.
//
// WHAT WAS NEVER READ TO ITS END WAITS BEHIND WHAT JUST CHANGED. A boot's walk
// over the corpus is minutes of reading; it goes on a batch at a time while
// reports are waiting, newest discovery first, and a slice at a time when none
// are (readChanged).

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"time"

	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/logging"
)

const (
	// lookInterval is how long after something needs a look it gets one, and how long
	// whatever is retried or redelivered waits: a file that vanished or could
	// not be read, and a held record nothing has followed.
	lookInterval = time.Second

	// writeSpacing is how many times as long as its last write took a file's
	// next read waits, so one file takes at most a fifth of the store's time.
	// The enumeration of changed directories and the identity refresh are
	// spaced by the same ratio of what they took. No wait is longer than
	// lookInterval (rest).
	writeSpacing = 4

	// readSlice bounds one turn's reading, and with it how long a report waits
	// behind files nothing said changed.
	readSlice = lookInterval / 2

	// watchChunk is how many of a rescan's targets are offered between two
	// looks at what the kernel reported meanwhile.
	watchChunk = 256

	// linksDir is the directory in a workspace's identity records that holds
	// its vendor-session links (internal/identity).
	linksDir = "vendor-id"
)

// readState is when one watched file is read next, and why.
type readState struct {
	// changed says there may be something to read.
	changed bool
	// first says the file has not been read to its end since it was watched.
	first bool
	// reported says the kernel named the file since it was last read, which is
	// what lets a file that was never read to its end be read before others.
	reported bool
	// checking says a rescan asked for this read and the kernel did not, so
	// anything it finds is a change that was never reported.
	checking bool
	// batch is which discovery found the file; the newest is read first.
	batch uint64
	// lastRead numbers the file's last read among all reads, so the changed
	// file read longest ago is first.
	lastRead uint64
	// notBefore holds the next read back, after a write or a failure.
	notBefore time.Time
	// redeliverAt is when a held record is delivered whatever has followed it;
	// zero while none is held.
	redeliverAt time.Time
}

// due answers when the file is read next, and whether it is at all.
func (r *readState) due() (time.Time, bool) {
	if r.changed {
		return r.notBefore, true
	}
	return r.redeliverAt, !r.redeliverAt.IsZero()
}

// loopState is what the turns of the loop hand to one another.
type loopState struct {
	// nextRescan and nextSweep are when each periodic step is due, and nextLook
	// when the look is; zero while nothing needs one (armLook).
	nextLook   time.Time
	nextRescan time.Time
	nextSweep  time.Time

	// dirs are the candidate directories to look at: true for one that changed,
	// false for one that nothing reports, whose mtime decides. dirsNotBefore
	// spaces their enumeration.
	dirs          map[string]bool
	dirsNotBefore time.Time
	// records are the identity-record directories to look at, likewise.
	records          map[string]bool
	recordsNotBefore time.Time
	// recordDirs are the identity-record directories there are.
	recordDirs []string
	// recordsRefusal is why they could not be listed, as last stated, and empty
	// while they can.
	recordsRefusal string
	// offered are the paths to classify and watch now: each is a file a claim,
	// its meta file or its first cwd has just made readable.
	offered map[string]bool
	// awaitingCWD are the transcripts no cwd is written to yet.
	awaitingCWD map[string]bool
	// holdsMoved says a rotation hold may have ended, or a book moved.
	holdsMoved bool
	// activeMoved says a workspace lock is to be asked about, or a backfill
	// request may have come (active.go's takeActiveChanges).
	activeMoved bool
	// healNotBefore spaces the steps of the re-derivations (heal.go).
	healNotBefore time.Time
	// again are the directories whose look could not read them. The kernel may
	// say nothing more of one, so the next look at everything takes them up.
	again map[string]bool
	// missed is every path a rescan found changed and the kernel had not
	// reported by then, by when.
	missed map[string]time.Time

	// batch numbers the turns, and so what each discovered, and reads the reads
	// (readState).
	batch uint64
	reads uint64
}

func newLoopState() loopState {
	return loopState{
		dirs: map[string]bool{}, records: map[string]bool{}, offered: map[string]bool{},
		awaitingCWD: map[string]bool{}, again: map[string]bool{}, missed: map[string]time.Time{},
	}
}

// Run drives the cycle until a termination signal.
//
// THE SIGNAL CANCELS IN-FLIGHT STORE CALLS. The cycle runs on this goroutine,
// so a sidecar blocked inside a WriteBatch could not reach this select until
// the call returned — which for a wedged store meant waiting out rpcTimeout
// before shutdown even began. The signal is therefore watched on its own
// goroutine, and all it does is cancel the context every store rpc derives
// from: the blocked call returns at once, the cycle unwinds through its normal
// paths, and this loop leaves by ctx.Done() with the usual shutdown record.
func (s *sidecar) Run(stop <-chan os.Signal) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.shutdown = ctx
	// Buffered so the watcher never blocks, and read only after ctx.Done() —
	// which happens-after the send — so the name is there without a race.
	signalled := make(chan os.Signal, 1)
	watching := make(chan struct{})
	defer close(watching)
	go func() {
		select {
		case sig := <-stop:
			signalled <- sig
			cancel()
		case <-watching:
		}
	}()
	defer s.paths.close()

	for {
		if ctx.Err() == nil {
			s.turn()
		}
		wait := s.untilNext()
		if wait <= 0 && ctx.Err() == nil {
			continue
		}
		timer := s.timers.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			received := <-signalled
			s.log.With(logging.Context{Operation: "shutdown"}).Log("received signal={signal}; shutting the sidecar down", logging.Values{"signal": received.String()})
			s.store.Close()
			return nil
		case <-s.paths.ready():
		case <-timer.C:
		}
		timer.Stop()
	}
}

// turn does everything that is due now. Every step runs only while production
// is live, and SEPARATELY, because any of them can suspend it: the next must
// not run against the cursors that suspension just dropped.
func (s *sidecar) turn() {
	s.batch++
	s.takeReports()
	s.attemptDue()
	if s.cursors != nil {
		now := s.now()
		if !now.Before(s.nextRescan) {
			s.rescan()
		}
		if s.nextSweep.IsZero() {
			s.nextSweep = now.Add(s.options.RescanInterval)
		} else if !now.Before(s.nextSweep) {
			s.producing(s.sweep)
			s.nextSweep = s.now().Add(s.options.RescanInterval)
		}
		if !s.nextLook.IsZero() && !now.Before(s.nextLook) {
			s.producing(s.look)
		}
	}
	// DISCOVERY FIRST, THEN THE READ, so a file found on this turn has its first
	// records picked up on this same turn.
	s.producing(s.takeRecordChanges)
	s.producing(s.takeActiveChanges)
	s.producing(s.discoverChanged)
	s.producing(s.offerPaths)
	s.producing(s.moveHolds)
	s.watchPaths()
	s.producing(func() { s.readChanged(true) })
	// THE RE-DERIVATIONS COME AFTER THE READS, on a budget of their own, so
	// re-reading a transcript from its start never holds a live file back
	// (heal.go).
	s.producing(s.healStep)
	s.producing(s.noteReadSet)
	s.endCatchupOnFirstDrainedPass()
	s.armLook()
	s.noteAtRest()
}

// armLook sets the look a second ahead when something begins to need one, and
// off when nothing does.
func (s *sidecar) armLook() {
	if !s.needsLook() {
		s.nextLook = time.Time{}
	} else if s.nextLook.IsZero() {
		s.nextLook = s.now().Add(lookInterval)
	}
}

// needsLook says whether anything waits for what no event will report.
func (s *sidecar) needsLook() bool {
	return s.paths.needLook() || len(s.again) > 0 || len(s.missed) > 0 ||
		len(s.disc.UnstatedHolds()) > 0 || len(s.rotationUnread) > 0 ||
		s.identity.Unread() || s.backfillFailure != "" || s.doubtsALock()
}

// untilNext is how long the loop may wait for a report: until the earliest
// instant anything is due at, and not at all while something is pending.
func (s *sidecar) untilNext() time.Duration {
	now := s.now()
	if s.cursors == nil {
		return max(s.nextAttemptAt.Sub(now), 0)
	}
	if len(s.offered) > 0 || s.holdsMoved || s.activeMoved {
		return 0
	}
	next := s.nextRescan
	sooner := func(at time.Time) {
		if at.Before(next) {
			next = at
		}
	}
	sooner(s.nextSweep)
	if !s.nextLook.IsZero() {
		sooner(s.nextLook)
	}
	if len(s.dirs) > 0 {
		sooner(s.dirsNotBefore)
	}
	if len(s.records) > 0 {
		sooner(s.recordsNotBefore)
	}
	for path, w := range s.watchers {
		if s.parked[path] {
			continue
		}
		at, reads := w.due()
		if !reads {
			continue
		}
		if w.heal != nil && at.Before(s.healNotBefore) {
			at = s.healNotBefore
		}
		sooner(at)
	}
	return max(next.Sub(now), 0)
}

// spaced runs work and answers the instant it may run again at.
func (s *sidecar) spaced(work func()) time.Time {
	began := s.now()
	work()
	ended := s.now()
	return ended.Add(rest(ended.Sub(began)))
}

// rest is how long to wait after work that took this long: writeSpacing times
// as long, and never longer than lookInterval. A store that took five seconds
// for one batch is behind other writers, and the line after that batch would
// otherwise wait twenty more.
func rest(took time.Duration) time.Duration {
	return min(writeSpacing*took, lookInterval)
}

// takeReports takes what the kernel reported since the last take.
func (s *sidecar) takeReports() {
	changed, gone := s.paths.take()
	for _, path := range changed {
		s.noteChange(path, true)
	}
	for _, path := range gone {
		s.noteGone(path)
	}
}

// noteGone records that the kernel said a path is no longer there.
//
// A WATCHED FILE IS READ A SECOND LATER, NOT AT ONCE: one on its way to a new
// name is not a loss, and reading it now would state one. Anything else that is
// gone is a change like any other.
func (s *sidecar) noteGone(path string) {
	s.noteChange(path, true)
	if w := s.watchers[path]; w != nil {
		if back := s.now().Add(lookInterval); w.notBefore.Before(back) {
			w.notBefore = back
		}
	}
}

// noteChange records that a path is to be looked at, by whatever each path is
// to the reader. reported says the kernel named it; otherwise nothing has said
// whether it changed.
func (s *sidecar) noteChange(path string, reported bool) {
	if reported {
		delete(s.missed, path)
	}
	if w := s.watchers[path]; w != nil {
		w.changed = true
		w.reported = w.reported || reported
		return
	}
	if s.disc.IsCandidate(path) {
		s.dirs[path] = s.dirs[path] || reported
		return
	}
	if s.isRecordDir(path) {
		s.records[path] = s.records[path] || reported
		return
	}
	if s.noteLock(path, reported) {
		return
	}
	if path == s.backfillDir() {
		s.activeMoved = true
		return
	}
	if _, held := s.rotationHeld[path]; held {
		s.holdsMoved = true
		return
	}
	if transcript, waits := s.disc.UnstatedHolds()[path]; waits {
		s.offered[transcript] = true
		return
	}
	if s.awaitingCWD[path] {
		s.offered[path] = true
	}
}

// watchPaths asks the kernel about every path a change to which is acted on. A
// path asked about for the first time is looked at once afterwards: what became
// of it before that, nothing reported.
func (s *sidecar) watchPaths() {
	want := make(map[string]bool, len(s.watchers)+len(s.recordDirs)+len(s.locks))
	for path := range s.watchers {
		if !s.parked[path] {
			want[path] = true
		}
	}
	for _, dir := range s.disc.Dirs() {
		want[dir] = true
	}
	for _, dir := range s.recordDirs {
		want[dir] = true
	}
	// THE LOCKS' DIRECTORY IS WANTED FOR THE LOCK FILES THAT ARE NOT THERE YET:
	// the first claim of a workspace makes its own (watches.go's find).
	want[filepath.Clean(s.options.LockDir)] = true
	for path := range s.locks {
		want[path] = true
	}
	if s.options.StateDir != "" {
		want[s.backfillDir()] = true
	}
	for path := range s.rotationHeld {
		want[path] = true
	}
	for path := range s.awaitingCWD {
		want[path] = true
	}
	for meta := range s.disc.UnstatedHolds() {
		want[meta] = true
	}
	for _, path := range s.paths.keep(want) {
		s.lookAnew(path)
	}
}

// lookAnew has a path looked at whatever was seen of it before.
func (s *sidecar) lookAnew(path string) {
	s.noteChange(path, false)
	if s.disc.IsCandidate(path) {
		// A DIRECTORY'S MTIME DECIDES NOTHING HERE: it may have been read after
		// the change this look is for, or the look at that change failed.
		s.dirs[path] = true
	}
}

// look goes over everything that can have changed with no event (needsLook). It
// is armed again at the end of the turn, if something still needs it.
func (s *sidecar) look() {
	now := s.now()
	s.nextLook = time.Time{}
	for _, path := range s.paths.retry() {
		s.noteChange(path, false)
	}
	for path := range s.again {
		s.lookAnew(path)
	}
	s.again = map[string]bool{}
	s.stateMissed(now)
	s.askDoubtfulLocks()
	if s.backfillFailure != "" {
		s.activeMoved = true
	}
	if s.identity.Unread() {
		// A REFRESH THE KERNEL PROMPTED COULD NOT READ A RECORD, and nothing
		// reports that it can be read again.
		s.refreshActive(now)
		if s.cursors == nil {
			return
		}
		s.holdsMoved = true
	}
	if len(s.rotationUnread) > 0 {
		s.holdsMoved = true
	}
	if released := s.disc.RecheckHolds(); len(released) > 0 {
		_, _ = s.watchTargets(released, now)
	}
}

// takeRecordChanges re-reads the shim's identity records when a directory of
// them changed, and admits what the change made readable (active.go).
func (s *sidecar) takeRecordChanges() {
	if len(s.records) == 0 || s.now().Before(s.recordsNotBefore) {
		return
	}
	var changed []string
	for dir, reported := range s.records {
		if reported {
			changed = append(changed, dir)
		}
	}
	sort.Strings(changed)
	s.records = map[string]bool{}
	s.recordsNotBefore = s.spaced(func() {
		s.rereadIdentity(changed)
		s.refreshActive(s.now())
		s.listRecordDirs()
	})
	s.holdsMoved = true
}

// rereadIdentity re-reads the identity records under dirs, the directories the
// kernel named, whatever their stamps say. What it finds changed is reported by
// the look that follows it (refreshActive).
func (s *sidecar) rereadIdentity(dirs []string) {
	if len(dirs) == 0 {
		return
	}
	s.log.With(logging.Context{Operation: "identity-refresh", Repeat: logging.Repeat(len(dirs))}).LogVerbose(
		"the shim changed {dirs_length} identity-record director(ies); the records are read again: {dirs}", logging.Values{"dirs_length": len(dirs), "dirs": dirs})
	s.identity.Reread(dirs...)
}

// recordsRoot is the directory the shims keep one directory of identity records
// each in.
func (s *sidecar) recordsRoot() string { return filepath.Join(s.options.StateDir, "shim") }

// isRecordDir reports whether path is one of the identity-record directories:
// the root of them, a workspace's own, or its links'.
func (s *sidecar) isRecordDir(path string) bool {
	root := s.recordsRoot()
	return path == root || filepath.Dir(path) == root ||
		(filepath.Base(path) == linksDir && filepath.Dir(filepath.Dir(path)) == root)
}

// listRecordDirs lists the identity-record directories there are now.
//
// THE ROOT IS WANTED WHETHER OR NOT IT EXISTS: no shim may have run yet, and
// until one has the look asks for it once a second.
func (s *sidecar) listRecordDirs() {
	if s.options.StateDir == "" {
		// No state root was configured: the index resolves nothing.
		return
	}
	root := s.recordsRoot()
	dirs := []string{root}
	entries, err := os.ReadDir(root)
	if err != nil {
		if !os.IsNotExist(err) {
			s.refuseRecordDirs(root, err)
			s.again[root] = true
			return
		}
		// There are none: nothing is listed below.
	}
	if s.recordsRefusal != "" {
		s.recordsRefusal = ""
		s.log.With(logging.Context{Operation: "identity-refresh", Path: root}).Log("the identity-record directories can be listed again", nil)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		dirs = append(dirs, dir)
		// A workspace that never rotated has no links, and its own directory
		// changes when it gets some. Links that cannot be examined are wanted
		// all the same: the kernel's own refusal is stated and asked about again
		// every second (watches.go).
		links := filepath.Join(dir, linksDir)
		if info, err := os.Stat(links); os.IsNotExist(err) || err == nil && !info.IsDir() {
			continue
		}
		dirs = append(dirs, links)
	}
	s.recordDirs = dirs
}

// refuseRecordDirs states ONCE PER CONDITION that the identity-record
// directories could not be listed, for they are asked for again every second.
func (s *sidecar) refuseRecordDirs(root string, err error) {
	bound := s.log.With(logging.Context{Operation: "identity-refresh", Path: root})
	if s.recordsRefusal == err.Error() {
		bound.LogVerbose("the identity-record directories still cannot be listed for the same reason: {cause}", logging.Values{"cause": err.Error()})
		return
	}
	s.recordsRefusal = err.Error()
	bound.With(logging.Context{Level: "error"}).Log(
		"the identity-record directories could not be listed, so a new session's records are looked for again every second: {cause}", logging.Values{"cause": err.Error()})
}

// offerPaths classifies the paths something has just made readable, and
// watches the ones that now can be.
func (s *sidecar) offerPaths() {
	if len(s.offered) == 0 {
		return
	}
	paths := make([]string, 0, len(s.offered))
	for path := range s.offered {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	s.offered = map[string]bool{}
	targets := make([]discover.Target, 0, len(paths))
	for _, path := range paths {
		if s.watchers[path] != nil {
			continue
		}
		if target, ok := s.disc.LookAt(path); ok {
			targets = append(targets, target)
		}
	}
	if len(targets) > 0 {
		_, _ = s.watchTargets(targets, s.now())
	}
}

// moveHolds re-decides every rotation hold and re-keys every watched file's
// book, after anything that can have changed either.
func (s *sidecar) moveHolds() {
	if !s.holdsMoved {
		return
	}
	s.holdsMoved = false
	s.rekeyRotations()
	s.reexamineRotationHolds(s.now())
}

// readChanged reads the files that changed, and with walk the ones never read
// to their end after them, as far as one slice of time goes.
//
// THE CHANGED FILES TAKE TURNS, the one read longest ago first and a batch
// each, so a file with a backlog holds none of the others back.
//
// REPORTS THAT ARRIVE MEANWHILE END THE TURN, for one of them may be a line a
// person is waiting for. The walk still reads one batch every turn, or a
// machine that is never quiet would never finish a boot's.
//
// THE BOOKS ARE RE-RESOLVED BEFORE ANY BYTE IS READ. A record converted under
// the id its file is NAMED by, after the shim's link named another, is wrong
// FOREVER: an accepted batch advances the cursor and nothing re-reads it, and
// one conversation is silently split across two books.
func (s *sidecar) readChanged(walk bool) {
	s.requireCursors("readChanged")
	live, unread := s.readable()
	if !walk {
		unread = nil
	}
	if len(live)+len(unread) == 0 {
		return
	}
	s.rekeyRotations()
	deadline := s.now().Add(readSlice)
	spent := func() bool { return s.paths.waiting() || !s.now().Before(deadline) }
	for read := 0; len(live) > 0; read++ {
		if read > 0 && spent() {
			break
		}
		path := live[0]
		live = live[1:]
		more, abandon := s.readFile(path)
		if abandon {
			return
		}
		if more {
			live = append(live, path)
		}
	}
	for read := 0; len(unread) > 0; read++ {
		if read > 0 && spent() {
			s.log.With(logging.Context{Operation: "poll-slice", Repeat: logging.Repeat(read)}).LogVerbose(
				"this turn's {slice} slice is over after {read} batch(es) of the walk; {unread_length} file(s) are still to be read to their end", logging.Values{"slice": readSlice.String(), "read": read, "unread_length": len(unread)})
			return
		}
		more, abandon := s.readFile(unread[0])
		if abandon {
			return
		}
		if !more {
			unread = unread[1:]
		}
	}
}

// readable answers the files due to be read now: the changed ones, longest
// unread first, and the ones never read to their end, newest found first. A
// re-derivation is not among them (heal.go), nor a parked file.
func (s *sidecar) readable() (live, unread []string) {
	now := s.now()
	for path, w := range s.watchers {
		if at, reads := w.due(); !reads || at.After(now) || w.heal != nil || s.parked[path] {
			continue
		}
		if w.first && !w.reported {
			unread = append(unread, path)
		} else {
			live = append(live, path)
		}
	}
	sort.Slice(live, func(i, j int) bool {
		a, b := s.watchers[live[i]], s.watchers[live[j]]
		if a.lastRead != b.lastRead {
			return a.lastRead < b.lastRead
		}
		return live[i] < live[j]
	})
	sort.Slice(unread, func(i, j int) bool {
		a, b := s.watchers[unread[i]], s.watchers[unread[j]]
		if a.batch != b.batch {
			return a.batch > b.batch
		}
		return unread[i] < unread[j]
	})
	return live, unread
}

// noteAwaitingCWD keeps a transcript no cwd is written to yet among the paths
// the kernel reports, so the record that carries one is what has it watched.
func (s *sidecar) noteAwaitingCWD(target discover.Target) {
	if _, pending := s.firstCWDPending[sessionKey(target)]; pending {
		s.awaitingCWD[target.Path] = true
		return
	}
	delete(s.awaitingCWD, target.Path)
}

// offerSpool has the spool a launch just claimed read: at once if it is being
// read already, for the claim can be what a held terminal waited for, and on
// the next turn if it exists. One that does not exist yet is found as it is
// made.
func (s *sidecar) offerSpool(taskID, output string) {
	if path, watched := s.spoolForTask(taskID); watched {
		s.watchers[path].changed = true
		return
	}
	path := output
	if path == "" {
		path = s.unclaimedShells[taskID]
	}
	if path == "" {
		return
	}
	if err := s.offerIfThere(path); err != nil && !os.IsNotExist(err) {
		s.log.With(logging.Context{Operation: "spool-claim", Path: path, TaskID: taskID, Level: "warn"}).Log(
			"whether this claimed spool exists could not be read, so it is read once the next rescan finds it: {cause}", logging.Values{"cause": err.Error()})
	}
}

// offerIfThere has a file nothing watches classified and watched on the next
// turn, or its name forgotten when it is gone, so that it is found as it is made.
// It answers why the file is not offered.
func (s *sidecar) offerIfThere(path string) error {
	_, err := os.Lstat(path)
	if err == nil {
		s.offered[path] = true
		return nil
	}
	if disk.Gone(err) {
		s.disc.Forget(discover.Normalize(path))
	}
	return err
}

// readFile reads one batch of one file, and works out when it is read next. It
// answers what pollOnce does: whether the batch stopped at its bound, and
// whether the caller must abandon what it is reading.
func (s *sidecar) readFile(path string) (more, abandon bool) {
	w := s.watchers[path]
	if w == nil {
		// It was dropped since the turn's files were listed: a batch of another
		// file concluded its run.
		return false, false
	}
	// ITS REPORTS ARE TAKEN UP BEFORE IT IS READ, not after, so a write during
	// the read is reported.
	s.paths.resume(path)
	checking, offset, fileID := w.checking && !w.reported, w.tailer.Offset(), w.tailer.FileID()
	w.changed, w.reported, w.checking, w.notBefore = false, false, checking, time.Time{}
	s.reads++
	w.lastRead = s.reads
	if s.now().Before(w.redeliverAt) && w.tailer.HoldStands() {
		return false, false
	}
	more, abandon = s.pollOnce(path, w, s.now().UnixMilli())
	w.checking = false
	if abandon {
		return false, true
	}
	if checking && (w.tailer.Offset() != offset || w.tailer.FileID() != fileID) {
		s.missed[path] = s.now()
	}
	if more {
		w.changed = true
		return true, false
	}
	w.first = false
	w.redeliverAt = time.Time{}
	if w.tailer.Context().HeldDeliveries > 0 {
		w.redeliverAt = s.now().Add(lookInterval)
	}
	return false, false
}

// noteWrite spaces a file's next read by how long the write just made took, and
// has the kernel say nothing of it until then. The file is read then whether or
// not it changed: nothing would have reported it.
func (s *sidecar) noteWrite(path string, w *watched, began, ended time.Time) {
	took := ended.Sub(began)
	if took <= 0 {
		return
	}
	w.changed = true
	w.notBefore = ended.Add(rest(took))
	if _, unreported := s.missed[path]; unreported || w.checking {
		// WHETHER THE KERNEL REPORTS WHAT WAS JUST READ IS THE QUESTION, and a
		// pause would drop a report still on its way (inotify). It stays the
		// question over the later batches of a long read, until the look states
		// the answer.
		return
	}
	s.paths.pause(path)
}

// noteReadSet records which files are read, once every one of them has been
// read to its end since it was watched, and that they have been.
//
// THE SET IS THE EVIDENCE, NOT EACH READ. A read that finds nothing records
// nothing (tail.Tailer.Poll), so which files are read is stated here, once per
// change: that the reader reads the live workspaces' files and none of the
// corpus beside them is on the record without a record per file per read.
func (s *sidecar) noteReadSet() {
	for path, w := range s.watchers {
		if w.first && w.heal == nil && !s.parked[path] {
			return
		}
	}
	s.recordPassSet()
	s.drainedPass = true
}

// checkReports has every file the kernel is trusted for read once more, and
// remembers the directories in which the scan found a file no change was
// reported for.
//
// THE RESCAN TELLS ON THE EVENTS. What this finds is read by it, a whole rescan
// late, so nothing is lost; that the kernel said nothing is what a person must
// hear of. A change made just before the rescan can still be on its way, so it
// is stated only if no report has come by the next look (stateMissed). Any report
// settles it, a newer change's too: what is asked is whether the kernel still
// reports the path, and it does.
func (s *sidecar) checkReports(unseen []string) {
	for path, w := range s.watchers {
		// A held record's redelivery moves the cursor with nothing written, so
		// a file that holds one says nothing about the reports. Nor does a
		// parked one, whose bytes the kernel did report and nothing reads.
		if s.parked[path] || w.changed || w.first || w.heal != nil || !w.redeliverAt.IsZero() || !s.paths.reports(path) {
			continue
		}
		w.changed, w.checking = true, true
	}
	for _, dir := range unseen {
		// Nor does a directory whose reported change is still to be looked at,
		// for the first time or because the look could not read it.
		if _, pending := s.dirs[dir]; !pending && !s.again[dir] && s.paths.reports(dir) {
			s.missed[dir] = s.now()
		}
	}
}

// stateMissed warns of every change a rescan found that no report has come for
// since, and registers its path anew.
func (s *sidecar) stateMissed(now time.Time) {
	for path, found := range s.missed {
		if now.Sub(found) < lookInterval || s.paths.isPaused(path) {
			// A paused path cannot be reported, so its silence says nothing yet.
			continue
		}
		delete(s.missed, path)
		if !s.paths.reports(path) {
			// The path itself is gone since, or is looked at every second.
			continue
		}
		s.log.With(logging.Context{Operation: "path-watch", Path: path, Level: "warn"}).Log(
			"the kernel did not report a change to this path; the full rescan found it, and the path is watched anew", nil)
		for _, renewed := range s.paths.renew(path) {
			s.noteChange(renewed, false)
		}
	}
}
