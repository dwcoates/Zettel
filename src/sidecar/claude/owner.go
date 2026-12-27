// owner.go resolves WHICH CALL a task spool belongs to.
//
// A SPOOL PATH IS A LOCATION, NEVER AN IDENTITY (see internal/discover): the
// spool layout embeds the harness's RUNTIME session id, which disagrees with the
// transcript's whenever a session was resumed. So a spool's owner is looked up
// by task id against the spawning call the converter read out of a tool result,
// and nothing else — filename similarity is deliberately not evidence and is
// never consulted.
//
// THE CONVERTER IS WHERE THE EVIDENCE ARRIVES, and it reports it through one
// callback per observation (Observer, below) rather than through a map two
// packages share. Owner resolution itself lives here, in the root package,
// because it is a fact about FILES rather than about records.
package main

import (
	"maps"
	"os"
	"slices"

	"zettel/logging/logsite"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/disk"
	"zettel/shim-claude-sidecar/internal/handler"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/storeclient"
	"zettel/shim-claude-sidecar/internal/tail"
)

// Observer is the callback interface the converter uses to report what it
// learns from a tool result: which task a spawning call opened, which agent the
// spawn created, and where that task's output is being written.
//
// ONE CALL PER OBSERVATION, NO SHARED MUTABLE STATE. The converter never sees
// this index and the index never sees a record; the only thing crossing the
// seam is the observation itself.
type Observer interface {
	// TaskSpawned reports a spawning call and the task it opened. toolUseID is
	// the spawning call's activity id — which IS the created agent's AgentId
	// under the cross-plane minting rule, so no separate id is reported —
	// ownerAgentID the agent whose book the spawn happened in, outputPath the
	// spool the task writes to when the vendor named one, and backgrounded
	// whether the spawn went to the background.
	//
	// BACKGROUNDED TRAVELS RATHER THAN BEING RE-DERIVED. Only the converter sees
	// the launch result that states it, and the reader's own alternative — an a*
	// task id, or a spool target carrying a task id — is a second reading of the
	// same fact, which is how the two halves of the seam come to disagree.
	TaskSpawned(taskID, toolUseID, ownerAgentID, outputPath string, backgrounded bool, workspaceDir, workspaceID, claudeSessionID string, launch handler.LaunchSite)

	// TaskStopped reports that a person stopped a task. The reader owns what
	// that means: the terminal is minted by the spool's handler, which is the
	// only thing holding the output the terminal owes.
	TaskStopped(taskID string)

	// ShellConcluded reports the vendor's task notification for a detached
	// shell run. The reader writes the run's one terminal from its spool.
	ShellConcluded(taskID, status string, atMs int64)
}

var _ Observer = (*sidecar)(nil)

// TaskSpawned implements Observer for the sidecar.
func (s *sidecar) TaskSpawned(taskID, toolUseID, ownerAgentID, outputPath string, backgrounded bool, workspaceDir, workspaceID, claudeSessionID string, launch handler.LaunchSite) {
	s.spawned("", taskID, toolUseID, ownerAgentID, outputPath, backgrounded, workspaceDir, workspaceID, claudeSessionID, launch)
}

// spawned takes one spawn. SOURCE is the reason its record states, naming where
// the spawn was learned of when no transcript stated it ("" when one did).
func (s *sidecar) spawned(source, taskID, toolUseID, ownerAgentID, outputPath string, backgrounded bool, workspaceDir, workspaceID, claudeSessionID string, launch handler.LaunchSite) {
	if workspaceDir == "" || workspaceID == "" || claudeSessionID == "" {
		s.log.With(logging.Context{
			Operation: "record-spawn", TaskID: taskID, ActivityID: toolUseID,
			AgentID: ownerAgentID, Path: outputPath, Reason: source, Level: "error",
		}).Log("spawn observation rejected: workspace directory, workspace id, and transcript session are all required", nil)
		return
	}
	normalizedOutput := discover.Normalize(outputPath)
	if normalizedOutput != "" {
		s.log.RegisterFile(logging.Context{
			Path: normalizedOutput, WorkspaceDir: workspaceDir,
			WorkspaceID: workspaceID, ClaudeSessionID: claudeSessionID,
		})
	}
	s.owners.observe(observation{
		source:          source,
		taskID:          taskID,
		activityID:      toolUseID,
		agentID:         ownerAgentID,
		mainAgentID:     ownerAgentID,
		outputPath:      normalizedOutput,
		backgrounded:    backgrounded,
		workspaceDir:    workspaceDir,
		workspaceID:     workspaceID,
		claudeSessionID: claudeSessionID,
	})
	// A SPAWN IS WHAT A HELD STOP OR NOTIFICATION WAITS FOR: the terminal is keyed
	// on the spawning call. A run that is over writes nothing more, so on a reader
	// that learned of its end before its launch (a restart catching up on a large
	// transcript) no batch of its spool would ever apply the fact.
	s.applyStated(taskID)
	// A SHELL FROM BEFORE THIS BOOT WHOSE SPOOL IS GONE can be concluded by
	// nothing that reads files (preboot.go).
	s.holdPreBoot(taskID, toolUseID, ownerAgentID, normalizedOutput, backgrounded, launch)
	s.offerSpool(taskID, normalizedOutput)
}

