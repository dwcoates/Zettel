package main

// active.go — ONLY FILES THAT BELONG TO AN ACTIVE WORKSPACE ARE WATCHED.
//
// Owner ruling, 2026-09-24: "we can only check files that belong to an active
// workspace." Until then this process watched EVERY transcript under both
// config roots — 2,085 files on the owner's machine, of which about 19 had
// changed in the last hour — and the per-watcher tail poll (`pollAll`, one stat
// per watcher per tick) and `rekeyRotations` scaled with that whole corpus.
//
// THIS IS AN OPTIMIZATION, and every decision below is shaped by what it costs:
// the watched set is the files of the workspaces whose shim session is live
// (65 on the owner's machine as measured on 2026-09-24, against 2,110
// discovered), so the per-tick poll is that many stats rather than the whole
// corpus's.
//
// WHAT "ACTIVE" MEANS, AND WHO SAYS SO. A workspace is active while its shim
// holds `<lock dir>/workspace-<key>.lock` (internal/livelock): the kernel lock a
// shim takes inside StartSession and holds until it dies, which the daemon
// probes before spawning. The kernel reports each lock's two edges, and only the
// lock a report names is asked about (locks.go). `<key>` is also the directory the shim writes its
// identity records under, and `agent-id.json` there names the conversation's
// ORIGINAL vendor session id. So the active set is a set of CONVERSATIONS, read
// off two things the shim already writes, with no coupling to the daemon or its
// database. A lock that cannot be probed is read as HELD: "could not tell" is
// never "free", and reading more than necessary loses nothing.
//
// WHICH FILES BELONG TO A CONVERSATION. A file belongs to the conversation its
// vendor session id resolves to through the identity records (identity.Lookup):
//
//   - a main transcript by its own id — the original, or a rotation or fork the
//     shim linked to it;
//   - a subagent transcript or workflow journal by the session directory it
//     sits under;
//   - a task spool by the transcript session whose launch claimed it (the owner
//     index), because a spool's path names no session at all. A spool no launch
//     has claimed yet belongs to nobody and goes on to the hold, which never
//     reads it either.
//
// A session run outside Zettel has no identity record, resolves to itself,
// and is never an active conversation, so it is never watched.
//
// ACTIVATION CATCHES UP FROM THE CURSOR. A file gated out is kept, unread, in
// `dormant`. When a conversation becomes active — opened, revived, resumed,
// rebound, or a rotation linked into it — every dormant file that now belongs
// to it is offered to `watchTargets`, which builds its tailer from the cursor
// the store holds. Nothing written while the workspace was inactive is lost: it
// is read from the committed offset exactly as a restart reads it.
//
// DEACTIVATION DRAINS. A conversation whose lock is released DRAINS rather than
// vanishing: its files stay watched until nothing is owed, by the LOST policy's
// own bounds (drained, below). Only then are they dropped back to dormant.
//
// A DRAINED FILE STAYS DROPPED UNTIL IT IS OWED SOMETHING AGAIN. Files drain
// one by one, and the conversation keeps draining while any other file of it is
// still owed something. A dropped file is therefore remembered with the
// position it was dropped at (drainedFile), and `admits`, the one gate both the
// dormant set and every scan go through, offers it again only when it moved
// from that position (owedAgain). Without that memory every lock change,
// identity change and rescan admitted the same drained files and the next tick
// dropped them unread: 163,217 admissions and 195,875 spool claims for 710
// spools in one day (2026-12-23). The memory is held BY the draining
// conversation, so it ends with the drain and an activation reads every file.
//
// A DRAINING CONVERSATION OUTLIVES ITS UNDISCOVERED FILES. A session can end
// before discovery has found the transcript it wrote (a fast turn, then the
// idle sweep's stand-down, inside one change-probe tick). Retiring it for
// having no watched file would gate that transcript out when it is found, and
// its answer would go unread until the workspace is next active. So it is
// retired only once a full scan that began after it ended has completed: every
// file it owned is then either watched, and drains by the bounds above, or
// does not exist.
//
// DISCOVERY IS NOT PER-FILE. Bringing the active set up to date is one stat of
// `<state>/shim` and two per workspace, and a question about each lock that was
// named; files are found by the directory-level discovery that already exists
// (Scan and ScanChanged).

