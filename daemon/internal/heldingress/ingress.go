package heldingress

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"zettel/daemon/internal/backoff"
	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/heldsubmit"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/intakegate"
	"zettel/daemon/internal/pathfollow"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptorigin"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/resolve/holds"
	"zettel/daemon/internal/sqlrows"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/stateroot"
	"zettel/logging/clock"
	"zettel/logging/logsite"
	"zettel/logging/shortage"
)

// The operation names this package's records carry.
const (
	opRun        = "daemon.heldingress.run"
	opIngest     = "daemon.heldingress.ingest"
	opDedupe     = "daemon.heldingress.dedupe"
	opDefer      = "daemon.heldingress.defer"
	opQuarantine = "daemon.heldingress.quarantine"
	opLost       = "daemon.heldingress.lost_reference"
	opRemove     = "daemon.heldingress.remove"
	opGate       = "daemon.heldingress.gate"
	opLock       = "daemon.heldingress.lock"
)

// retry is one refused entry's standing: how often it was refused and the
// refusal kinds already recorded at their own level. A refused entry is
// submitted again at the next sweep a change wakes (Run), except one whose
// hand-off failed, which waits its time out first (paceHandOff).
type retry struct {
	attempts int
	// recorded names every kind of refusal this entry was already recorded
	// under. A kind is stated once at its own level; its repeats are DEBUG.
	recorded map[string]bool
	// wait is what the entry's last refusal says it waits on, drawn on its
	// held-section card until the next attempt answers otherwise.
	wait holds.IngressWait
	// firstTry is the running first try a sweep is already woken by the end
	// of (awaitFirstTry); nil when the entry waits on none.
	firstTry <-chan struct{}
	// handOffs counts the hand-offs of the entry's question that failed, and
	// again is when the next may start; zero while none failed.
	handOffs int
	again    time.Time
}

// handOffFloor and handOffCeiling bound the wait before a question whose
// hand-off failed is handed over again, doubled per further failure. They are a
// cadence, not a bound on work: a hand-off that has to make a workspace takes
// 10.7s at the median and up to five and a half minutes on a busy host
// (workspace.DefaultCardQuestionBound, 2026-12-24), so the floor spares a
// passing fault a long wait and the ceiling keeps one that stands from making
// and undoing a workspace more than six times an hour. It is no longer, since
// every later prompt held for the workspace waits behind the question.
const (
	handOffFloor   = time.Minute
	handOffCeiling = 10 * time.Minute
)

// The kinds of deferral an entry can meet. Each is recorded at its own level
// ONCE per entry, so a condition that changes (a merge, then a cold gate) is
// still stated, and one that stands is not repeated on every retry.
const (
	kindUnregistered = "unregistered"
	kindLookupFailed = "lookup_failed"
	kindMerging      = "merging"
	// kindDisabled is a disabled workspace, which takes the entry once enabled.
	kindDisabled    = "workspace_disabled"
	kindColdGate    = "cold_gate"
	kindNoSession   = "no_session"
	kindMovedAway   = "moved_away"
	kindNotServed   = "not_served"
	kindFirstTry    = "first_try_running"
	kindUnread      = "reference_unread"
	kindFirstAnswer = "awaiting_first_answer"
	kindNotTaken    = "question_not_taken"
	// kindHandOff is a question whose hand-off failed, whatever failed in it.
	kindHandOff = "hand_off_failed"
	kindFault   = "fault"
)

// lostEntry is an entry whose reference can no longer be found. It is never
// submitted again: its card says so until the person has prompted the
// workspace once more, and it is then moved aside.
type lostEntry struct {
	ws ids.WorkspaceID
	// at is when the reference was found to be gone.
	at time.Time
	// wait is what its card says.
	wait holds.IngressWait
	// passed reports that a prompt the person sent WS after AT was accepted.
	passed bool
}