// TaskStopped implements Observer for the sidecar.
//
// A STOP IS A FACT ABOUT A RUN, AND A RUN IS A FILE HERE. So the stop is routed
// to that file's reader if it has one, and REMEMBERED against the task if it
// does not: a spool is frequently written before the transcript line naming it,
// and a stop arriving in that window must not be dropped just because the spool
// is still held. One pending value per task, applied when the spool is claimed.
func (s *sidecar) TaskStopped(taskID string) {
	if taskID == "" {
		s.log.With(logging.Context{Operation: "task-stopped", Level: "error"}).
			Log("task stop reported with no task id; it names no run and cannot be attributed", nil)
		return
	}
	s.stopped[taskID] = statedEnd{atMs: s.now().UnixMilli(), scansAt: s.scansBegun}
	s.log.With(logging.Context{Operation: "task-stopped", TaskID: taskID}).
		Log("task stop recorded; the run's terminal is minted by its spool's reader", nil)
	s.applyStated(taskID)
}

// TaskConcluded records that a transcript settled a backgrounded agent run
// itself (its task notification, or an agent TaskStop). A concluded run is
// never later adjudicated LOST: its spool is settled now if it is being read,
// and when it is claimed otherwise.
func (s *sidecar) TaskConcluded(taskID string) {
	if taskID == "" {
		s.log.With(logging.Context{Operation: "task-concluded", Level: "error"}).
			Log("run conclusion reported with no task id; it names no run and cannot be attributed", nil)
		return
	}
	s.concluded[taskID] = struct{}{}
	s.applyConclusion(taskID)
}

// applyConclusion untracks a concluded run's spool from the LOST policy, if the
// spool is being read and still tracked.
func (s *sidecar) applyConclusion(taskID string) {
	if _, ok := s.concluded[taskID]; !ok {
		return
	}
	path, watched := s.spoolForTask(taskID)
	if !watched || !s.tracking(path) {
		return
	}
	s.settleRun(path)
	s.log.With(logging.Context{Operation: "run-concluded", TaskID: taskID, Path: path}).
		Log("the run was settled by its transcript; it can no longer be concluded LOST", nil)
}

// inferredTerminal is a terminal the reader mints from a fact a TRANSCRIPT
// stated (a person's stop, the vendor's notification) rather than one read off
// the run's own file, for commitInferredTerminal.
type inferredTerminal struct {
	// what names the terminal in the log ("cancelled terminal").
	what string
	// fact names the pending fact it retires ("stop").
	fact string
	// retry says when a refused write is tried again.
	retry string
	// path is the run's spool, empty when the run has none.
	path string
	// run is the spawning call's activity id the terminal is keyed on.
	run string
	// retire forgets the pending fact, once the terminal is DURABLE.
	retire func()
	// withdrawn, if any, is told that the shutdown withdrew the write.
	withdrawn func()
	// refused, if any, is told that the store can never accept the terminal, so
	// the fact is applied no more.
	refused func()
}

// commitInferredTerminal writes an inferred terminal and, once it is DURABLE,
// retires the pending fact and stops tracking the run's spool.
//
// THE PENDING FACT IS RETIRED ONLY ON A DURABLE WRITE: a fact forgotten against
// a refused write would be a run that is neither ended nor waiting to be. A
// shutdown withdrawing the write is not the store failing — storeWrite has
// already stated the one INFO `shutdown` record, the fact stays pending, and the
// next boot re-reads the same bytes and re-applies it — so it returns quietly.
// An inferred terminal names no file, so a book-conflict skip on it is
// unexpected and warned, never folded into a catch-up summary.
func (s *sidecar) commitInferredTerminal(bound *logging.Bound, t inferredTerminal, entries []*storev1.StoreEntry) {
	if len(entries) == 0 {
		// The minting side already stated why it refused.
		return
	}
	skips, err := s.storeWrite(t.what, &storev1.EntryBatch{Entries: entries})
	if err != nil {
		if s.interrupted(err) {
			if t.withdrawn != nil {
				t.withdrawn()
			}
			return
		}
		if field, invalid := storeclient.InvalidRequest(err); invalid && t.refused != nil {
			// A PRODUCER DEFECT, NOT AN OUTAGE (ruling R-S2, as in writeLostTerminals): the same
			// terminal would be refused at every end of the spool and every sweep.
			t.refused()
			bound.With(logging.Context{
				Operation: "producer-defect", Level: "error", ActivityID: t.run,
				RefusalKind: string(storeclient.RefusalInvalidRequest),
				RefusalSite: storeclient.WriteBatchSite,
				Field:       field, WriteIDs: writeIDsOf(entries),
			}).Log("the store refused the {what} as an invalid_request; a retry of the same record cannot help, so the {fact} is applied no more and the run keeps the ending it has: {cause}", logging.Values{"what": t.what, "fact": t.fact, "cause": err.Error()})
			return
		}
		bound.With(logging.Context{Level: "error"}).Log(
			"the {what} was not committed; the {fact} stays pending and is {retry}: {cause}", logging.Values{"what": t.what, "fact": t.fact, "retry": t.retry, "cause": err.Error()})
		return
	}
	s.warnUnexpectedSkips(t.what, skips)
	t.retire()
	if t.path != "" {
		s.settleRun(t.path)
	}
	bound.With(logging.Context{ActivityID: t.run}).Log("{what} minted and committed entries={entries_length}", logging.Values{"what": t.what, "entries_length": len(entries)})
}

