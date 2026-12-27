package main

// settle.go — A SETTLED RUN IS NEVER TRACKED AGAIN, AND NEVER CONCLUDED LOST,
// BY THIS PROCESS OR ANY LATER ONE.
//
// THE DEFECT THIS EXISTS FOR (2026-09-30). A background shell's spool carried
// `EXIT=0`; the sidecar read it, wrote the run's terminal, and untracked it.
// The sidecar was then restarted. The new process resumed the spool at its
// committed cursor — PAST the marker it had already converted — so nothing it
// read said the run had ended, and it tracked the quiet spool afresh. Thirty
// minutes later it concluded the finished run LOST, and that LOST terminal
// superseded the real one in the store. Every way a run settles (its own
// terminator, a transcript's notification, a person's stop, an earlier LOST)
// lived only in the old process's memory.
//
// THE SETTLE IS DURABLE IN EXACTLY ONE PLACE, the run's `detached_work` row, so
// that is what decides. A watched detached run is not observed by the LOST
// policy until the store (GetRunSettlements) has said it has not ended; a run
// the record holds as ended is settled instead. A sweep's conclusions are put
// to the same question before any LOST terminal is minted, so a run another
// plane ended while it was tracked is settled rather than restated. Inside one
// process every settle goes through settleRun into the tracker's settled set,
// and observing a settled run panics.
//
// NO TIMER AND NO RETRY LOOP OF ITS OWN. A store that cannot answer leaves the
// run untracked in trackPending, and the next ordinary pass of watchTargets
// asks again.

import (
	"os"
	"sort"
	"time"

	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/stale"
	"zettel/shim-claude-sidecar/internal/storeclient"
)

// trackDetached queues the LOST policy's clock for a file that IS a detached
// run. A transcript is not one: it is an agent's own record, and its silence is
// not a conclusion about anything. The clock starts once the store has said the
// run has not already settled (resolvePendingTracking).
func (s *sidecar) trackDetached(target discover.Target, now time.Time) {
	if target.TaskID == "" || target.SessionID != "" {
		return
	}
	s.releasePreBoot(target.TaskID, s.owners.activityFor(target.TaskID))
	if s.tracker.Settled(target.Path) {
		// The run settled earlier in this process and its watcher was rebuilt
		// (a vanished file that came back, say). It is never tracked again.
		s.log.With(logging.Context{Operation: "lost-policy", Path: target.Path, TaskID: target.TaskID}).
			LogVerbose("this run already settled in this process; its rebuilt watcher does not track it again", nil)
		return
	}
	work := stale.Work{
		Path:          target.Path,
		TaskID:        target.TaskID,
		Kind:          target.Kind,
		OwnerAgentID:  s.owners.agentFor(target.TaskID),
		RunActivityID: s.owners.activityFor(target.TaskID),
	}
	if work.RunActivityID == "" {
		// A DETACHED FILE IS WATCHED ONLY ONCE ITS SPAWNING CALL CLAIMED IT
		// (resolveTarget), and that call IS the run the store is asked about. A
		// watched detached file with no run broke that invariant, and tracking
		// it blind is how a settled run gets concluded LOST.
		panic("sidecar: a watched detached run names no spawning call, so whether it settled cannot be asked: " + target.Path)
	}
	if info, err := os.Stat(target.Path); err == nil {
		work.LastActivityMs = info.ModTime().UnixMilli()
	}
	s.trackPending[target.Path] = work
}

// tracking reports whether a run is owed a conclusion: tracked by the LOST
// policy, or waiting for the store to say whether it already settled.
func (s *sidecar) tracking(path string) bool {
	if _, pending := s.trackPending[path]; pending {
		return true
	}
	return s.tracker.Open(path)
}

// settleRun is THE ONE WAY a run settles in this process: its own terminal
// made durable, a transcript's conclusion, a person's stop, or a LOST terminal
// made durable. The run leaves both the pending queue and the tracker and joins
// the tracker's settled set, so it is never tracked again. It answers whether
// the run was being tracked or awaiting its settlement.
func (s *sidecar) settleRun(path string) bool {
	_, pending := s.trackPending[path]
	delete(s.trackPending, path)
	open := s.tracker.Settle(path)
	return open || pending
}

// askSettlements asks the store which of runs the record holds as ended,
// answering each one's settlement. A run absent from the answer has not
// settled. An error is returned as is; storeclient owns its causal record.
func (s *sidecar) askSettlements(runs []string) (map[string]*storev1.RunSettlement, error) {
	ctx, cancel := s.rpcContext()
	defer cancel()
	settled, err := s.store.RunSettlements(ctx, runs)
	if err != nil {
		return nil, err
	}
	ended := make(map[string]*storev1.RunSettlement, len(settled))
	for _, run := range settled {
		ended[run.GetRunId()] = run
	}
	return ended, nil
}

