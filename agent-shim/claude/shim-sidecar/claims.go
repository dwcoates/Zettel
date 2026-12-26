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
	"maps"
	"path/filepath"
	"slices"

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

// opShellRunClaim is the operation a claim that cannot be taken yet is recorded
// under.
const opShellRunClaim = "shell-run-claim"

// spawnFromShimClaim is the reason a spawn learned of from the shim's claim is
// recorded with, in place of a launch a transcript stated.
const spawnFromShimClaim = "shim_claim"

// Why a held shell spool's store claim could not claim it (claimWaits).
const (
	// claimWaitUnrecorded: no book holds the run's launching call yet.
	claimWaitUnrecorded = "launch_unrecorded"
	// claimWaitUnattributed: the book holding it is no transcript this
	// reader attributed.
	claimWaitUnattributed = "book_unattributed"
)

// claimWait is one task's claim that cannot be taken yet, and why.
type claimWait struct {
	taskID, run, owner, path, reason string
}

// stateClaimWaits states each claim of WAITS that began to wait, or whose
// reason changed, at INFO, and each that stands as it did at DEBUG, so a claim
// held for hours is stated once and never once per pass.
//
// THE WAITS ONE PASS BEGINS FOR ONE REASON ARE ONE RECORD. A new process meets
// every claim that waited under the last one, some 1,350 at each restart on the
// owner's machine, and a record a claim was 60 percent of all the sidecar wrote
// (14,450 records and 13 MB in the two hours of 2026-12-26 from 08:00). The one
// record names every run, its call, its book and its spool's directory.
func (s *sidecar) stateClaimWaits(waits []claimWait) {
	var reasons []string
	began := map[string][]claimWait{}
	for _, w := range waits {
		if s.claimWaits[w.taskID] == w.reason {
			s.stateClaimWait(w, "debug")
			continue
		}
		s.claimWaits[w.taskID] = w.reason
		if _, met := began[w.reason]; !met {
			reasons = append(reasons, w.reason)
		}
		began[w.reason] = append(began[w.reason], w)
	}
	for _, reason := range reasons {
		if run := began[reason]; len(run) > 1 {
			s.log.With(logging.Context{Operation: opShellRunClaim, Reason: reason}).
				Log("the shim claimed {count} runs whose claims cannot be taken yet; they stay held", logging.Values{"count": len(run), "books": waitsByBook(run)})
			continue
		}
		s.stateClaimWait(began[reason][0], "info")
	}
}

// stateClaimWait records W alone, at LEVEL.
func (s *sidecar) stateClaimWait(w claimWait, level string) {
	bound := s.log.With(logging.Context{
		Operation: opShellRunClaim, TaskID: w.taskID, ActivityID: w.run, AgentID: w.owner,
		Path: w.path, Reason: w.reason, Level: level,
	})
	if w.reason == claimWaitUnrecorded {
		bound.Log("the shim claimed this run, but its launching call is not on record in any book yet; it stays held", nil)
		return
	}
	bound.Log("the shim claimed this run for book {owner}, whose transcript this reader has not attributed yet; it stays held", logging.Values{"owner": w.owner})
}

// bookWaits is the waiting claims of one book whose spools lie in one directory.
type bookWaits struct {
	Owner string `json:"owner,omitempty"`
	Dir   string `json:"dir,omitempty"`
	// Runs maps each waiting task to the call that launched it.
	Runs map[string]string `json:"runs"`
}

// waitsByBook groups WAITS by book and spool directory, in the order each is
// first met, so what the claims of one book share is written once.
func waitsByBook(waits []claimWait) []bookWaits {
	var books []bookWaits
	at := map[[2]string]int{}
	for _, w := range waits {
		dir := ""
		if w.path != "" {
			dir = filepath.Dir(w.path)
		}
		key := [2]string{w.owner, dir}
		i, met := at[key]
		if !met {
			i = len(books)
			at[key] = i
			books = append(books, bookWaits{Owner: w.owner, Dir: dir, Runs: map[string]string{}})
		}
		books[i].Runs[w.taskID] = w.run
	}
	return books
}

// claimsOwed is every task whose claim is to be asked for: each held shell spool's,
// and each stopped or notified shell's whose spawning call is not known. The
// latter wait for the first full scan, which reads the launches of the turns in
// progress. One the store holds no claim of is asked for again at the next pass: the
// shim may not have written it yet, as when the store has just come back.
func (s *sidecar) claimsOwed() []string {
	owed := map[string]bool{}
	for id := range s.unclaimedShells {
		owed[id] = true
	}
	if s.fullScans > 0 {
		for _, f := range []statedFact{s.stopFact(), s.notificationFact()} {
			for id := range f.pending {
				if kind, _ := discover.TaskKind(id); kind == tail.KindShellSpool && s.owners.activityFor(id) == "" {
					owed[id] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(owed))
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
	var waits []claimWait
	for _, claimed := range claims {
		taskID := claimed.GetClaim().GetVendorTaskId()
		run := claimed.GetClaim().GetRun().GetValue()
		owner := claimed.GetOwner().GetValue()
		wait := claimWait{taskID: taskID, run: run, owner: owner, path: s.unclaimedShells[taskID]}
		if owner == "" {
			wait.reason = claimWaitUnrecorded
			waits = append(waits, wait)
			continue
		}
		at, ok := s.attributedBooks[owner]
		if !ok {
			// A BOOK NO WATCHED TRANSCRIPT ATTRIBUTES is a transcript this
			// reader does not read: a config root missing from --config-roots
			// left every shell of the work account's sessions held, unread
			// and live in the record for hours (2026-11-23).
			wait.reason = claimWaitUnattributed
			waits = append(waits, wait)
			continue
		}
		delete(s.claimWaits, taskID)
		// The claim is stated by the spawn it is taken as (spawnFromShimClaim).
		// No launch instant: the run is concluded from its spool, or from the
		// stop or notification it was asked for, never as a pre-boot run.
		s.spawned(spawnFromShimClaim, taskID, run, owner, "", false, at.workspaceDir, at.workspaceID, at.claudeSessionID, handler.LaunchSite{})
		delete(s.unclaimedShells, taskID)
	}
	s.stateClaimWaits(waits)
}