// spoolForTask answers the watched file that IS a task's run.
//
// BY THE OWNER'S AUTHORITATIVE OUTPUT PATH FIRST, and by the watcher's own task
// id otherwise — both single indexed lookups, and neither of them a guess from
// filename similarity, which owner.go's header rules out as evidence.
func (s *sidecar) spoolForTask(taskID string) (string, bool) {
	if path := s.owners.outputFor(taskID); path != "" {
		if _, ok := s.watchers[path]; ok {
			return path, true
		}
	}
	for path, w := range s.watchers {
		if w.target.TaskID == taskID && w.target.SessionID == "" {
			return path, true
		}
	}
	return "", false
}

// observation is one authoritative spawn, as reported by the converter.
type observation struct {
	// source is the reason the spawn's record states (sidecar.spawned).
	source     string
	taskID     string
	activityID string
	// agentID is the agent whose book the spawn happened in — the SPAWNER. The
	// spawned agent's identity is activityID, so it is not stored twice.
	agentID    string
	outputPath string
	// mainAgentID is the agent whose stream carried the spawn.
	mainAgentID string
	// backgrounded reports that the spawn ran in the background, which is what
	// makes a subagent its own top_level rather than the spawner's.
	backgrounded    bool
	workspaceDir    string
	workspaceID     string
	claudeSessionID string
}

// ownerIndex maps a task id to the call that spawned it.
//
// It holds ONE entry per open spawn, keyed by task id, plus the same entry
// reachable by output path when the vendor named one. Both are single indexed
// lookups; nothing here walks a lineage or accumulates per-record state.
type ownerIndex struct {
	byTask   map[string]observation
	byOutput map[string]string // resolved output path -> task id
	// backgroundedCalls remembers, by the SPAWNING CALL's activity id, that the
	// spawn ran in the background.
	//
	// A BACKGROUNDED SUBAGENT IS SEEN TWICE, and only one of the two sightings
	// names a task. Its transcript arrives as an `a*` task SPOOL, which is keyed
	// by task id, AND as a `subagents/agent-<id>.jsonl` SIDECHAIN, which names
	// no task at all — its only identity is the spawning call the meta file
	// states. A backgrounded flag reachable only by task id therefore answered
	// false for the sidechain, and the two planes' writes for ONE agent carried
	// DIFFERENT top_level: the subagent itself from the spool, the session's
	// main agent from the sidechain. This index is what makes the two agree.
	backgroundedCalls map[string]bool
	// conflicts records a task id two different spawns claimed. A conflicted
	// task resolves to nothing: guessing between two claims is how one run's
	// output lands in another run's card.
	conflicts map[string]bool
	// refused remembers, by spool path, the refusal already stated for it.
	//
	// A REFUSAL IS A CONDITION, NOT AN EVENT. A refused spool is never read, so
	// every rescan resolves it again; without this each pass restated the same
	// ERROR for as long as the file existed.
	refused map[string]string
	log     *logging.Bound
}

func newOwnerIndex(log *logging.Bound) *ownerIndex {
	return &ownerIndex{
		byTask:            map[string]observation{},
		byOutput:          map[string]string{},
		backgroundedCalls: map[string]bool{},
		conflicts:         map[string]bool{},
		refused:           map[string]string{},
		log:               log,
	}
}

// observe records one spawn.
//
// A CONFLICT IS ITS OWN OPERATION (`record-spawn-conflict`): it is the branch
// that makes a task permanently unresolvable, and sharing `record-spawn` with an
// ordinary rejection left the two findable only by their prose.
func (o *ownerIndex) observe(obs observation) {
	bound := o.log.With(logging.Context{
		Operation: "record-spawn", TaskID: obs.taskID, ActivityID: obs.activityID,
		AgentID: obs.agentID, Path: obs.outputPath, Reason: obs.source,
		WorkspaceDir: obs.workspaceDir, WorkspaceID: obs.workspaceID,
		ClaudeSessionID: obs.claudeSessionID,
	})
	if obs.taskID == "" || obs.activityID == "" {
		bound.With(logging.Context{Level: "error"}).Log("spawn observation rejected: it names no task or no spawning call", nil)
		return
	}
	if prior, ok := o.byTask[obs.taskID]; ok {
		if prior.activityID != obs.activityID {
			o.conflicts[obs.taskID] = true
			bound.With(logging.Context{Operation: "record-spawn-conflict", Level: "error"}).Log(
				"CONFLICTING spawn observation: task already claimed by call {prior_activity_id}; it resolves to nothing rather than to a guess", logging.Values{"prior_activity_id": prior.activityID})
			return
		}
		bound.LogVerbose("spawn observation re-reported by the same call", nil)
		return
	}
	o.byTask[obs.taskID] = obs
	if obs.backgrounded {
		o.backgroundedCalls[obs.activityID] = true
	}
	if obs.outputPath != "" {
		o.byOutput[obs.outputPath] = obs.taskID
	}
	bound.Log("spawn recorded: the task's output belongs to this call", nil)
}