// ingress is the held-prompt ingress.
type ingress struct {
	deps Deps

	// mu serializes sweeps: Run is the one caller in production, but a sweep
	// must never interleave with another over the same files.
	mu sync.Mutex
	// retries is keyed by file path and forgotten when the file is gone. It is
	// in memory on purpose: a restart retries every entry at once, which is
	// exactly what a restart is for.
	retries map[string]retry
	// gate answers whether this daemon takes the intake at all.
	gate *intakegate.Gate
	// stated names the workspaces whose unaccepted entries the last sweep
	// stated to the held section, so a sweep that finds none of a workspace's
	// entries left states the empty list once.
	stated map[ids.WorkspaceID]bool
	// wakes holds one token once something this process itself knows of lets a
	// sweep do more, however often since the last sweep: a first try an entry
	// waits on has ended (awaitFirstTry), or the person prompted a workspace
	// with a lost entry (PersonPrompted).
	wakes chan struct{}

	// lostMu guards lost apart from mu, so an accepted prompt never waits for
	// a sweep.
	lostMu sync.Mutex
	// lost is keyed by file path and forgotten when the file is gone. A
	// restart looks for every reference again, and finds the same.
	lost map[string]*lostEntry

	// clock times the waits between sweeps a host shortage refused and between
	// a question's failed hand-offs.
	clock clock.Clock
	// hold and readFile are recordlock.HoldIn and os.ReadFile, a test's to
	// refuse.
	hold     func(path string) (*recordlock.Record, bool, error)
	readFile func(path string) ([]byte, error)
}

func removeFile(path string) error { return os.Remove(path) }

// Run sweeps until ctx is cancelled: once at start, so everything written
// while no daemon was serving is ingested as soon as this one starts, then at
// every change that can let an entry in.
//
// Five changes wake a sweep:
//   - an entry written into (or removed from) the directory, or the directory
//     made, seen on a kernel watch of the directory and its parent;
//   - this daemon starting or stopping to take the intake (IntakeChanged);
//   - this daemon starting or ceasing to serve a workspace while an entry
//     waits (ServingChanged);
//   - a change of the fleet while an entry waits (FleetChanges), which is
//     what clears every other condition a refused entry waits on;
//   - the end of a first try an entry waits on (awaitFirstTry), or a prompt
//     of the person's to a workspace with a lost entry (PersonPrompted).
//
// EVERY REGISTRATION IS TAKEN BEFORE THE SWEEP IT FOLLOWS, so a change that
// lands during a sweep is already pending and wakes the next one at once.
//
// TWO THINGS ARE TIMED, since no change need follow either. A SWEEP A HOST
// SHORTAGE CUT is taken again on the shortage's backoff (sqlrows.RefusedByShortage),
// and A QUESTION WHOSE HAND-OFF FAILED is handed over again on its own
// (paceHandOff).
func (i *ingress) Run(ctx context.Context) error {
	log := i.deps.Log.Global().With(dlog.Context{"dir": i.deps.Dir})
	// The directory's parent is followed too: its change is the directory
	// being made, which is never done here (see Sweep).
	changes, stop := pathfollow.Follow(ctx, log, filepath.Dir(i.deps.Dir), i.deps.Dir)
	defer stop()
	fleet, ackFleet := i.deps.FleetChanges(ctx)
	// sweptFleet ends the count of the fleet change that woke the last sweep.
	sweptFleet := func() {}
	log.Info(opRun, "watching the held-prompt ingress", dlog.Context{"glob": Glob, "reference_glob": ReferenceGlob})
	retry := hostshortage.NewRetry(i.clock, log, opRun, "a sweep of the held-prompt ingress")
	for {
		intake, serving := i.deps.IntakeChanged(), i.deps.ServingChanged()
		err := i.Sweep(ctx)
		if ctx.Err() == nil && sqlrows.RefusedByShortage(err) {
			if err := retry.Wait(ctx, err); err != nil {
				sweptFleet()
				log.Info(opRun, "stopped watching the held-prompt ingress during a host shortage", nil)
				return err
			}
			continue
		}
		if err == nil {
			retry.Recovered()
		}
		if err != nil && ctx.Err() == nil {
			// A sweep that fails removes nothing, so the next change meets
			// the same entries.
			log.Error(opRun, "a sweep of the held-prompt ingress failed", dlog.Context{"cause": err.Error()})
		}
		sweptFleet()
		sweptFleet = func() {}
		woke, err := i.awaitWake(ctx, changes, intake, serving, fleet, ackFleet)
		if woke == wokeByFleet {
			sweptFleet = ackFleet
		}
		if ctx.Err() != nil {
			log.Info(opRun, "stopped watching the held-prompt ingress", nil)
			return ctx.Err()
		}
		if err != nil {
			log.Error(opRun, "could not watch the held-prompt ingress; it takes no entry until the daemon restarts", dlog.Context{"cause": err.Error()})
			return err
		}
		log.Debug(opRun, "a change woke the held-prompt ingress", dlog.Context{"woke": woke})
	}
}