// resolvePendingTracking asks the store, in one read, whether each run awaiting
// its settlement already ended, and either settles it (SettledByRecord, or
// settleRun for one tracked since before an outage) or starts its LOST clock
// (Observe).
//
// A STORE THAT CANNOT ANSWER LEAVES EVERY ONE OF THEM UNTRACKED, stated once at
// ERROR, and the next ordinary pass asks again. Guessing "not settled" is the
// defect this file exists to remove, and guessing "settled" would leave a
// live run unconcludable.
func (s *sidecar) resolvePendingTracking(now time.Time) {
	if len(s.trackPending) == 0 {
		return
	}
	paths := make([]string, 0, len(s.trackPending))
	unique := map[string]bool{}
	var runs []string
	for path, work := range s.trackPending {
		paths = append(paths, path)
		if !unique[work.RunActivityID] {
			unique[work.RunActivityID] = true
			runs = append(runs, work.RunActivityID)
		}
	}
	sort.Strings(paths)
	sort.Strings(runs)
	ended, err := s.askSettlements(runs)
	if err != nil {
		if s.interrupted(err) {
			s.log.With(logging.Context{Operation: "run-settlements", Repeat: logging.Repeat(len(paths))}).
				LogVerbose("shutdown interrupted the settlement read; {paths_length} detached run(s) stay untracked and the next boot asks again", logging.Values{"paths_length": len(paths)})
			return
		}
		s.log.With(logging.Context{Operation: "run-settlements", Level: "error", Repeat: logging.Repeat(len(paths))}).Log(
			"{paths_length} detached run(s) are not tracked: the store could not say whether they already settled, and tracking a settled run would conclude a finished run LOST; the next cycle asks again: {cause}", logging.Values{"paths_length": len(paths), "cause": err.Error()})
		return
	}
	for _, path := range paths {
		work := s.trackPending[path]
		delete(s.trackPending, path)
		settlement, settled := ended[work.RunActivityID]
		ms := settlement.GetEndedAtMs()
		switch {
		case settled && s.tracker.Open(path):
			// It was tracked before an outage, and ended on record during it: by
			// the shim's terminal, or by one of this process's own whose answer
			// was lost.
			s.settleRun(path)
			s.log.With(logging.Context{Operation: "run-settled", Path: path, TaskID: work.TaskID, ActivityID: work.RunActivityID}).
				Log("the record holds this tracked run as ended since production was last live (ended_at_ms={ms}); it can no longer be concluded LOST", logging.Values{"ms": ms})
			continue
		case settled:
			s.tracker.SettledByRecord(work, ms)
			continue
		}
		s.tracker.Observe(work, now.UnixMilli())
	}
}

// concludeLost turns a sweep's conclusions into the runs' LOST terminals, but
// only for runs the record does not already hold as ended, and settles each
// run once its terminal is durable.
//
// THE RECORD IS ASKED BEFORE ANYTHING IS MINTED. A run tracked here can still
// be ended by another plane (the shim's terminal, a notification it wrote)
// while its file goes quiet, and a LOST over it would supersede that ending —
// the store refuses one as an invariant violation. Such a run is settled, not
// concluded. A store that cannot answer mints nothing: production is suspended
// like any store failure, and the next cycle re-derives the conclusions.
//
// A CONCLUSION SETTLES ONLY ONCE ITS TERMINAL IS DURABLE. A write the store
// could not take leaves the run unsettled, so the next cycle restates it. A
// terminal the store can never accept is stated and not restated, and costs no
// other run of the sweep its own (writeLostTerminals).
func (s *sidecar) concludeLost(what string, conclusions []stale.Lost) {
	if len(conclusions) == 0 {
		return
	}
	unique := map[string]bool{}
	var runs []string
	for _, lost := range conclusions {
		if lost.RunActivityID != "" && !unique[lost.RunActivityID] {
			unique[lost.RunActivityID] = true
			runs = append(runs, lost.RunActivityID)
		}
	}
	sort.Strings(runs)
	ended := map[string]*storev1.RunSettlement{}
	if len(runs) > 0 {
		answered, err := s.askSettlements(runs)
		if err != nil {
			if !s.interrupted(err) {
				s.log.With(logging.Context{Operation: "lost-terminal", Level: "error", Repeat: logging.Repeat(len(conclusions))}).Log(
					"{conclusions_length} {what} conclusion(s) minted no LOST terminal: the store could not say whether their runs already settled, and a LOST over a settled run would supersede its real terminal; production is suspended and the next cycle re-derives them: {cause}", logging.Values{"conclusions_length": len(conclusions), "what": what, "cause": err.Error()})
			}
			s.noteStoreErr("run-settlements", err)
			return
		}
		ended = answered
	}
	var minting []stale.Lost
	for _, lost := range conclusions {
		settlement, settled := ended[lost.RunActivityID]
		if !settled {
			minting = append(minting, lost)
			continue
		}
		s.settleRun(lost.Path)
		s.log.With(logging.Context{
			Operation: "lost-terminal-settled", Path: lost.Path, TaskID: lost.TaskID,
			AgentID: lost.OwnerAgentID, ActivityID: lost.RunActivityID, Reason: string(lost.Reason),
		}).Log("no LOST terminal for this run: the record already holds it as ended (ended_at_ms={ms}), so it settled rather than went unseen (reason={lost_reason})", logging.Values{"ms": settlement.GetEndedAtMs(), "lost_reason": string(lost.Reason)})
	}
	var minted []lostTerminal
	var unspelled []string
	for _, lost := range minting {
		entries := s.lostEntries([]stale.Lost{lost})
		if len(entries) == 0 {
			// lostEntries stated why.
			unspelled = append(unspelled, lost.Path)
			continue
		}
		minted = append(minted, lostTerminal{taskID: lost.TaskID, run: lost.RunActivityID, path: lost.Path, entries: entries})
	}
	unanswered := len(minted)
	err := s.writeLostTerminals("inferred "+what, minted, func(one lostTerminal, stored bool) {
		unanswered--
		if stored {
			s.settleRun(one.path)
		}
	})
	if err != nil {
		if !s.interrupted(err) {
			s.log.With(logging.Context{Operation: "store-write", Level: "error", Repeat: logging.Repeat(unanswered)}).
				Log("{unanswered} LOST terminal(s) of the {what} were not written; production is suspended and the conclusions are restated on the next cycle: {cause}", logging.Values{"unanswered": unanswered, "what": what, "cause": err.Error()})
		}
		return
	}
	for _, path := range unspelled {
		s.settleRun(path)
	}
}