import (
	"fmt"
	"io/fs"
	"sort"
	"time"

	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/tail"
)

// drainingConversation is a conversation whose lock was released: its
// workspace key, the full-scan count when it ended, and each file of it dropped
// as drained since, by path.
type drainingConversation struct {
	key        string
	scansAtEnd uint64
	drained    map[string]drainedFile
}

// newDraining is a conversation that starts draining now, with nothing dropped
// yet, so every file of it is still to be read.
func newDraining(key string, fullScans uint64) drainingConversation {
	return drainingConversation{key: key, scansAtEnd: fullScans, drained: map[string]drainedFile{}}
}

// drainedFile is where a file stood when it was dropped as drained: which file
// it was, its size, and the offset this cycle's store held for it, which is that
// size for every file but a parked one. All three are read the same way at the
// drop and at every later question, so an untouched file always compares equal.
type drainedFile struct {
	fileID string
	size   int64
	stored int64
}

// liveProbe answers, for each workspace lock path, whether a live shim holds
// it; a path it could not answer is in the error map instead. It is
// livelock.Held in production and a seam for nothing else: the suites take
// real flocks.
type liveProbe func(paths []string) (map[string]bool, map[string]error)

// conversationOf answers the ORIGINAL vendor session id of the conversation a
// target belongs to, and false when the target names none yet (a spool no
// launch has claimed).
func (s *sidecar) conversationOf(target discover.Target) (string, bool) {
	session := target.SessionID
	if session == "" {
		if s.owners.conflicts[target.TaskID] {
			return "", false
		}
		obs, ok := s.owners.byTask[target.TaskID]
		if !ok {
			return "", false
		}
		session = obs.claudeSessionID
	}
	if session == "" {
		return "", false
	}
	return s.identity.Lookup(session).Original, true
}

// admits reports whether a discovered target may be watched: its conversation
// is active, or is draining and owes the file a read, or it names no
// conversation yet and is left to the hold.
//
// EVERY DOOR ASKS HERE: admitDormant for the dormant set, and watchTargets for
// what a scan or a changed directory found.
func (s *sidecar) admits(target discover.Target) bool {
	original, known := s.conversationOf(target)
	if !known {
		return true
	}
	if _, active := s.active[original]; active {
		return true
	}
	ended, draining := s.draining[original]
	return draining && s.owedAgain(ended, target)
}

// owedAgain reports whether a file of a draining conversation is owed a read.
//
// A file with no drop on record is: it was found for the first time after the
// session ended, or a backfill just entered its conversation. A dropped one is
// only once it is not where it was dropped: it grew, it is shorter, another
// file has its name, or this cycle's store holds another position for it (a
// store that lost its rows is read into again). The record is forgotten as soon
// as the file is owed or gone.
//
// SO IS A SHELL'S SPOOL WHOSE RUN'S END WAS STATED SINCE. A shell concluded LOST is
// no longer tracked, so its spool drains, and a notification may still come: the
// transcript that states it drains later. Its end is written at the spool's end,
// which a dropped spool would not reach before the workspace is next active.
//
// A FILE THAT CANNOT BE READ ABOUT IS OFFERED. "Could not tell" is never "owed
// nothing"; the failure is stated once, and the drop stays on record so the
// question is asked again.
func (s *sidecar) owedAgain(ended drainingConversation, target discover.Target) bool {
	path := target.Path
	at, dropped := ended.drained[path]
	if !dropped {
		return true
	}
	if s.endOwedAt(target) {
		delete(ended.drained, path)
		s.log.With(logging.Context{Operation: "watch-admit", Path: path, TaskID: target.TaskID}).
			LogVerbose("owed a read again: a transcript stated the end of its run after it was dropped as drained, and that end is written at the spool's end", nil)
		return true
	}
	fileID, info, err := tail.Examine(path)
	if err != nil && !disk.Gone(err) {
		s.stateOwedFailure(target, err)
		return true
	}
	delete(s.drainFailures, path)
	if err != nil {
		// GONE: watchTargets forgets a vanished file itself (forgetVanished).
		delete(ended.drained, path)
		return true
	}
	now := s.standing(fileID, info)
	if now == at {
		return false
	}
	delete(ended.drained, path)
	s.log.With(logging.Context{
		Operation: "watch-admit", Path: path, TaskID: target.TaskID, VendorSessionID: target.SessionID,
		FileID: fileID, Offset: logging.Off(now.stored),
	}).LogVerbose("owed a read again: it was dropped as drained as file {dropped_file_id} of {dropped_size} byte(s) with the store at offset {dropped_stored}, and is now {size} byte(s) with the store at offset {stored}", logging.Values{"dropped_file_id": at.fileID, "dropped_size": at.size, "dropped_stored": at.stored, "size": now.size, "stored": now.stored})
	return true
}