// The changes awaitWake answers as having woken a sweep.
const (
	wokeByDir     = "directory"
	wokeByIntake  = "intake"
	wokeByServing = "serving"
	wokeByFleet   = "fleet"
	wokeByItself  = "ingress"
)

// awaitWake waits for the next change that can let an entry in, answering
// which one woke it, the directory watch's error, or nothing once ctx ends. A
// change of the serving or of the fleet wakes a sweep only while an entry
// waits; one with nothing waiting is taken and waited past, the fleet's acked.
// A fleet change that wakes a sweep is acked by Run once that sweep has run.
func (i *ingress) awaitWake(ctx context.Context, dir <-chan error, intake, serving, fleet <-chan struct{}, ackFleet func()) (string, error) {
	for {
		select {
		case <-ctx.Done():
			return "", nil
		case err := <-dir:
			return wokeByDir, err
		case <-intake:
			return wokeByIntake, nil
		case <-serving:
			// ASKED FOR AGAIN BEFORE THE LOOK at what waits, so a change
			// between the two is not missed.
			serving = i.deps.ServingChanged()
			if i.waiting() {
				return wokeByServing, nil
			}
		case <-i.wakes:
			return wokeByItself, nil
		case _, ok := <-fleet:
			if !ok {
				return "", nil
			}
			if i.waiting() {
				return wokeByFleet, nil
			}
			ackFleet()
		}
	}
}

// awaitFirstTry wakes a sweep once DONE closes: the end of the first try of
// PATH's entry, which this process is still working on. The entry is left
// meanwhile, so one workspace's slow send never holds the others' entries up.
// Sweeps before the end wait on it once. The wait ends with CTX.
func (i *ingress) awaitFirstTry(ctx context.Context, path string, done <-chan struct{}) {
	standing := i.retries[path]
	if standing.firstTry == done {
		return
	}
	standing.firstTry = done
	i.retries[path] = standing
	inflight.Standing(func() {
		select {
		case <-done:
			i.wake()
		case <-ctx.Done():
		}
	})
}

// paceHandOff has the question of PATH's entry, whose hand-off just failed,
// handed over again only once its wait is out, and wakes a sweep then.
//
// A CHANGE OF THE FLEET CANNOT WAKE THE NEXT TRY, because a try can make one: a
// create that fails draws a workspace in the sidebar and takes it away again. A
// try woken by that would fail, change the fleet and wake the next, without end.
func (i *ingress) paceHandOff(ctx context.Context, path string) {
	standing := i.retries[path]
	standing.handOffs++
	wait := backoff.Doubling(handOffFloor, handOffCeiling, standing.handOffs)
	standing.again = i.clock.Now().Add(wait)
	i.retries[path] = standing
	due := i.clock.After(wait)
	inflight.Standing(func() {
		select {
		case <-due:
			i.wake()
		case <-ctx.Done():
		}
	})
}

// wake has Run sweep again.
func (i *ingress) wake() {
	select {
	case i.wakes <- struct{}{}:
	default:
	}
}

// PersonPrompted implements Ingress.
func (i *ingress) PersonPrompted(ws ids.WorkspaceID) {
	if i.passLost(ws, i.deps.Now()) {
		i.wake()
	}
}

// passLost records that the person sent WS, at AT, a prompt that was accepted,
// answering whether an entry that lost its reference before then is to be moved
// aside for it.
func (i *ingress) passLost(ws ids.WorkspaceID, at time.Time) bool {
	i.lostMu.Lock()
	defer i.lostMu.Unlock()
	passed := false
	for _, entry := range i.lost {
		if entry.ws == ws && entry.at.Before(at) {
			entry.passed, passed = true, true
		}
	}
	return passed
}

// lostAt answers the entry at PATH when its reference was found to be gone.
func (i *ingress) lostAt(path string) (lostEntry, bool) {
	i.lostMu.Lock()
	defer i.lostMu.Unlock()
	entry, ok := i.lost[path]
	if !ok {
		return lostEntry{}, false
	}
	return *entry, true
}

// forgetLost forgets every lost entry KEEP refuses.
func (i *ingress) forgetLost(keep func(path string) bool) {
	i.lostMu.Lock()
	defer i.lostMu.Unlock()
	for path := range i.lost {
		if !keep(path) {
			delete(i.lost, path)
		}
	}
}

// waiting reports whether an entry the queue refused is still on disk.
func (i *ingress) waiting() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.retries) > 0
}