// resolve returns the spawn that owns a spool, and whether it is known.
//
// THE TWO REFUSALS ARE DISTINCT BRANCHES: `resolve-spool-owner-conflicted` is a
// task two calls claim, `resolve-spool-owner-path-mismatch` is a spool whose
// authoritative output is a different file. They are fixed differently, so a
// reader must be able to filter for one without reading sentences.
func (o *ownerIndex) resolve(target discover.Target) (observation, bool) {
	bound := o.log.With(logging.Context{Operation: "resolve-spool-owner", Path: target.Path, TaskID: target.TaskID})
	if o.conflicts[target.TaskID] {
		o.refuse(bound, target.Path, "resolve-spool-owner-conflicted", logsite.Msg("owner resolution refused: two calls claim this task"), nil)
		return observation{}, false
	}
	// An exact output path is the strongest evidence: the vendor named this
	// file, so no id comparison is needed at all.
	if taskID, ok := o.byOutput[target.Path]; ok {
		if taskID != target.TaskID {
			o.refuse(bound, target.Path, "resolve-spool-owner-path-mismatch",
				logsite.Msg("owner resolution refused: this exact output path is recorded for task {recorded_task_id}"), logging.Values{"recorded_task_id": taskID})
			return observation{}, false
		}
		bound.LogVerbose("owner resolved by exact output path", nil)
		return o.byTask[taskID], true
	}
	if obs, ok := o.byTask[target.TaskID]; ok {
		if obs.outputPath != "" && obs.outputPath != target.Path {
			o.refuse(bound, target.Path, "resolve-spool-owner-path-mismatch",
				logsite.Msg("owner resolution refused: the task's authoritative output path is {output_path}"), logging.Values{"output_path": obs.outputPath})
			return observation{}, false
		}
		bound.LogVerbose("owner resolved by task id", nil)
		return obs, true
	}
	bound.LogVerbose("owner unknown: no spawn has been observed for this task yet", nil)
	return observation{}, false
}

// refuse states a refusal at ERROR the first time it is true of a path, and
// verbosely on every rescan that finds it true again.
func (o *ownerIndex) refuse(bound *logging.Bound, path, operation string, message logsite.Message, values logging.Values) {
	if o.refused[path] == operation {
		bound.With(logging.Context{Operation: operation}).LogVerboseMessage(message, withAlreadyStated(values))
		return
	}
	o.refused[path] = operation
	bound.With(logging.Context{Operation: operation, Level: "error"}).LogMessage(message, values)
}

// withAlreadyStated is VALUES plus the fact that the refusal was stated before
// for this spool, which a repeat's record carries as context where the printf
// form appended it to the sentence.
func withAlreadyStated(values logging.Values) logging.Values {
	out := logging.Values{"already_stated": true}
	for k, v := range values {
		out[k] = v
	}
	return out
}

// repoint moves a task's authoritative output path to where its file now is.
func (o *ownerIndex) repoint(taskID, path string) {
	obs, ok := o.byTask[taskID]
	if !ok {
		panic("sidecar: repoint of a task no spawn was observed for")
	}
	delete(o.byOutput, obs.outputPath)
	delete(o.refused, path)
	obs.outputPath = path
	o.byTask[taskID] = obs
	o.byOutput[path] = taskID
}

// followRename re-points a claimed run at its spool's new path when the file
// found there IS the file the run's reader has been reading.
//
// A RENAMED SPOOL IS THE SAME RUN IN A NEW PLACE. The vendor may move a task's
// output under a new runtime-session segment; the owner index still names the
// old path, so resolution refuses the new one as a mismatch — and a refused
// spool is never read, which would strand the rest of a rendered run's output.
// The file's own volume:inode identity is the evidence, exactly as it is for the
// cursor: the same identity as the watched old path is the same file, never a
// guess from its name.
func (s *sidecar) followRename(target discover.Target) {
	obs, ok := s.owners.byTask[target.TaskID]
	if !ok || s.owners.conflicts[target.TaskID] || obs.outputPath == "" || obs.outputPath == target.Path {
		return
	}
	old, watched := s.watchers[obs.outputPath]
	if !watched || old.tailer.FileID() == "" {
		return
	}
	identity, err := tail.Identity(target.Path)
	if err != nil {
		s.log.With(logging.Context{Operation: "spool-rename", Path: target.Path, TaskID: target.TaskID}).
			LogVerbose("whether this spool is the claimed run's renamed file could not be read: {cause}", logging.Values{"cause": err.Error()})
		return
	}
	if identity != old.tailer.FileID() {
		return
	}
	s.owners.repoint(target.TaskID, target.Path)
	s.log.With(logging.Context{
		Operation: "spool-rename", Path: target.Path, TaskID: target.TaskID, FileID: identity, ActivityID: obs.activityID,
	}).Log("the claimed run's spool was renamed from {output_path}; it is the same file, so the run is read at its new path", logging.Values{"output_path": obs.outputPath})
}

// agentFor returns the agent whose book a task's spawn happened in, when it is
// known — the run's owner, which is what its frames are attributed to.
func (o *ownerIndex) agentFor(taskID string) string { return o.byTask[taskID].agentID }

// activityFor returns the spawning call's activity id, when one is known.
func (o *ownerIndex) activityFor(taskID string) string { return o.byTask[taskID].activityID }

// outputFor returns the authoritative output path the vendor named for a task,
// when it named one.
func (o *ownerIndex) outputFor(taskID string) string { return o.byTask[taskID].outputPath }