// endOwedAt reports whether a stated end waits on a shell's spool.
func (s *sidecar) endOwedAt(target discover.Target) bool {
	return target.Kind == tail.KindShellSpool && s.endOwed(target.TaskID)
}

// standing is where a file stands now, for comparing with where it was dropped.
func (s *sidecar) standing(fileID string, info fs.FileInfo) drainedFile {
	return drainedFile{fileID: fileID, size: info.Size(), stored: s.cursors[fileID].GetOffset()}
}

// stateOwedFailure states once per path per distinct error that a file dropped
// as drained could not be tested for being owed a read again; it is offered.
func (s *sidecar) stateOwedFailure(target discover.Target, err error) {
	detail := err.Error()
	bound := s.log.With(logging.Context{Operation: "watch-admit", Path: target.Path, TaskID: target.TaskID, VendorSessionID: target.SessionID, Level: "warn"})
	if !newFailure(s.drainFailures, target.Path, detail) {
		bound.With(logging.Context{Level: "debug"}).LogVerbose("still cannot tell whether this drained file has changed; it is offered for watching again: {cause}", logging.Values{"cause": detail})
		return
	}
	bound.Log("cannot tell whether this file has changed since it was dropped as drained, so it is offered for watching again: {cause}", logging.Values{"cause": detail})
}

// member reports whether a conversation is active or draining.
func (s *sidecar) member(original string) bool {
	if _, ok := s.active[original]; ok {
		return true
	}
	_, ok := s.draining[original]
	return ok
}

// goDormant keeps a gated-out target, unread, for the activation that would
// admit it, and states the decision once per path.
func (s *sidecar) goDormant(target discover.Target) {
	// A ROTATION HOLD IS RE-EXAMINED, which reads the file's opening; a file no
	// active workspace owns must not keep paying that.
	delete(s.rotationHeld, target.Path)
	delete(s.rotationUnread, target.Path)
	if _, known := s.dormant[target.Path]; !known {
		s.log.With(logging.Context{
			Operation: "watch-dormant", Path: target.Path, TaskID: target.TaskID, VendorSessionID: target.SessionID,
		}).LogVerbose("not watched: no active workspace's conversation owns this file; it is read from its cursor if one becomes active", nil)
	}
	s.dormant[target.Path] = target
}

// takeActiveChanges brings the active set up to date with the locks to be asked
// about and the backfill requests, when there is either.
func (s *sidecar) takeActiveChanges() {
	if s.activeMoved {
		s.applyActive(s.now(), false, false)
	}
}

// refreshActive re-reads the identity records and which conversations are
// active, admits the dormant files a change made members, and drops the watched
// files that have drained. It runs when an identity record changes, before a
// newly discovered file is watched, and inside every rescan.
func (s *sidecar) refreshActive(now time.Time) {
	s.requireCursors("refreshActive")
	s.applyActive(now, s.identity.RefreshIfMoved(), false)
}

// refreshActiveAfterRescanRefresh is refreshActive for the rescan, which has
// just refreshed the identity records itself.
//
// OPTIMIZATION: the record directories are not looked at again (two stats per
// workspace saved per rescan), and the dormant set is not re-offered for
// the refresh — the scan right after offers every discovered file anyway.
func (s *sidecar) refreshActiveAfterRescanRefresh(now time.Time) {
	s.requireCursors("refreshActive")
	// ONLY A RESCAN REACHES HERE, so the pass now running states the newly held
	// spools when it ends (held.go).
	s.held.summaryDue = true
	s.askEveryLock()
	s.applyActive(now, false, true)
}