// Sweep ingests every entry once, in the order they were sent.
//
// ONLY THE DAEMON THAT SERVES SWEEPS (intakegate): a joining successor and an
// incumbent whose handover has begun take nothing.
//
// A SWEEP IS EXCLUSIVE ACROSS DAEMONS, under a kernel lock held for its whole
// run. The gate alone cannot make it so: a sweep the incumbent began before
// its handover can still be submitting when the successor's gate opens, and
// an entry submitted by both -- the incumbent's claim of its key not yet
// accepted when the successor re-drives it -- would be delivered twice. The
// lock dies with its holder, so a daemon that crashed mid-sweep leaves nothing
// behind but its entries, which the next sweep takes under their keys.
//
// ORDER IS KEPT PER WORKSPACE: once one workspace's entry is left for a later
// sweep, every later entry for that workspace is left too, so a prompt is
// never delivered ahead of one its writer wrote before it. An entry whose
// reference is gone is not left for a later sweep, and holds nothing up.
func (i *ingress) Sweep(ctx context.Context) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.gate.Admits() {
		return nil
	}
	// THE LOCK NEVER CREATES THE DIRECTORY: the ingress is a directory in the
	// shared state root, which a client creates when it writes an entry, and
	// recreating it would put back a state root that was deleted under this
	// daemon (its own root watch would then read the recreation as another
	// directory). No directory is no entry, so there is nothing to sweep.
	lock, held, err := i.hold(i.deps.LockPath)
	if errors.Is(err, os.ErrNotExist) {
		i.deps.Log.Global().Debug(opLock, "the ingress directory does not exist; nothing has been written to sweep", dlog.Context{"dir": i.deps.Dir})
		return nil
	}
	if err != nil {
		return fmt.Errorf("take the sweep lock %q: %w", i.deps.LockPath, err)
	}
	if !held {
		i.deps.Log.Global().Debug(opLock, "another daemon is sweeping the ingress; this sweep takes nothing", dlog.Context{"lock": i.deps.LockPath})
		return nil
	}
	defer func() {
		if err := lock.Release(); err != nil {
			i.deps.Log.Global().Error(opLock, "could not release the sweep lock", dlog.Context{"lock": i.deps.LockPath, "cause": err.Error()})
		}
	}()
	matches, err := i.entryPaths()
	if err != nil {
		return err
	}
	present := make(map[string]bool, len(matches))
	sw := &sweep{waiting: map[string]bool{}, lookups: map[string]lookup{}, pending: map[ids.WorkspaceID][]holds.IngressEntry{}}
	for _, path := range matches {
		if err := ctx.Err(); err != nil {
			return err
		}
		present[path] = true
		// AN ENTRY A SHORTAGE KEPT UNREAD ENDS THE SWEEP: which workspace it
		// is for is unknown, so a later entry could be delivered ahead of it.
		if err := i.ingest(ctx, path, sw); err != nil {
			return err
		}
	}
	for path := range i.retries {
		if !present[path] {
			delete(i.retries, path)
		}
	}
	i.forgetLost(func(path string) bool { return present[path] })
	i.setAsidePassed(sw)
	i.statePending(sw.pending)
	for _, ws := range sw.movedAside {
		i.deps.PublishHost(ws)
	}
	return sw.refused
}

// entryPaths lists the ingress's entries in the order they were sent (entryOrder). It reads the directory
// itself, because filepath.Glob answers a directory it could not read as empty.
func (i *ingress) entryPaths() ([]string, error) {
	files, err := os.ReadDir(i.deps.Dir)
	if errors.Is(err, os.ErrNotExist) {
		// Removed since the lock was taken: no directory is no entry.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list the held-prompt entries: %w", err)
	}
	var paths []string
	for _, f := range files {
		for _, glob := range []string{Glob, ReferenceGlob} {
			matched, err := filepath.Match(glob, f.Name())
			if err != nil {
				return nil, fmt.Errorf("match %q: %w", glob, err)
			}
			if matched {
				paths = append(paths, filepath.Join(i.deps.Dir, f.Name()))
			}
		}
	}
	slices.SortFunc(paths, func(a, b string) int { return strings.Compare(entryOrder(a), entryOrder(b)) })
	return paths, nil
}

