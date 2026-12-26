// claims.go claims a held SHELL spool from the shim's claim in the store,
// when no transcript line claimed it.
//
// WHY A SECOND SOURCE OF CLAIMS. A spool is read only once a spawning call
// claims it, and the transcript states that claim for most launches: a
// structured `backgroundTaskId`, or the vendor's backgrounding sentence. A
// shell the vendor moved to the background on its own timeout inside a
// subagent carries neither in a form this reader could rely on, so its spool
// stayed held and unread, its `[killed]` terminal was never seen, and the run
// stayed live everywhere downstream (2026-09-28). The vendor's task stream
// states the pairing for every run, and the shim, which reads that stream,
// writes it to the store (store.v1 ShellRunClaim).
//
// A STOPPED OR NOTIFIED SHELL IS ASKED FOR TOO, when nothing this process read
// names its spawning call: the launch lies in a turn before the one the
// transcript was joined at, and with its spool gone nothing else would name the
// run the fact ends.
//
// THE CLAIM IS THE SAME OBSERVATION A LAUNCH IS. It enters the owner index
// through TaskSpawned exactly as a converter's launch does, so conflict
// handling, held stops and held notifications apply unchanged.
//
// ATTRIBUTION COMES FROM THIS READER'S OWN FILES. The store answers which book
// holds the run's launching call; the workspace and transcript session are
// the ones this reader already resolved for that book's transcript. A claim
// whose book is not on record yet, or whose book's transcript is not
// attributed yet, stays held and is asked again next pass.
package main

import (
	"sort"

	"zettel/shim-claude-sidecar/internal/discover"
	"zettel/shim-claude-sidecar/internal/handler"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/tail"
)

// bookAttribution is where one book's transcript was attributed.
type bookAttribution struct {
	workspaceDir    string
	workspaceID     string
	claudeSessionID string
}

// rememberBookAttribution records the attribution of a transcript this reader
// started watching, under the book its records land in. Spools and
// unattributed files record nothing.
func (s *sidecar) rememberBookAttribution(target discover.Target, book string) {
	if target.SessionID == "" || book == "" || target.WorkspaceDir == "" || target.WorkspaceID == "" || target.ClaudeSessionID == "" {
		return
	}
	s.attributedBooks[book] = bookAttribution{
		workspaceDir:    target.WorkspaceDir,
		workspaceID:     target.WorkspaceID,
		claudeSessionID: target.ClaudeSessionID,
	}
}

// noteUnclaimedShell remembers a held shell spool no launch claimed, so the
// next pass asks the store for its claim.
func (s *sidecar) noteUnclaimedShell(target discover.Target) {
	if target.Kind != tail.KindShellSpool || target.TaskID == "" {
		return
	}
	s.unclaimedShells[target.TaskID] = target.Path
}

// Why a held shell spool's store claim could not claim it (claimWaits).
const (
	// claimWaitUnrecorded: no book holds the run's launching call yet.
	claimWaitUnrecorded = "launch_unrecorded"
	// claimWaitUnattributed: the book holding it is no transcript this
	// reader attributed.
	claimWaitUnattributed = "book_unattributed"
)

// claimWait records that TASKID's claim waits for REASON, and answers BOUND
// carrying the reason at the level its record is written at: INFO when the
// wait begins or its reason changes, DEBUG while it stands, so a claim held
// for hours is stated once and never once per pass.
func (s *sidecar) claimWait(bound *logging.Bound, taskID, reason string) *logging.Bound {
	level := "info"
	if s.claimWaits[taskID] == reason {
		level = "debug"
	}
	s.claimWaits[taskID] = reason
	return bound.With(logging.Context{Reason: reason, Level: level})
}

// claimsOwed is every task whose claim is to be asked for: each held shell spool's,
// and each stopped or notified shell's whose spawning call is not known. The
// latter wait for the first full scan, which reads the launches of the turns in
// progress.
func (s *sidecar) claimsOwed() []string {
	owed := map[string]bool{}
	for id := range s.unclaimedShells {
		owed[id] = true
	}
	if s.fullScans > 0 {
		for _, f := range []statedFact{s.stopFact(), s.notificationFact()} {
			for id := range f.pending {
				if kind, _ := discover.TaskKind(id); kind == tail.KindShellSpool && !s.claimsMissing[id] && s.owners.activityFor(id) == "" {
					owed[id] = true
				}
			}
		}
	}
	ids := make([]string, 0, len(owed))
	for id := range owed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// claimHeldShells asks the store for the claims owed (claimsOwed) and
// observes each claim this reader can attribute. It runs before the pass's
// targets are resolved, so a spool claimed here is read this pass.
func (s *sidecar) claimHeldShells() {
	ids := s.claimsOwed()
	if len(ids) == 0 {
		return
	}
	ctx, cancel := s.rpcContext()
	defer cancel()
	claims, err := s.store.ShellRunClaims(ctx, ids)
	if err != nil {
		// storeclient owns the causal record with its rpc and refusal detail.
		s.noteStoreErr("shell-run-claims", err)
		return
	}
	for _, id := range ids {
		if _, held := s.unclaimedShells[id]; !held {
			s.claimsMissing[id] = true
		}
	}
	for _, claimed := range claims {
		delete(s.claimsMissing, claimed.GetClaim().GetVendorTaskId())
	}
	for _, claimed := range claims {
		taskID := claimed.GetClaim().GetVendorTaskId()
		run := claimed.GetClaim().GetRun().GetValue()
		owner := claimed.GetOwner().GetValue()
		bound := s.log.With(logging.Context{
			Operation: "shell-run-claim", TaskID: taskID, ActivityID: run, AgentID: owner,
			Path: s.unclaimedShells[taskID],
		})
		if owner == "" {
			s.claimWait(bound, taskID, claimWaitUnrecorded).Log("the shim claimed this run, but its launching call is not on record in any book yet; it stays held", nil)
			continue
		}
		at, ok := s.attributedBooks[owner]
		if !ok {
			// A BOOK NO WATCHED TRANSCRIPT ATTRIBUTES is a transcript this
			// reader does not read: a config root missing from --config-roots
			// left every shell of the work account's sessions held, unread
			// and live in the record for hours (2026-11-23).
			s.claimWait(bound, taskID, claimWaitUnattributed).Log("the shim claimed this run for book {owner}, whose transcript this reader has not attributed yet; it stays held", logging.Values{"owner": owner})
			continue
		}
		delete(s.claimWaits, taskID)
		bound.Log("the shim's claim names this task's run; it is taken as that run's spawn", nil)
		// No launch instant: the run is concluded from its spool, or from the
		// stop or notification it was asked for, never as a pre-boot run.
		s.TaskSpawned(taskID, run, owner, "", false, at.workspaceDir, at.workspaceID, at.claudeSessionID, handler.LaunchSite{})
		delete(s.unclaimedShells, taskID)
	}
}