// applyActive is the body of all three: ask the locks that are to be asked about,
// then reconcile the watched set. recordsMoved says an identity record changed, which can change which
// conversation a dormant file belongs to without any lock changing.
//
// NOTHING IS RETIRED WHILE A RESCAN IS STILL TO ENUMERATE (rescanning). The
// first rescan after a store outage starts with no watcher at all, so "none of
// its files is watched" is not yet a fact about any conversation; the rescan
// asks at its end, once the scan has rebuilt the watchers.
func (s *sidecar) applyActive(now time.Time, recordsMoved, rescanning bool) {
	s.activeMoved = false
	next := s.probeActive(rescanning)
	var started, ended int
	for original, key := range s.active {
		if _, still := next[original]; !still {
			ended++
			s.draining[original] = newDraining(key, s.fullScans)
		}
	}
	for original := range next {
		if _, was := s.active[original]; !was {
			started++
		}
		delete(s.draining, original)
	}
	s.active = next
	// AFTER THE ACTIVE SET IS SETTLED, so a backfill never re-enters a
	// conversation a live shim already holds (backfill.go).
	backfilled := s.consumeBackfillRequests()
	admitted := 0
	if recordsMoved || started > 0 || ended > 0 || backfilled > 0 {
		var ok bool
		admitted, ok = s.admitDormant(now)
		if !ok {
			// The store could not answer for an admitted file's cursor, so
			// production is suspended and every watcher is gone with it.
			return
		}
	}
	dropped := s.dropDrained(now)
	if !rescanning {
		s.retireDrained()
	}
	if started+ended+admitted+dropped == 0 {
		return
	}
	s.log.With(logging.Context{Operation: "watched-set"}).Log(
		"the watched set changed: {active_length} workspace conversation(s) active ({started} started, {ended} ended), {draining_length} draining; {watchers_length} file(s) watched ({admitted} admitted from dormant, {dropped} dropped as drained), {dormant_length} discovered file(s) dormant", logging.Values{"active_length": len(s.active), "started": started, "ended": ended, "draining_length": len(s.draining), "watchers_length": len(s.watchers), "admitted": admitted, "dropped": dropped, "dormant_length": len(s.dormant)})
}

// newFailure remembers a path's failure and reports whether it differs from the
// last one stated for it, so a standing condition is one record rather than one
// per tick. Deleting the path's entry makes its next failure new again.
func newFailure(stated map[string]string, path, detail string) bool {
	if stated[path] == detail {
		return false
	}
	stated[path] = detail
	return true
}

// admitDormant offers every dormant file that now belongs to an active or
// draining conversation and is owed a read (admits) to watchTargets, which reads it from its stored cursor.
// It answers how many it started watching, and false when the store could not
// answer for one (production is then suspended).
func (s *sidecar) admitDormant(now time.Time) (int, bool) {
	var ready []discover.Target
	for _, target := range s.dormant {
		if s.admits(target) {
			ready = append(ready, target)
		}
	}
	if len(ready) == 0 {
		return 0, true
	}
	sort.Slice(ready, func(i, j int) bool { return ready[i].Path < ready[j].Path })
	for _, target := range ready {
		s.log.With(logging.Context{
			Operation: "watch-admit", Path: target.Path, TaskID: target.TaskID, VendorSessionID: target.SessionID,
		}).LogVerbose("its workspace's conversation is active, or is draining and owes it a read; it is read from the cursor the store holds", nil)
	}
	return s.watchTargets(ready, now)
}

// dropDrained drops every watched file whose conversation is no longer active
// and which the file plane owes nothing more, and answers how many it dropped.
func (s *sidecar) dropDrained(now time.Time) int {
	dropped := 0
	paths := make([]string, 0, len(s.watchers))
	for path := range s.watchers {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		w := s.watchers[path]
		original, known := s.conversationOf(w.target)
		if !known {
			continue
		}
		if _, active := s.active[original]; active {
			continue
		}
		at, drained := s.drained(path, w, now)
		if !drained {
			continue
		}
		s.drop(path, w)
		dropped++
		if at == nil {
			// It is gone, so a file that takes its name is a new one.
			s.disc.Forget(path)
		}
		if ended, draining := s.draining[original]; draining && at != nil {
			ended.drained[path] = *at
		}
	}
	return dropped
}