// setAsidePassed moves aside every entry this sweep met whose reference is gone
// and whose person has prompted its workspace since, a prompt this very sweep
// submitted included. Its card goes with the pending entries SW then states.
func (i *ingress) setAsidePassed(sw *sweep) {
	for _, met := range sw.lost {
		lost, ok := i.lostAt(met.path)
		if !ok || !lost.passed {
			continue
		}
		if !i.moveAside(met.log, met.path, "its reference is gone and the person has prompted the workspace since") {
			continue
		}
		i.forgetLost(func(path string) bool { return path != met.path })
		sw.pending[lost.ws] = slices.DeleteFunc(sw.pending[lost.ws], func(e holds.IngressEntry) bool { return e.Key == met.key })
		if len(sw.pending[lost.ws]) == 0 {
			delete(sw.pending, lost.ws)
		}
		met.log.Info(opQuarantine, "moved aside a held prompt that lost its reference, now that the person has prompted the workspace again", dlog.Context{
			"quarantine": i.deps.QuarantineDir,
		})
		sw.movedAside = append(sw.movedAside, lost.ws)
	}
}

// sweep is one sweep's working state.
type sweep struct {
	// waiting names the project directories with an entry left for a later
	// sweep in this one.
	waiting map[string]bool
	// lookups are this sweep's workspace lookups, by project directory, so a
	// workspace's entries are resolved once per sweep.
	lookups map[string]lookup
	// pending are the entries this sweep left unaccepted, by workspace, in
	// the order they were sent.
	pending map[ids.WorkspaceID][]holds.IngressEntry
	// refused is a host shortage that left an entry of this sweep waiting,
	// which Run takes the sweep again for.
	refused error
	// lost are the entries this sweep met whose reference is gone.
	lost []lostMet
	// movedAside are the workspaces an entry was moved aside of, whose clients
	// re-count the directory on the host push that follows.
	movedAside []ids.WorkspaceID
}

// lostMet is one entry a sweep met whose reference is gone.
type lostMet struct {
	path, key string
	log       dlog.Logger
}

// noteShortage keeps ERR as the sweep's refusal when it is a host shortage.
func (sw *sweep) noteShortage(err error) {
	if sqlrows.RefusedByShortage(err) {
		sw.refused = err
	}
}

// lookup is one project directory's workspace lookup.
type lookup struct {
	record workspacestate.Workspace
	err    error
}

// workspaceOf resolves DIR's workspace once per sweep.
func (i *ingress) workspaceOf(ctx context.Context, sw *sweep, dir string) (workspacestate.Workspace, error) {
	if got, ok := sw.lookups[dir]; ok {
		return got.record, got.err
	}
	record, err := i.deps.WorkspaceByDir(ctx, dir)
	sw.lookups[dir] = lookup{record: record, err: err}
	return record, err
}

// statePending tells the held section every workspace's unaccepted entries:
// each workspace this sweep left an entry of, and once more, empty, each one
// the previous sweep stated and this one left none of.
func (i *ingress) statePending(pending map[ids.WorkspaceID][]holds.IngressEntry) {
	for ws, entries := range pending {
		i.deps.Pending.SetIngressPending(ws, entries)
	}
	for ws := range i.stated {
		if _, still := pending[ws]; !still {
			i.deps.Pending.SetIngressPending(ws, nil)
		}
	}
	i.stated = make(map[ids.WorkspaceID]bool, len(pending))
	for ws := range pending {
		i.stated[ws] = true
	}
}

// leavePending records that ENTRY of workspace WS stays for a later sweep,
// waiting on WAIT.
func leavePending(sw *sweep, ws ids.WorkspaceID, entry decoded, wait holds.IngressWait) {
	sw.pending[ws] = append(sw.pending[ws], holds.IngressEntry{
		Key: entry.IdempotencyKey, Said: entry.said, QueuedAt: entry.queuedAt, Wait: wait,
	})
}

// behindEarlier is the wait of an entry left because an earlier entry of its
// workspace is still waiting.
var behindEarlier = holds.IngressWait{Kind: holds.IngressAwaitingIntake, Detail: "waits behind an earlier prompt of this workspace"}