// lostTerminal is one run's LOST terminal. Its run was concluded and not read to
// an end, so it names no file position, and a write of it advances no cursor.
type lostTerminal struct {
	taskID, run string
	// path is the file the run was tracked by, empty for one that has none.
	path    string
	entries []*storev1.StoreEntry
}

// writeLostTerminals writes these runs' LOST terminals, and hands answered each
// run the store answered for: one whose terminal is stored, or one whose
// terminal it can never accept. Any other error ends the write, and the runs not
// handed over are the caller's still.
//
// ONE RUN'S REFUSED TERMINAL COSTS NO OTHER RUN ITS OWN. The store refuses a
// batch whole for one entry it can never accept, so a refused batch is written
// again in halves until the refused run is alone, and its defect is stated once.
func (s *sidecar) writeLostTerminals(what string, lost []lostTerminal, answered func(one lostTerminal, stored bool)) error {
	if len(lost) == 0 {
		return nil
	}
	var entries []*storev1.StoreEntry
	for _, one := range lost {
		entries = append(entries, one.entries...)
	}
	skips, err := s.storeWrite(what, &storev1.EntryBatch{Entries: entries})
	if err == nil {
		// Inferred records name no file, so a skip here is never catch-up
		// backlog: it is unexpected, and warned per entry.
		s.warnUnexpectedSkips(what, skips)
		for _, one := range lost {
			answered(one, true)
		}
		return nil
	}
	field, invalid := storeclient.InvalidRequest(err)
	if !invalid {
		return err
	}
	if len(lost) == 1 {
		s.log.With(logging.Context{
			Operation: "producer-defect", Level: "error", Path: lost[0].path,
			TaskID: lost[0].taskID, ActivityID: lost[0].run,
			RefusalKind: string(storeclient.RefusalInvalidRequest),
			RefusalSite: storeclient.WriteBatchSite,
			Field:       field, WriteIDs: writeIDsOf(entries),
		}).Log("the store refused this run's LOST terminal as an invalid_request ({what}), so the record of the run stays as it is; a retry of the same terminal cannot help: {cause}", logging.Values{"what": what, "cause": err.Error()})
		answered(lost[0], false)
		return nil
	}
	half := len(lost) / 2
	for _, part := range [][]lostTerminal{lost[:half], lost[half:]} {
		if err := s.writeLostTerminals(what, part, answered); err != nil {
			return err
		}
	}
	return nil
}

// holdLost answers whether a run is not to be concluded LOST yet: its spool cannot
// be read now, and its terminal would say that what the spool said before this
// process joined it was not observed. The tracker asks it of every run whose
// window expired (stale.Tracker.HoldWhile).
func (s *sidecar) holdLost(work stale.Work) bool {
	w := s.watchers[work.Path]
	if w == nil {
		return false
	}
	bound := s.log.With(logging.Context{Operation: "lost-terminal", Path: work.Path, TaskID: work.TaskID, AgentID: work.OwnerAgentID})
	return !s.resumeOutput(bound, w, work.RunActivityID)
}