// backgroundedFor reports whether the spawn behind a watched file ran in the
// background, by whichever identity that file actually carries.
//
// A SPOOL NAMES A TASK; A SIDECHAIN TRANSCRIPT NAMES THE SPAWNING CALL. Both are
// the SAME backgrounded subagent, and `top_level` must be the same identity on
// both — the subagent itself, because its stream outlives the turn that spawned
// it. Asking only by task id made the sidechain's writes name the session's main
// agent instead, so one agent's two planes disagreed about where its work
// belongs and no consumer could reconcile them.
func (o *ownerIndex) backgroundedFor(target discover.Target) bool {
	// AN OBSERVED SPAWN IS THE STRONGEST ANSWER, and only a spool's TaskID is a
	// harness task id the launch named. A sidechain transcript's TaskID is its
	// `agent-<id>` LOCATOR, which no launch ever mentions, so the lookup misses
	// and the fallback below is what answers for it.
	if obs, ok := o.byTask[target.TaskID]; ok {
		return obs.backgrounded
	}
	// A sidechain transcript's AgentID is the `toolUseId` its meta file states,
	// which IS the spawning call's activity id (the cross-plane minting rule).
	return o.backgroundedCalls[target.AgentID]
}

// mainAgentFor returns the main agent whose work a file belongs to.
//
// A SESSION TRANSCRIPT'S MAIN AGENT IS ITS OWN FILE NAME. The file's session
// uuid is the identity; the per-record `sessionId` field diverges from it in a
// fifth of records and is never read as one. A subagent transcript belongs to
// the session directory it sits under, and a spool to the agent that spawned it.
func (o *ownerIndex) mainAgentFor(target discover.Target) string {
	if target.SessionID != "" {
		return target.SessionID
	}
	if obs, ok := o.byTask[target.TaskID]; ok {
		return obs.mainAgentID
	}
	return ""
}

// statedEnd is one fact a transcript stated that ends a detached run: a person's
// stop, or the vendor's task notification.
type statedEnd struct {
	// status is the notification's, as the vendor wrote it; a stop has none.
	status string
	atMs   int64
	// unsaid is why the run's spool could last not be looked for, so that it is
	// stated once and not at every attempt.
	unsaid string
	// scansAt is how many full scans had begun when the fact was read (scansBegun).
	scansAt uint64
	// refused says the store can never accept the terminal this fact mints, so
	// this reader mints it no more. Reading the fact again, which a new watch of
	// its transcript does, tries it once more.
	refused bool
}

// statedFact is what tells a stop and a notification apart. EVERYTHING ELSE ABOUT
// THEM IS ONE PATH (applyFact, applyAtSpool, commitStated): whichever of the two
// ends a run, its spool is read to the end first, its terminal carries what the
// whole spool said, and the record is asked whether the run already ended.
type statedFact struct {
	// operation is what the fact's records are filed under.
	operation string
	// name is the fact in the log, and what the terminal it mints.
	name, what string
	// pending is the sidecar's map of the facts not yet applied, by task id.
	pending map[string]statedEnd
	// spelling answers how SINK spells the terminal, nil when it cannot.
	spelling func(sink any) spellStated
}

// spellStated spells one stated end as a run's terminal.
type spellStated func(taskID, run, ownerAgentID string, end statedEnd) []*storev1.StoreEntry

// stopFact is a person's stop.
func (s *sidecar) stopFact() statedFact {
	return statedFact{
		operation: "cancel-terminal", name: "stop", what: "cancelled terminal", pending: s.stopped,
		spelling: func(sink any) spellStated {
			spells, ok := sink.(cancelTerminalSink)
			if !ok {
				return nil
			}
			return func(taskID, run, owner string, end statedEnd) []*storev1.StoreEntry {
				return spells.CancelTerminal(taskID, run, owner, end.atMs)
			}
		},
	}
}

// notificationFact is the vendor's task notification.
func (s *sidecar) notificationFact() statedFact {
	return statedFact{
		operation: "notified-terminal", name: "notification", what: "notified terminal", pending: s.notified,
		spelling: func(sink any) spellStated {
			spells, ok := sink.(notifiedTerminalSink)
			if !ok {
				return nil
			}
			return func(taskID, run, owner string, end statedEnd) []*storev1.StoreEntry {
				return spells.NotifiedTerminal(taskID, run, owner, end.status, end.atMs)
			}
		},
	}
}

// owes answers whether a pending fact will end TASKID's run. One whose terminal the
// store can never accept will not.
func (f statedFact) owes(taskID string) bool {
	end, pending := f.pending[taskID]
	return pending && !end.refused
}

// endOwed answers whether a stop or a notification read off a transcript will end
// TASKID's run and has not yet.
func (s *sidecar) endOwed(taskID string) bool {
	return s.stopFact().owes(taskID) || s.notificationFact().owes(taskID)
}

// newlyUnsaid records why a pending fact's spool could not be looked for, and
// answers whether that was not stated already.
func (f statedFact) newlyUnsaid(taskID string, cause error) bool {
	end := f.pending[taskID]
	if end.unsaid == cause.Error() {
		return false
	}
	end.unsaid = cause.Error()
	f.pending[taskID] = end
	return true
}