// ingest handles one entry file. An entry of a registered workspace that the
// queue does not accept in this sweep is left in SW's pending entries.
func (i *ingress) ingest(ctx context.Context, path string, sw *sweep) error {
	log := i.deps.Log.Global().With(dlog.Context{"path": path})
	data, err := i.readFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Another daemon on this state root (a handover's successor) took
		// it between the glob and the read.
		log.Debug(opIngest, "the entry was gone before it was read", nil)
		return nil
	case shortage.Is(err):
		return fmt.Errorf("read the held-prompt entry %q: %w", path, err)
	case err != nil:
		log.Error(opIngest, "could not read a held-prompt entry; it stays for the next sweep", dlog.Context{"cause": err.Error()})
		return nil
	}
	entry, err := parse(filepath.Base(path), data)
	if err != nil {
		i.quarantine(log, path, err)
		return nil
	}
	dir := entry.ProjectDir
	log = log.With(dlog.Context{"project_dir": dir, "idempotency_key": entry.IdempotencyKey})
	record, lookupErr := i.workspaceOf(ctx, sw, dir)
	wlog := log
	if lookupErr == nil {
		wlog = i.deps.Log.WorkspaceOrCentral(record.Dir).With(dlog.Context{
			dlog.KeyWorkspaceID: string(record.ID), "path": path, "idempotency_key": entry.IdempotencyKey,
		})
		// AN ENTRY WHOSE REFERENCE IS GONE WAITS BEHIND NONE and is not
		// submitted again.
		if lost, ok := i.lostAt(path); ok && i.deps.ServesWorkspace(record.ID) {
			i.leaveLost(sw, record.ID, path, entry, lost, wlog)
			return nil
		}
	}
	if sw.waiting[dir] {
		log.Debug(opDefer, "an earlier entry for this workspace is still waiting, so this one waits behind it", nil)
		if lookupErr == nil {
			leavePending(sw, record.ID, entry, behindEarlier)
		}
		return nil
	}
	if lookupErr != nil {
		sw.waiting[dir] = true
		sw.noteShortage(lookupErr)
		level, kind := dlog.LevelError, kindLookupFailed
		if errors.Is(lookupErr, state.ErrNotFound) {
			level, kind = dlog.LevelWarn, kindUnregistered
		}
		i.deferEntry(log, level, path, kind, logsite.Msg("no workspace is registered at the entry's directory"), lookupErr)
		return nil
	}
	// ONLY THE DAEMON THAT SERVES THE WORKSPACE SUBMITS ITS ENTRY: the
	// submission goes past the server's not_yet_adopted refusal, and a
	// successor takes the intake while a workspace busy on its outgoing
	// daemon is still that daemon's.
	if !i.deps.ServesWorkspace(record.ID) {
		sw.waiting[dir] = true
		i.deferEntry(wlog, dlog.LevelInfo, path, kindNotServed, logsite.Msg("this daemon does not serve the entry's workspace yet; it waits for the workspace's adoption"),
			fmt.Errorf("heldingress: workspace %s is not served by this daemon", record.ID))
		leavePending(sw, record.ID, entry, i.retries[path].wait)
		return nil
	}

	if standing := i.retries[path]; i.clock.Now().Before(standing.again) {
		sw.waiting[dir] = true
		wlog.Debug(opDefer, "the question's last hand-off failed and its wait is not out, so it is not handed over yet", dlog.Context{
			"failed_hand_offs": standing.handOffs, "again_at": standing.again,
		})
		leavePending(sw, record.ID, entry, standing.wait)
		return nil
	}

	// The submission RE-DRIVES the attempt the client gave up on, so an
	// already-accepted key is the expected answer, not an anomaly.
	submitCtx, cancel := clock.System{}.WithTimeout(ctx, i.deps.SubmitBound)
	answer, err := i.deps.Prompts.SubmitHeld(submitCtx, heldsubmit.Prompt{
		Workspace: record, Key: entry.IdempotencyKey, Said: entry.said, Origin: entry.origin, Delivery: entry.delivery, Reference: entry.reference,
	})
	cancel()
	var gone *heldsubmit.LostReferenceError
	if errors.As(err, &gone) {
		wlog.Warn(opLost, "what a held prompt referred to can no longer be found, so the prompt is not delivered; its card says so", dlog.Context{
			"cause": gone.Cause.Error(), "reference": entry.reference.String(), "queued_at": entry.QueuedAt,
		})
		lost := lostEntry{ws: record.ID, at: i.deps.Now(), wait: holds.IngressWait{Kind: holds.IngressRefused, Detail: gone.Detail}}
		i.lostMu.Lock()
		i.lost[path] = &lost
		i.lostMu.Unlock()
		delete(i.retries, path)
		i.leaveLost(sw, record.ID, path, entry, lost, wlog)
		return nil
	}
	// THE ANSWER IS RECORDED ONCE THE ENTRY IS GONE (announce, below): a
	// reader that waits on the record finds the ingress already without it.
	var announce func()
	switch {
	case errors.Is(err, prompthandler.ErrDuplicateSubmission):
		announce = func() {
			wlog.Info(opDedupe, "the held prompt was already accepted under its idempotency key, so it is not delivered twice", nil)
		}
	case err != nil:
		sw.waiting[dir] = true
		var running *prompthandler.InFlightError
		if errors.As(err, &running) {
			i.awaitFirstTry(ctx, path, running.Done)
		}
		kind := refusalKind(err)
		level := dlog.LevelError
		if kind != kindFault && kind != kindHandOff {
			level = dlog.LevelInfo
		}
		if kind == kindHandOff {
			// Its own wait wakes the sweep that tries it again, a host
			// shortage's included.
			i.paceHandOff(ctx, path)
		} else {
			sw.noteShortage(err)
		}
		i.deferEntry(wlog, level, path, kind, logsite.Msg("the queue did not accept the held prompt; it stays for a later sweep"), err)
		leavePending(sw, record.ID, entry, i.retries[path].wait)
		return nil
	default:
		announce = func() {
			wlog.Info(opIngest, "ingested a held prompt into the queue", dlog.Context{
				"turn":        string(answer.Outcome.Turn),
				"recognition": int(answer.Outcome.Recognition),
				"delivered":   answer.Outcome.Disposition.Delivered,
				"held":        answer.Outcome.Disposition.Parked(),
				"revised":     answer.Revised,
				"reference":   entry.reference.String(),
				"origin":      entry.origin.String(),
				"delivery":    entry.delivery.String(),
				"queued_at":   entry.QueuedAt,
			})
		}
	}
	delete(i.retries, path)
	if promptorigin.UserSent(entry.origin) {
		// A held prompt of the person's is one they sent when it was queued:
		// one sent before an earlier one's reference was found to be gone says
		// nothing about their having seen that.
		i.passLost(record.ID, entry.queuedAt)
	}
	// The queue answered the entry, so the held section stops drawing it now
	// rather than at the end of the sweep.
	i.deps.Pending.DropIngress(record.ID, entry.IdempotencyKey)
	if err := i.deps.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		// The prompt IS in the queue. The file left behind is resubmitted by
		// the next sweep under the same key and answered as a duplicate, so
		// the failure costs a record, never a second delivery.
		wlog.Error(opRemove, "could not remove an ingested held-prompt entry", dlog.Context{"cause": err.Error()})
	}
	announce()
	i.deps.PublishHost(record.ID)
	return nil
}