// retireDrained retires every draining conversation that is owed nothing: none
// of its files is still watched, a full scan has completed since it ended, and
// no file dropped as drained has moved since.
//
// A FILE THAT MOVED AFTER ITS DROP KEEPS THE CONVERSATION FOR ONE MORE FULL
// SCAN, which admits it. Retiring first would leave its new bytes unread until
// the workspace is next active.
func (s *sidecar) retireDrained() {
	watched := map[string]bool{}
	for _, w := range s.watchers {
		if original, known := s.conversationOf(w.target); known {
			watched[original] = true
		}
	}
	for original, ended := range s.draining {
		if watched[original] || s.fullScans <= ended.scansAtEnd {
			continue
		}
		if s.anyOwedAgain(ended) {
			ended.scansAtEnd = s.fullScans
			s.draining[original] = ended
			continue
		}
		delete(s.draining, original)
	}
}

// anyOwedAgain asks owedAgain of every file dropped from a draining
// conversation, and forgets the drop of each one that is, so one file keeps the
// conversation for one more full scan and no longer. That bounds a file nothing
// can be learned about too: the scan offers it, and is the last to wait for it.
func (s *sidecar) anyOwedAgain(ended drainingConversation) bool {
	owed := false
	for path := range ended.drained {
		target, dormant := s.dormant[path]
		if !dormant {
			target = discover.Target{Path: path}
		}
		if s.owedAgain(ended, target) {
			delete(ended.drained, path)
			owed = true
		}
	}
	return owed
}

// drained reports whether a watched file of a conversation that is no longer
// active is owed nothing more, and where it stood; a file that is gone stood
// nowhere, and answers nil.
//
// THE BOUND IS THE LOST POLICY'S, REUSED RATHER THAN DUPLICATED:
//
//   - a detached run still tracked — held OPEN by the tracker, or awaiting the
//     store's word on whether it already settled — is owed a conclusion: its
//     own terminal, or LOST once its kind's silence window passes, so it stays
//     watched until the policy has one;
//   - a shell whose end a transcript stated is owed the terminal that end mints,
//     which is written at its spool's end (applyStated);
//   - durable bytes past the committed cursor are owed a read, and so is a file
//     that is shorter than the cursor or is another file under the same name:
//     the next read takes those from their start. A PARKED file is never read,
//     so neither of the two can ever be taken and neither keeps it;
//   - a transcript is owed its tail until it has been silent for the tracker's
//     agent-silence window, the same "an agent has stopped working on this"
//     bound the boot rewind's at-rest test uses: a vendor process that outlived
//     its shim may still be writing.
//
// A FILE THAT IS GONE IS OWED NOTHING. A file whose size cannot be read for any
// other reason is kept, and the failure is stated once.
func (s *sidecar) drained(path string, w *watched, now time.Time) (*drainedFile, bool) {
	if s.tracking(path) || s.endOwedAt(w.target) {
		return nil, false
	}
	if w.heal != nil {
		// A RE-DERIVATION IN PROGRESS IS OWED. Dropping it would leave the rows
		// the older conversion made wrong standing until the workspace is next
		// active; the stored cursor would resume it then, but nothing says when.
		return nil, false
	}
	fileID, info, err := tail.Examine(path)
	if err != nil {
		if disk.Gone(err) {
			return nil, true
		}
		s.stateDrainFailure(path, err)
		return nil, false
	}
	delete(s.drainFailures, path)
	if w.tailer.Offset() < info.Size() {
		return nil, false
	}
	known := w.tailer.FileID()
	replaced := known != "" && known != fileID
	if !s.parked[path] && (w.tailer.Offset() > info.Size() || replaced) {
		return nil, false
	}
	standing := s.standing(fileID, info)
	at := &standing
	switch w.target.Kind {
	case tail.KindSessionTranscript, tail.KindAgentTranscript, tail.KindWorkflowJournal:
		return at, now.Sub(info.ModTime()) > s.tracker.Windows().AgentSilence
	default:
		return at, true
	}
}

// stateDrainFailure states once per path per distinct error that a file could
// not be tested for having drained; it stays watched.
func (s *sidecar) stateDrainFailure(path string, err error) {
	detail := err.Error()
	bound := s.log.With(logging.Context{Operation: "watch-drop", Path: path, Level: "warn"})
	if !newFailure(s.drainFailures, path, detail) {
		bound.With(logging.Context{Level: "debug"}).LogVerbose("still cannot tell whether this file has drained; it stays watched: {cause}", logging.Values{"cause": err.Error()})
		return
	}
	bound.Log("cannot tell whether this file of an ended workspace has drained, so it stays watched: {cause}", logging.Values{"cause": err.Error()})
}