// ShellConcluded records the vendor's task notification for a detached shell
// run (see convert.Observer). The run's ONE terminal is written by this reader:
// from the spool's own terminator when the spool carries one, and from this
// fact once the spool has been read to its end without one.
//
// ONLY A SHELL'S. A notification whose launch the stream never read is reported
// whatever it is of, and the task's id says what that is. An agent is settled by
// the transcript itself, and a workflow by the shim.
func (s *sidecar) ShellConcluded(taskID, status string, atMs int64) {
	if taskID == "" {
		s.log.With(logging.Context{Operation: "shell-concluded", Level: "error"}).
			Log("shell run conclusion reported with no task id; it names no run and cannot be attributed", nil)
		return
	}
	if kind, _ := discover.TaskKind(taskID); kind != tail.KindShellSpool {
		s.log.With(logging.Context{Operation: "shell-concluded", TaskID: taskID}).
			LogVerbose("the notified task is a {kind}, not a shell run; this reader writes no terminal from its notification", logging.Values{"kind": kind.String()})
		return
	}
	s.notified[taskID] = statedEnd{status: status, atMs: atMs, scansAt: s.scansBegun}
	s.log.With(logging.Context{Operation: "shell-concluded", TaskID: taskID}).
		Log("the shell run's task notification was recorded (status={status}); its terminal is written once its spool is read to its end", logging.Values{"status": status})
	s.applyStated(taskID)
}

// eachStated applies the facts stated of a run, the STOP FIRST: it says who ended the
// run, which the notification that follows it does not. A stop that is still owed
// after its turn keeps the notification waiting behind it, since a notification that
// ended the run first would leave the stop nothing to say.
func (s *sidecar) eachStated(taskID string, apply func(f statedFact)) {
	stop := s.stopFact()
	apply(stop)
	if !stop.owes(taskID) {
		apply(s.notificationFact())
	}
}

// applyStated ends a run on what a transcript stated of it (applyFact).
func (s *sidecar) applyStated(taskID string) {
	s.eachStated(taskID, func(f statedFact) { s.applyFact(f, taskID) })
}

// applyFact ends a run on one fact a transcript stated of it, at once when that can
// be done, and leaves the fact pending otherwise.
//
// THE SPOOL COMES FIRST. A run whose spool is being read ends at that spool's end
// (applyAtSpool): what the vendor wrote before it stated the fact may still be
// past the cursor, and a terminator among it is the evidence that wins. The spool
// is read once more for it, before the batch that stated the fact is written
// (readOwedSpools). A spool that exists and is not read yet is waited for.
//
// WITH NO SPOOL TO READ THE FACT IS THE RUN'S WHOLE ACCOUNT: the launch named one
// that does not exist, or none that a scan finds. The vendor writes the spool before
// it says the run is over, so ONLY A SCAN THAT BEGAN AFTER THE FACT WAS READ settles
// that: the last one may have been over before the run was launched.
//
// WITH PRODUCTION SUSPENDED IT DECIDES NOTHING. Every watch is gone then, so a
// spool that is being read would look like one that never will be.
func (s *sidecar) applyFact(f statedFact, taskID string) {
	end, pending := f.pending[taskID]
	if !pending || end.refused {
		return
	}
	bound := s.log.With(logging.Context{Operation: f.operation, TaskID: taskID})
	if s.cursors == nil {
		bound.LogVerbose("production is suspended; the {fact} stays pending and is applied by the next cycle", logging.Values{"fact": f.name})
		return
	}
	if path, watched := s.spoolForTask(taskID); watched {
		if !s.readToEnd(path) {
			s.watchers[path].changed = true
			s.owedSpools[path] = true
			bound.With(logging.Context{Path: path}).LogVerbose("the run's spool is being read; its terminal is written from the {fact} at the spool's end", logging.Values{"fact": f.name})
			return
		}
		s.applyStatedAtSpool(taskID, path)
		return
	}
	run := s.owners.activityFor(taskID)
	if run == "" {
		// THE ORDINARY SHAPE OF A RESTART WITH A BACKLOG, not a failure: the
		// launch may be tens of megabytes behind the cursor, or named by the
		// shim's claim alone (claims.go).
		bound.LogVerbose("the run's spawning call is not known yet; the {fact} is held until a launch or a claim names it", logging.Values{"fact": f.name})
		return
	}
	if kind, _ := discover.TaskKind(taskID); kind != tail.KindShellSpool {
		bound.LogVerbose("the run is a {kind} whose spool is not being read; the {fact} is held until it is", logging.Values{"kind": kind.String(), "fact": f.name})
		return
	}
	spools := s.unwatchedSpools(taskID)
	if len(spools) == 0 && s.scanOver <= end.scansAt {
		bound.LogVerbose("nothing names the run's spool, and no scan that began since the {fact} was read, which would find it, is over; the {fact} is held until one is", logging.Values{"fact": f.name})
		return
	}
	for _, spool := range spools {
		_, err := os.Stat(spool)
		if err == nil {
			bound.With(logging.Context{Path: spool}).LogVerbose("the run's spool exists and is read once it is claimed; its terminal is written from the {fact} at the spool's end", logging.Values{"fact": f.name})
			return
		}
		if !disk.Gone(err) {
			level := "debug"
			if f.newlyUnsaid(taskID, err) {
				level = "warn"
			}
			bound.With(logging.Context{Path: spool, Level: level}).Log(
				"whether the run's spool exists could not be established; the {fact} is held and tried again at the next sweep: {cause}", logging.Values{"fact": f.name, "cause": err.Error()})
			return
		}
	}
	// A fresh shell reader has read nothing, and spells the output not observed.
	spell := f.spelling(handler.NewShellOutputHandler(s.log))
	s.commitStated(bound, f, taskID, "", run, func() []*storev1.StoreEntry {
		return spell(taskID, run, s.owners.agentFor(taskID), end)
	})
}