// leaveLost leaves the entry at PATH, whose reference is gone as LOST says,
// drawn on its card and holding no later entry up.
func (i *ingress) leaveLost(sw *sweep, ws ids.WorkspaceID, path string, entry decoded, lost lostEntry, log dlog.Logger) {
	leavePending(sw, ws, entry, lost.wait)
	sw.lost = append(sw.lost, lostMet{path: path, key: entry.IdempotencyKey, log: log})
}

// waitOf is what an entry the queue refused under KIND waits on, as its card
// draws it.
func waitOf(kind string) holds.IngressWait {
	switch kind {
	case kindNoSession:
		return holds.IngressWait{Kind: holds.IngressNoSession}
	case kindDisabled:
		return holds.IngressWait{Kind: holds.IngressRefused, Detail: "the workspace is disabled; this prompt waits until it is enabled"}
	case kindMerging:
		return holds.IngressWait{Kind: holds.IngressMerge}
	case kindColdGate:
		return holds.IngressWait{Kind: holds.IngressColdGate}
	case kindMovedAway, kindNotServed:
		return holds.IngressWait{Kind: holds.IngressMovedAway}
	case kindFirstTry:
		return holds.IngressWait{Kind: holds.IngressAwaitingIntake, Detail: "its first send is still being handled"}
	case kindUnread:
		return holds.IngressWait{Kind: holds.IngressAwaitingIntake, Detail: "the conversation it refers to cannot be read yet"}
	case kindFirstAnswer:
		return holds.IngressWait{Kind: holds.IngressAwaitingIntake, Detail: "waits for the chat's first answer"}
	case kindNotTaken:
		return holds.IngressWait{Kind: holds.IngressRefused, Detail: "the workspace answering this card's questions did not take it yet, and the daemon keeps trying"}
	case kindFault, kindHandOff:
		return holds.IngressWait{Kind: holds.IngressRefused, Detail: "the daemon could not queue this prompt and keeps trying"}
	}
	// The lookup kinds name no workspace, so no card is drawn for them.
	return holds.IngressWait{Kind: holds.IngressAwaitingIntake}
}