// drop stops watching one drained file and keeps it dormant, so a later
// activation reads it again from the cursor the store holds.
func (s *sidecar) drop(path string, w *watched) {
	s.unwatch(path)
	s.dormant[path] = w.target
	s.log.With(logging.Context{
		Operation: "watch-drop", Path: path, TaskID: w.target.TaskID, FileID: w.tailer.FileID(),
		Offset: logging.Off(w.tailer.Offset()),
	}).LogVerbose("dropped: its workspace's session ended and nothing more is owed from it ({kind})", logging.Values{"kind": w.target.Kind.String()})
}

// unwatch ends a file's watch.
func (s *sidecar) unwatch(path string) {
	delete(s.watchers, path)
	s.pickups.state(path)
}

// forgetWatched forgets a watched file that is gone and that no open run waits on.
// Trying it again would wake the loop every second for as long as its session
// lives. A file that comes back is found by its directory's change and read on
// from the cursor the store holds.
func (s *sidecar) forgetWatched(path string, w *watched) {
	s.unwatch(path)
	s.forgetDormant(path)
	s.log.With(logging.Context{
		Operation: "watch-vanished", Path: path, TaskID: w.target.TaskID, FileID: w.tailer.FileID(),
		Offset: logging.Off(w.tailer.Offset()),
	}).LogVerbose("no longer watched: the file is still gone and nothing is owed from it, so it is forgotten until it is found again", nil)
}

// forgetVanished forgets a file that was offered for watching but no longer
// exists: the vendor deleted it, or it is a spool link whose transcript is gone.
//
// A FILE THAT VANISHED IS AN ORDINARY END, NOT A FAULT, exactly as a vanished
// directory is to discovery (discover/change.go). Keeping it dormant
// offered it to watchTargets again on every tick that admitted dormant files,
// and each offer warned that its identity could not be read until the next
// full scan pruned it (2026-12-04: six deleted shell spools, warned once a
// second each). A file that appears under the name again is rediscovered by
// the next scan, or by the enumeration of the directory it appears in.
func (s *sidecar) forgetVanished(target, resolved discover.Target, err error) {
	s.forgetDormant(target.Path)
	s.log.With(logging.Context{
		Operation: "watch-vanished", Path: resolved.Path, TaskID: resolved.TaskID,
	}).LogVerbose("not watched: the file no longer exists, so it is forgotten until a scan finds it again: {cause}", logging.Values{"cause": err.Error()})
}

// pruneDormant forgets every dormant file a full scan no longer found, and the
// stated read failure of every file it no longer found, dormant or not. A
// vanished file offered for watching between scans is forgotten at once
// (forgetVanished). A file under a directory the scan could not read was not
// looked for, so it stays.
func (s *sidecar) pruneDormant(scanned []discover.Target) {
	present := make(map[string]bool, len(scanned))
	for _, target := range scanned {
		present[target.Path] = true
	}
	for path := range s.dormant {
		if present[path] {
			continue
		}
		if s.disc.Unread(path) {
			present[path] = true
			continue
		}
		s.forgetDormant(path)
	}
	s.held.forgetGoneFailures(present)
}

// forgetDormant forgets a file that is no longer there, and with it any drop on
// record and that discovery classified its name, so a file that appears under
// the name later is read like a new one.
func (s *sidecar) forgetDormant(path string) {
	delete(s.dormant, path)
	s.disc.Forget(path)
	for _, ended := range s.draining {
		delete(ended.drained, path)
	}
}

// requireLockDir asserts the one option the active-workspace probe cannot run
// without. An empty lock dir would probe relative paths that exist nowhere and
// read every workspace as closed, which is a sidecar that silently reads
// nothing.
func requireLockDir(options Options) {
	if options.LockDir == "" {
		panic(fmt.Sprintf("sidecar: Options.LockDir is empty; the active-workspace probe cannot find a shim's workspace lock (%+v)", options.StateDir))
	}
}