// readToEnd answers whether everything a watched file holds has been read and is
// durable, or never will be because the file is parked. A file that cannot be
// stated is read again, and that read says what became of it.
func (s *sidecar) readToEnd(path string) bool {
	if s.parked[path] {
		return true
	}
	info, err := os.Stat(path)
	return err == nil && s.watchers[path].tailer.Offset() == info.Size()
}

// readOwedSpools reads to its end each spool a stated end waits on. pollOnce calls it
// once it has converted a batch and before it writes that batch, because the batch
// may be the one that stated the fact: past its cursor a later process reads the
// fact again only while the transcript's turn is still in progress. A spool being
// re-derived is left to healStep, and OWN is the file being polled.
//
// It answers whether the caller must abandon its batch: a spool's read was cut off by
// a shutdown or a suspension, so what the batch stated is not applied.
func (s *sidecar) readOwedSpools(own string) (abandon bool) {
	if len(s.owedSpools) == 0 {
		return false
	}
	paths := slices.Sorted(maps.Keys(s.owedSpools))
	s.owedSpools = map[string]bool{}
	for _, path := range paths {
		if w := s.watchers[path]; path == own || w == nil || w.heal != nil {
			continue
		}
		for more := true; more; {
			if more, abandon = s.readFile(path); abandon {
				return true
			}
		}
	}
	return false
}

// applyStatedAtSpool ends TASKID's run on what its transcript stated of it, now that
// its spool at PATH will say no more.
func (s *sidecar) applyStatedAtSpool(taskID, path string) {
	s.eachStated(taskID, func(f statedFact) { s.applyAtSpool(f, taskID, path) })
}

// applyAtSpool writes the terminal a pending fact mints for a run whose WATCHED
// spool at PATH will say no more: it was read to its end, it is gone, or it is
// parked. A run that already ended on evidence keeps its ending (commitStated).
func (s *sidecar) applyAtSpool(f statedFact, taskID, path string) {
	end, pending := f.pending[taskID]
	if !pending || end.refused {
		return
	}
	bound := s.log.With(logging.Context{Operation: f.operation, TaskID: taskID, Path: path})
	w := s.watchers[path]
	if w == nil {
		// The terminal of the fact applied just before this one could not be
		// written, which suspended production and dropped every watch.
		bound.LogVerbose("the run's spool is no longer watched; its terminal is written from the {fact} once the spool is read to its end again", logging.Values{"fact": f.name})
		return
	}
	run := s.owners.activityFor(taskID)
	if run == "" {
		bound.LogVerbose("the run's spawning call is not known yet; the {fact} is held until a launch names it", logging.Values{"fact": f.name})
		return
	}
	spell := f.spelling(w.tailer.Handler())
	if spell == nil {
		bound.With(logging.Context{Level: "error"}).Log(
			"no terminal for the run from its {fact}: the {kind} converter cannot spell one, so the run stays open until it is concluded LOST", logging.Values{"fact": f.name, "kind": w.target.Kind.String()})
		return
	}
	s.commitStated(bound, f, taskID, path, run, func() []*storev1.StoreEntry {
		if !s.resumeOutput(bound, w, run) {
			return nil
		}
		return spell(taskID, run, s.owners.agentFor(taskID), end)
	})
}

// resumeOutput has the reader of a run's spool hold what the spool said before this
// process joined it, and answers whether a terminal may be spelled from it now.
//
// EVERY TERMINAL THIS READER MINTS GOES THROUGH HERE, a LOST one included
// (holdLost): a reader that joined the spool past its start holds none of what it
// said before, and its terminal would call that not observed though the spool
// still holds it.
//
// A SPOOL THAT IS GONE IS NOT WAITED FOR; the terminal states what this process
// read. One that cannot be read now is, and that is stated once.
func (s *sidecar) resumeOutput(bound *logging.Bound, w *watched, run string) bool {
	sink, ok := w.tailer.Handler().(resumeOutputSink)
	if !ok {
		// An agent's transcript: its terminal states no output.
		return true
	}
	err := sink.ResumeOutput(w.tailer.Context(), w.tailer.Offset())
	switch {
	case err == nil:
		w.unresumed = ""
		return true
	case disk.Gone(err):
		bound.With(logging.Context{ActivityID: run}).LogVerbose(
			"the run's spool is gone, and what it said before this process joined it with it; its terminal states what this process read: {cause}", logging.Values{"cause": err.Error()})
		return true
	}
	level := "debug"
	if w.unresumed != err.Error() {
		w.unresumed, level = err.Error(), "error"
	}
	bound.With(logging.Context{Level: level, ActivityID: run}).Log(
		"the run has no terminal yet: what its spool said before this process joined it could not be read; it is tried again at the spool's next end or the next sweep: {cause}", logging.Values{"cause": err.Error()})
	return false
}