// refusalKind names the ANSWER about a standing condition — a merge in
// flight, a cold gate, no session, the workspace's move sealed toward another
// daemon, the entry's own first try still running, a conversation not readable
// yet, a chat's first answer, a workspace that did not take a question —
// kindHandOff for a question's failed hand-off, or kindFault for anything else.
// Each standing condition clears on its own, so the entry simply waits it out.
//
// A FAILED HAND-OFF IS ITS OWN KIND WHATEVER ITS CAUSE: a session missing or a
// merge in it is of the workspace the hand-off was making, not of the entry's.
func refusalKind(err error) string {
	var running *prompthandler.InFlightError
	var notTaken *heldsubmit.NotTakenError
	var handOff *heldsubmit.HandOffFailedError
	switch {
	case errors.As(err, &running):
		return kindFirstTry
	case errors.As(err, &handOff):
		return kindHandOff
	case errors.Is(err, heldsubmit.ErrReferenceUnread):
		return kindUnread
	case errors.Is(err, heldsubmit.ErrAwaitingFirstAnswer):
		return kindFirstAnswer
	case errors.As(err, &notTaken):
		return kindNotTaken
	case errors.Is(err, promptqueue.ErrMerging):
		return kindMerging
	case errors.Is(err, promptqueue.ErrWorkspaceDisabled):
		return kindDisabled
	case errors.Is(err, promptqueue.ErrColdGate):
		return kindColdGate
	case errors.Is(err, promptqueue.ErrNoSession):
		return kindNoSession
	case errors.Is(err, bounce.ErrMovedAway):
		return kindMovedAway
	default:
		return kindFault
	}
}

// deferEntry records that an entry was left for a later sweep, which the next
// change of the fleet wakes, or a failed hand-off's own wait (Run). The first deferral of an entry under each
// KIND is recorded at the given level; a repeat of a kind already stated is
// DEBUG, because the standing condition was already said once and a record
// per retry would only repeat it.
func (i *ingress) deferEntry(log dlog.Logger, level, path, kind string, message logsite.Message, cause error) {
	standing := i.retries[path]
	standing.attempts++
	standing.wait = waitOf(kind)
	first := !standing.recorded[kind]
	if first {
		if standing.recorded == nil {
			standing.recorded = map[string]bool{}
		}
		standing.recorded[kind] = true
	}
	i.retries[path] = standing
	fields := dlog.Context{"cause": cause.Error(), "kind": kind, "attempts": standing.attempts}
	if first {
		log.Log(level, opDefer, message, fields)
		return
	}
	log.Log(dlog.LevelDebug, opDefer, message, fields)
}

// quarantine moves a malformed entry aside, where a person can still read what
// was written. Its prompt never reaches the queue, so it is a WARNING naming
// why.
//
// THE WARNING IS WRITTEN ONLY ONCE THE ENTRY HAS MOVED. It states a completed
// quarantine, so a reader who sees it finds the file under quarantine/; a move
// that fails is an ERROR instead, with the malformation named beside it.
func (i *ingress) quarantine(log dlog.Logger, path string, cause error) {
	if i.moveAside(log, path, cause.Error()) {
		log.Warn(opQuarantine, "quarantined a malformed held-prompt entry", dlog.Context{"cause": cause.Error()})
	}
}

// moveAside renames the entry at PATH, which will never be submitted because
// of BECAUSE, into the quarantine directory, answering whether it moved. A
// failure is recorded here, and the entry stays for the next sweep.
func (i *ingress) moveAside(log dlog.Logger, path, because string) bool {
	if err := stateroot.MkdirBelow(filepath.Dir(i.deps.QuarantineDir), i.deps.QuarantineDir, 0o755); err != nil {
		log.Error(opQuarantine, "could not create the quarantine directory for a held-prompt entry; it stays for the next sweep",
			dlog.Context{"cause": because, "error": err.Error()})
		return false
	}
	if err := os.Rename(path, filepath.Join(i.deps.QuarantineDir, filepath.Base(path))); err != nil {
		log.Error(opQuarantine, "could not quarantine a held-prompt entry; it stays for the next sweep",
			dlog.Context{"cause": because, "error": err.Error()})
		return false
	}
	return true
}

// Compile-time proof that ingress is an Ingress.
var _ Ingress = (*ingress)(nil)