// applyOwedEnds ends every run a pending fact is owed that no read of its spool
// will: the spool is not watched or is parked, and the attempt the fact or the
// launch made failed, or the spool went while the fact waited for its end.
//
// THE TRANSCRIPT CANNOT BE COUNTED ON TO SAY IT AGAIN. It is read again from its
// turn in progress, and there the launch may be of an earlier turn.
//
// WITH NO WATCHED SPOOL, ONLY A SHELL'S. A workflow's fact waits for its spool to be
// read, which applies it.
func (s *sidecar) applyOwedEnds() {
	owed := map[string]bool{}
	for _, f := range []statedFact{s.stopFact(), s.notificationFact()} {
		for taskID := range f.pending {
			if s.owners.activityFor(taskID) == "" {
				continue
			}
			kind, _ := discover.TaskKind(taskID)
			path, watched := s.spoolForTask(taskID)
			if (!watched && kind == tail.KindShellSpool) || s.parked[path] {
				owed[taskID] = true
			}
		}
	}
	for _, taskID := range slices.Sorted(maps.Keys(owed)) {
		s.applyStated(taskID)
	}
}

// unwatchedSpools is every place a task's spool may lie though nothing reads it:
// where the launch said, where a spool is held for its claim, and where one
// waits for its workspace.
func (s *sidecar) unwatchedSpools(taskID string) []string {
	var paths []string
	if output := s.owners.outputFor(taskID); output != "" {
		paths = append(paths, output)
	}
	if held := s.unclaimedShells[taskID]; held != "" {
		paths = append(paths, held)
	}
	for path, target := range s.dormant {
		if target.TaskID == taskID && target.SessionID == "" {
			paths = append(paths, path)
		}
	}
	return paths
}

// commitStated writes the terminal a stated fact mints for a run, as MINT spells
// it, unless the record already holds the run as ended on evidence.
//
// LOST IS NOT EVIDENCE. It says the reader stopped seeing the run, and a shell
// that ends while its agent is busy is notified late, after its spool went quiet
// or was removed: the fact then says how the run truly ended, and its terminal
// replaces the LOST one. A record that does not say what the ending rests on (an
// older store) is answered the same way, stated at WARN: at worst the terminal
// repeats an ending without its output, or a stop without saying who stopped it,
// where leaving it out could show a finished run as lost for good.
//
// THE RECORD IS ASKED BEFORE ANYTHING IS MINTED, as for a LOST conclusion
// (concludeLost). A transcript's turn in progress is read again whenever it is
// watched anew, by the next process as well as by this one, and the facts it
// states with it. By then the vendor may have removed the spool: the fact alone
// would be taken for the run's whole account, and its terminal, with no output
// and no exit status, would replace the one read off the spool. A store that
// cannot answer leaves the fact pending and production suspended; the next cycle
// reads the fact again, or its sweep applies the pending one.
func (s *sidecar) commitStated(bound *logging.Bound, f statedFact, taskID, path, run string, mint func() []*storev1.StoreEntry) {
	ended, err := s.askSettlements([]string{run})
	if err != nil {
		if s.interrupted(err) {
			s.endInterrupted = true
			bound.With(logging.Context{ActivityID: run}).LogVerbose(
				"shutdown interrupted the question whether the run already ended; its terminal waits for a process that reads its {fact} again", logging.Values{"fact": f.name})
		} else {
			bound.With(logging.Context{Level: "error", ActivityID: run}).Log(
				"the run has no terminal yet: the store could not say whether it already ended, and a terminal minted from the {fact} would replace the one it has; the {fact} stays pending and the next cycle reads it again: {cause}", logging.Values{"fact": f.name, "cause": err.Error()})
		}
		s.noteStoreErr("run-settlements", err)
		return
	}
	settlement, settled := ended[run]
	if settlement.GetOnEvidence() != nil {
		delete(f.pending, taskID)
		if path != "" {
			s.settleRun(path)
		}
		bound.With(logging.Context{ActivityID: run}).LogVerbose(
			"the record already holds the run as ended (ended_at_ms={ms}); the {fact} adds nothing to its terminal", logging.Values{"ms": settlement.GetEndedAtMs(), "fact": f.name})
		return
	}
	entries := mint()
	if len(entries) == 0 {
		// The minting side stated why, and nothing is replaced.
		return
	}
	switch {
	case !settled:
	case settlement.GetLost() != nil:
		bound.With(logging.Context{ActivityID: run}).Log(
			"the record holds the run as LOST (ended_at_ms={ms}), and its {fact} says how it ended; the {fact}'s terminal replaces the LOST one", logging.Values{"ms": settlement.GetEndedAtMs(), "fact": f.name})
	default:
		bound.With(logging.Context{Level: "warn", ActivityID: run}).Log(
			"the record holds the run as ended (ended_at_ms={ms}) without saying whether it was LOST; the {fact}'s terminal is written over it, which may drop the output of a terminal read off the spool, or who stopped the run", logging.Values{"ms": settlement.GetEndedAtMs(), "fact": f.name})
	}
	s.commitInferredTerminal(bound, inferredTerminal{
		what: f.what, fact: f.name, retry: "applied again at the spool's next end or the next sweep",
		path: path, run: run, retire: func() { delete(f.pending, taskID) },
		withdrawn: func() { s.endInterrupted = true },
		refused: func() {
			end := f.pending[taskID]
			end.refused = true
			f.pending[taskID] = end
		},
	}, entries)
}
