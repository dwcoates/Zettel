package rollout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/visibilitystate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// runHandover starts an unforced HandOver, waits for every workspace's
// transfer push, expires the adoption windows, and waits for the flow's exit.
// The clock is driven rather than waited out: nothing in this package sleeps.
func runHandover(t *testing.T, h *harness, workspaces int) error {
	t.Helper()
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		return err
	}
	for range workspaces {
		h.clock.AwaitAsked(adoptionWindow)
	}
	// THE SUCCESSOR ADOPTS every workspace the handover transferred. Left
	// unadopted, an expired window takes the workspace back and the handover
	// never exits (see the reclaim tests).
	h.successorAdopts(t)
	h.clock.Advance(adoptionWindow)
	awaitExit(t, h)
	h.registry.wait()
	return nil
}

// awaitExit blocks until the handover reaches its orderly exit.
func awaitExit(t *testing.T, h *harness) {
	t.Helper()
	select {
	case <-h.exits:
	case <-time.After(10 * time.Second):
		t.Fatalf("the handover never exited; steps %v", h.order.Taken())
	}
}

// The windows the harness wires, named so a test fires the one it means.
const (
	adoptionWindow = 30 * time.Second
	holdoutCadence = 10 * time.Minute
)

func TestHandoverSpawnsTheSuccessorWithThisDaemonsAddress(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	told := h.spawner.Told()
	if len(told) != 1 || told[0] != "127.0.0.1:7777" {
		t.Fatalf("the successor was told %v, want this daemon's own address", told)
	}
}

func TestHandoverAnnouncesTheSuccessorsAddressAndTheSelfMergeCause(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	sent := h.announcer.Sent()
	if len(sent) != 1 {
		t.Fatalf("shutdown announcements = %d, want 1", len(sent))
	}
	if sent[0].GetAddress() != "127.0.0.1:7788" {
		t.Fatalf("address = %q, want the successor's", sent[0].GetAddress())
	}
	if sent[0].GetCause().GetSelfMergeRollout() == nil {
		t.Fatalf("cause = %v, want the self_merge_rollout arm", sent[0].GetCause())
	}
}

func TestTheAnnouncementCarriesTheBoundedOutageAndItsMintedInstant(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	sent := h.announcer.Sent()[0]
	if sent.GetExpectedOutageMs() != 5000 {
		t.Fatalf("expected_outage_ms = %d, want the wired 5s", sent.GetExpectedOutageMs())
	}
	if sent.GetMintedAtMs() != instant.UnixMilli() {
		t.Fatalf("minted_at_ms = %d, want the clock's instant %d", sent.GetMintedAtMs(), instant.UnixMilli())
	}
}

func TestHandoverNeverAnnouncesWhenTheSuccessorDoesNotComeUp(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	h.spawner.err = errFake

	// Act
	_, err := h.c.HandOver(context.Background(), unforcedAsk)

	// Assert
	if err == nil {
		t.Fatalf("HandOver succeeded with no successor")
	}
	if len(h.announcer.Sent()) != 0 {
		t.Fatalf("a stand-down was announced with no successor to dial")
	}
}

func TestATransferGoesFreenessThenQuiesceThenDetachThenTransferred(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	taken := h.order.Taken()
	quiesce, detach := indexOf(taken, "quiesce"), indexOf(taken, "detach")
	if quiesce < 0 || detach < 0 || quiesce > detach {
		t.Fatalf("steps = %v, want quiesce before detach", taken)
	}
	calls := h.pusher.Calls()
	if len(calls) != 1 || calls[0].WS != ws || calls[0].Kind != "transferred" {
		t.Fatalf("pushes = %+v, want one transferred for %s after the detach", calls, ws)
	}
}

func TestATransferDetachesTheShimRatherThanKillingIt(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	shim := h.fleet.live[ws]

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if !shim.Detached() {
		t.Fatalf("the workspace's shim was not detached")
	}
	if len(shim.KillRequests()) != 0 || len(shim.ForceKills()) != 0 {
		t.Fatalf("the handover killed a shim; it keeps running and keeps its kernel lock")
	}
}

// TestATransferWhoseHandOverFailsPushesNoTransferNotice pins the refusal arm:
// a shim the fleet could not hand over is neither detached nor announced, so
// the workspace stays served here rather than half-transferred.
func TestATransferWhoseHandOverFailsPushesNoTransferNotice(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	shim := h.fleet.live[ws]
	h.fleet.handOverErr[ws] = errors.New("the watches would not close")

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()

	// Assert
	if shim.Detached() {
		t.Fatal("a shim whose hand-over failed was detached")
	}
	if calls := h.pusher.Calls(); len(calls) != 0 {
		t.Fatalf("pushes = %+v, want no transfer notice for a failed hand-over", calls)
	}
}

func TestATransferReleasesServingOwnership(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}
	owner, err := h.db.Serving(context.Background(), ws)

	// Assert
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner != nil {
		t.Fatalf("serving owner = %q after the transfer, want released", *owner)
	}
}

func TestTheTransferredPushCarriesTheSuccessorsAddress(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if got := h.pusher.Calls()[0].Address; got != "127.0.0.1:7788" {
		t.Fatalf("transferred address = %q, want the successor's", got)
	}
}

func TestTheParticipantSnapshotIsTakenAtTheAnnouncement(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.participants.Set(ws, Participants{Host: true, Web: true})

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if got := h.c.ExpectedParticipants(ws); got != 2 {
		t.Fatalf("expected participants = %d, want the two streams held at announcement", got)
	}
}

func TestAHeadlessWorkspaceExpectsNoParticipants(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if got := h.c.ExpectedParticipants(ws); got != 0 {
		t.Fatalf("expected participants = %d, want none for a headless workspace", got)
	}
}

func TestTheIntentManifestNamesEverySessionsPidAndParticipants(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.participants.Set(ws, Participants{Host: true})
	record, err := h.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}
	m, found, err := ReadManifest(h.c.deps.IntentManifest)

	// Assert
	if err != nil || !found {
		t.Fatalf("ReadManifest found = %v err = %v", found, err)
	}
	if len(m.Sessions) != 1 {
		t.Fatalf("manifest sessions = %d, want 1", len(m.Sessions))
	}
	got := m.Sessions[0]
	if got.Workspace != ws || got.Dir != record.Dir || got.ShimPID != 4242 {
		t.Fatalf("manifest session = %+v, want %s at %s on pid 4242", got, ws, record.Dir)
	}
	if got.Intent != IntentPreserve {
		t.Fatalf("intent = %q, want %q: a handover kills nothing", got.Intent, IntentPreserve)
	}
	if !got.ExpectedHost || got.ExpectedWeb {
		t.Fatalf("expected participants = host %v web %v, want host only", got.ExpectedHost, got.ExpectedWeb)
	}
}

func TestHandoverExitsAfterTheLastTransfer(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 2); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	taken := h.order.Taken()
	exit := indexOf(taken, "exit")
	if exit < 0 {
		t.Fatalf("steps = %v, want the orderly exit", taken)
	}
	if exit != len(taken)-1 {
		t.Fatalf("steps = %v, want the exit last", taken)
	}
}

func TestHandoverDrainsItsMergesBeforeItsExit(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	taken := h.order.Taken()
	drain, exit := indexOf(taken, "drain_merges"), indexOf(taken, "exit")
	if drain < 0 || exit < 0 || drain > exit {
		t.Fatalf("steps = %v, want the merges drained before the orderly exit", taken)
	}
}

func TestAHandoverThatDoesNotExitDrainsNoMerge(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	h.registry.err = errFake

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()

	// Assert
	if indexOf(h.order.Taken(), "drain_merges") >= 0 {
		t.Fatalf("steps = %v, want no merge drained by a daemon that keeps serving", h.order.Taken())
	}
}

func TestHandoverIgnoresAWorkspaceAnotherDaemonServes(t *testing.T) {
	// Arrange: another daemon serves `theirs`, and THIS daemon holds no
	// session for it. (One this daemon holds a live session for is its own
	// whatever the row says; see TestHandoverHandsOverALiveSessionWhoseRowNamesAnotherInstance.)
	h := newHarness(t)
	mine, _ := h.workspace(t)
	theirs, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), theirs, ids.InstanceID("some-other-daemon")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	h.fleet.mu.Lock()
	delete(h.fleet.live, theirs)
	h.fleet.mu.Unlock()

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	calls := h.pusher.Calls()
	if len(calls) != 1 || calls[0].WS != mine {
		t.Fatalf("pushes = %+v, want only the workspace this daemon serves", calls)
	}
}

// A COLD-STARTED DAEMON'S LIVE SESSIONS ARE ITS OWN. The three below pin the
// fix for the 2026-09-24 orphaning: a live session whose serving row names a
// dead instance was silently skipped, and its shim was left serving nobody.

// foreignLiveSession arranges a workspace this daemon holds a live session for
// while its serving row names another instance, as a cold-started daemon's
// pre-fix bring-up left it.
func foreignLiveSession(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, ids.InstanceID("a-dead-instance")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	return ws
}

func TestHandoverHandsOverALiveSessionWhoseRowNamesAnotherInstance(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := foreignLiveSession(t, h)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	calls := h.pusher.Calls()
	if len(calls) != 1 || calls[0].WS != ws {
		t.Fatalf("pushes = %+v, want the live session transferred", calls)
	}
}

// subsectionLeadLiveSession registers a repository's main workspace, creates a
// subsection of it whose lead this daemon serves with a live shim, and
// answers the lead. Its worktree is made where the store planned it, since a
// lead whose directory is gone has nothing to hand over.
func subsectionLeadLiveSession(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	repoDir := t.TempDir()
	main, _, err := h.db.RegisterWorkspace(context.Background(), repoDir, workspacestate.RegisterFacts{
		Name: filepath.Base(repoDir), Branch: "master", ParentBranch: "master", RepoDir: repoDir,
	})
	if err != nil {
		t.Fatalf("RegisterWorkspace(main): %v", err)
	}
	sub, err := h.db.CreateSubsection(context.Background(), main.Repo, "Report look and feel")
	if err != nil {
		t.Fatalf("CreateSubsection: %v", err)
	}
	lead, err := h.db.Workspace(context.Background(), ids.WorkspaceID(sub.ID))
	if err != nil {
		t.Fatalf("Workspace(lead): %v", err)
	}
	if err := os.MkdirAll(lead.Dir, 0o755); err != nil {
		t.Fatalf("MkdirAll(lead.Dir): %v", err)
	}
	h.serveLive(t, lead)
	return lead.ID
}

// On 2026-12-21 the handover's served set was read from a listing without
// the space leads, so the incumbent exited with two leads' live sessions
// neither transferred nor stood down, their serving rows naming a dead
// daemon, and the successor refused every call for them (daemon.server.forward
// "serving row names ..., which is not running") until Emacs announced each
// lead again.
func TestHandoverHandsOverASubsectionLeadsLiveSession(t *testing.T) {
	// Arrange
	h := newHarness(t)
	lead := subsectionLeadLiveSession(t, h)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	calls := h.pusher.Calls()
	if len(calls) != 1 || calls[0].WS != lead {
		t.Fatalf("pushes = %+v, want the subsection lead's live session transferred", calls)
	}
	owner, err := h.db.Serving(context.Background(), lead)
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner != nil {
		t.Fatalf("serving owner = %q, want the lead's row released for the successor", *owner)
	}
}

func TestHandoverStatesALiveSessionWithAForeignServingRowAtError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	foreignLiveSession(t, h)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	violations := 0
	for _, rec := range h.log.Records() {
		if rec.Level == dlog.LevelError && rec.Operation == opHandover && strings.Contains(rec.Message, "the live session is the truth") {
			violations++
		}
	}
	if violations != 1 {
		t.Fatalf("invariant-violation ERROR records = %d, want exactly one", violations)
	}
}

func TestHandoverReleasesTheReclaimedRowOfALiveSession(t *testing.T) {
	// Arrange: the successor waits for THIS daemon's release, so the row must
	// name this daemon before the transfer releases it.
	h := newHarness(t)
	ws := foreignLiveSession(t, h)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner != nil {
		t.Fatalf("serving owner = %q, want the row released for the successor", *owner)
	}
}

func TestHandoverSkipsASessionlessForeignWorkspaceAtDebug(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	theirs, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), theirs, ids.InstanceID("some-other-daemon")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	h.fleet.mu.Lock()
	delete(h.fleet.live, theirs)
	h.fleet.mu.Unlock()

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	skips := 0
	for _, rec := range h.log.Records() {
		if rec.Operation == opHandover && rec.Context[dlog.KeyWorkspaceID] == string(theirs) && strings.Contains(rec.Message, "it is not handed over") {
			if rec.Level != dlog.LevelDebug {
				t.Fatalf("skip record level = %q, want debug", rec.Level)
			}
			skips++
		}
	}
	if skips != 1 {
		t.Fatalf("skip records for the foreign workspace = %d, want exactly one", skips)
	}
}

// expireAdoption runs a handover of one workspace nobody adopts and fires its
// adoption window, returning once the take-back has finished and the
// workspace's next offer is waiting out its pacing delay.
func expireAdoption(t *testing.T, h *harness) {
	t.Helper()
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)
	h.clock.Advance(adoptionWindow)
	h.registry.wait()
	// The first re-offer's pacing delay is one adoption window.
	h.clock.AwaitAsked(adoptionWindow)
}

// expireEveryReoffer lets every re-offer that follows expireAdoption's expiry
// run its adoption window out, in turn.
func expireEveryReoffer(t *testing.T, h *harness) {
	t.Helper()
	pacing := adoptionWindow
	for offer := 1; offer <= maxReoffers; offer++ {
		h.clock.Advance(pacing)
		h.clock.AwaitAsked(adoptionWindow)
		h.registry.wait()
		h.clock.Advance(adoptionWindow)
		h.registry.wait()
		if offer < maxReoffers {
			pacing *= 2
			h.clock.AwaitAsked(pacing)
		}
	}
}

// The reclaim tests are invariant D, the 2026-09-27 incident's second half:
// five transferred workspaces nobody adopted kept their quiesce holds and no
// daemon served them. An expired window now TAKES THE WORKSPACE BACK.

func TestAnExpiredAdoptionWindowTakesTheWorkspaceBack(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	expireAdoption(t, h)

	// Assert
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil || owner == nil || *owner != selfInstance {
		t.Fatalf("serving owner after the expiry = %v (%v), want this daemon again", owner, err)
	}
	if standing := h.c.Standing(ws); standing != StandingOwned {
		t.Fatalf("standing = %v, want owned: the workspace is served here again", standing)
	}
}

func TestAnExpiredAdoptionWindowReleasesTheTransfersHold(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	expireAdoption(t, h)

	// Assert
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
		t.Fatalf("Lease after the expiry = (held %v, %v), want the quiesce hold released", held, err)
	}
}

func TestAnExpiredAdoptionWindowEndsTheTransfersKeptDrain(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	expireAdoption(t, h)

	// Assert
	if ended := h.registry.EndedDrains(); len(ended) != 1 || ended[0] != ws {
		t.Fatalf("ended drains = %v, want the taken-back workspace's dispatch resumed", ended)
	}
}

func TestAnExpiredAdoptionWindowReattachesTheDetachedShim(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	expireAdoption(t, h)

	// Assert
	if adoptions := h.fleet.Adoptions(); len(adoptions) != 1 || adoptions[0] != ws {
		t.Fatalf("adoptions = %v, want the detached shim re-attached here", adoptions)
	}
}

func TestAnExpiredAdoptionWindowRecordsTheWorkspacesOwnFault(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	expireAdoption(t, h)
	faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired})

	// Assert
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if len(faults) != 1 {
		t.Fatalf("adoption-expiry faults = %d, want the workspace's own one", len(faults))
	}
	if !loggedError(h.log, opAdoption, "this daemon took it back") {
		t.Fatalf("records = %+v, want the reclaim stated at ERROR", h.log.Records())
	}
}

// TestAnExpiredAdoptionWindowRetractsTheTransferNotice pins that a take-back
// withdraws the notice that the workspace moved, after it was pushed: left
// standing, it was replayed to the page reloaded back here, and it swallowed
// the next transfer's identical notice (2026-10-12).
func TestAnExpiredAdoptionWindowRetractsTheTransferNotice(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	expireAdoption(t, h)

	// Assert
	var kinds []string
	for _, call := range h.pusher.Calls() {
		if call.WS == ws {
			kinds = append(kinds, call.Kind)
		}
	}
	if len(kinds) != 2 || kinds[0] != "transferred" || kinds[1] != "retract_transferred" {
		t.Fatalf("pushes for the workspace = %v, want [transferred retract_transferred]", kinds)
	}
}

// The re-offer tests are the 2026-10-12 incident: an expired window's
// take-back used to end the handover -- "not exiting" -- and the incumbent
// served the workspace alone for nine hours while the successor waited on its
// exit. A workspace taken back on an expired window is now offered again.

func TestAHandoverWaitingToReofferATakenBackWorkspaceDoesNotExit(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	expireAdoption(t, h)

	// Assert
	select {
	case <-h.exits:
		t.Fatalf("the daemon exited with a workspace it took back")
	default:
	}
	if !recordWithMessage(h, opHandover, "info", "the workspace was taken back after its adoption window expired; it is offered to the successor again") {
		t.Fatalf("records = %+v, want the re-offer stated at INFO", h.log.Records())
	}
}

func TestAnUncleanTakeBackIsNotOfferedAgainAndHoldsTheHandover(t *testing.T) {
	// Arrange: the take-back's re-attach of the shim fails.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	setAdoptErr(h.fleet, ws, errors.New("the shim would not answer the re-attach"))
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)

	// Act
	h.clock.Advance(adoptionWindow)
	h.registry.wait()
	h.c.handoverDone.Wait()

	// Assert
	if !loggedError(h.log, opHandover, "were reclaimed and are served here again") {
		t.Fatalf("records = %+v, want the unfinished handover at ERROR", h.log.Records())
	}
	if recordWithMessage(h, opHandover, "info", "the workspace was taken back after its adoption window expired; it is offered to the successor again") {
		t.Fatal("a workspace taken back uncleanly was offered again")
	}
}

// reofferOnce fires the pacing delay expireAdoption left armed and waits for
// the next offer's own adoption window.
func reofferOnce(t *testing.T, h *harness) {
	t.Helper()
	h.clock.Advance(adoptionWindow)
	h.clock.AwaitAsked(adoptionWindow)
	h.registry.wait()
}

func TestATakenBackWorkspaceIsTransferredAgainAfterItsDelay(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	expireAdoption(t, h)

	// Act
	reofferOnce(t, h)

	// Assert
	var kinds []string
	for _, call := range h.pusher.Calls() {
		if call.WS == ws {
			kinds = append(kinds, call.Kind)
		}
	}
	if len(kinds) != 3 || kinds[2] != "transferred" {
		t.Fatalf("pushes for the workspace = %v, want a fresh transfer notice after the retraction", kinds)
	}
}

func TestATakenBackColdGatedWorkspaceIsOfferedAgain(t *testing.T) {
	// Arrange: a parked shim runs no session, so it never re-announces facts.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.fleet.coldGates[ws] = &conversationv1.SessionCold{ContextTokens: 77}
	h.fleet.factsErr[ws] = context.DeadlineExceeded

	// Act
	expireAdoption(t, h)

	// Assert
	if !hasRecord(h, opHandover, "info", "the workspace was taken back after its adoption window expired; it is offered to the successor again") {
		t.Fatalf("records = %+v, want the cold-gated workspace offered again", records(h.log, opHandover))
	}
}

func TestATakenBackColdGatedWorkspaceWaitsForNoSessionFacts(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.fleet.coldGates[ws] = &conversationv1.SessionCold{ContextTokens: 77}
	h.fleet.factsErr[ws] = context.DeadlineExceeded

	// Act
	expireAdoption(t, h)

	// Assert
	if hasRecord(h, opTransfer, "error", "the re-attached shim never re-announced its session facts; this daemon cannot see its turn in flight, and the workspace is drawn degraded until it does") {
		t.Fatalf("records = %+v, want no wait on facts a parked shim never announces", records(h.log, opTransfer))
	}
}

func TestAReofferThatLandsLetsTheHandoverExit(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	expireAdoption(t, h)
	reofferOnce(t, h)
	lease, held, err := h.db.Lease(context.Background(), ws)
	if err != nil || !held {
		t.Fatalf("Lease = (%v, %v), want the re-offer's hold", held, err)
	}

	// Act: the successor adopts the second offer.
	if err := h.db.ClaimServing(context.Background(), ws, "daemon-successor"); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	if err := h.db.ReleaseLease(context.Background(), lease.ID); err != nil {
		t.Fatalf("ReleaseLease: %v", err)
	}

	// Assert
	awaitExit(t, h)
}

func TestEachExpiredReofferDoublesTheWaitBeforeTheNext(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	expireAdoption(t, h)
	reofferOnce(t, h)

	// Act: the second offer's window expires too.
	h.clock.Advance(adoptionWindow)
	h.registry.wait()

	// Assert
	h.clock.AwaitAsked(2 * adoptionWindow)
}

// TestAWorkspaceTheSuccessorClaimedKeepsItsTransferNotice pins that a reclaim
// the successor's claim won retracts nothing: the workspace did move.
func TestAWorkspaceTheSuccessorClaimedKeepsItsTransferNotice(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)
	if err := h.db.ClaimServing(context.Background(), ws, ids.InstanceID("daemon-successor")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}

	// Act
	if _, err := h.c.reclaim(context.Background(), ws, "", true, rowReleased, nil, dlog.Context{}); err != nil {
		t.Fatalf("reclaim: %v", err)
	}

	// Assert
	for _, call := range h.pusher.Calls() {
		if call.WS == ws && call.Kind == "retract_transferred" {
			t.Fatalf("pushes = %v, want no retraction of a transfer the successor won", h.pusher.Calls())
		}
	}
}

// TestAWorkspaceTheSuccessorClaimedIsNotTakenBack pins the arbitration: a
// successor that claimed the row keeps the workspace, however late.
func TestAWorkspaceTheSuccessorClaimedIsNotTakenBack(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)
	successor := ids.InstanceID("daemon-successor")
	if err := h.db.ClaimServing(context.Background(), ws, successor); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}

	// Act
	reclaimed, err := h.c.reclaim(context.Background(), ws, "", true, rowReleased, nil, dlog.Context{})

	// Assert
	if err != nil || reclaimed {
		t.Fatalf("reclaim = (%v, %v), want (false, nil): the successor won the row", reclaimed, err)
	}
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil || owner == nil || *owner != successor {
		t.Fatalf("serving owner = %v (%v), want the successor kept", owner, err)
	}
	h.clock.Advance(adoptionWindow)
	awaitExit(t, h)
}

// The failed-transfer tests are invariant A's handover half: a transfer that
// fails after its quiesce releases the hold it took and serves the workspace
// here again.

func TestATransferWhoseShimWillNotDetachReleasesItsHold(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.fleet.handOverErr[ws] = errFake

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()
	// The take-back is done once its re-offer waits out its pacing delay.
	h.clock.AwaitAsked(adoptionWindow)

	// Assert
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
		t.Fatalf("Lease after the failed transfer = (held %v, %v), want the quiesce hold released", held, err)
	}
}

func TestATransferWhoseServingReleaseFailsTakesTheWorkspaceBack(t *testing.T) {
	// Arrange
	fail := &atomic.Bool{}
	h := newHarness(t, func(d *Deps) { d.DB = releaseFailingDB{DB: d.DB, fail: fail} })
	ws, _ := h.workspace(t)
	fail.Store(true)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()
	// The take-back is done once its re-offer waits out its pacing delay.
	h.clock.AwaitAsked(adoptionWindow)

	// Assert
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
		t.Fatalf("Lease after the failed transfer = (held %v, %v), want the quiesce hold released", held, err)
	}
	if adoptions := h.fleet.Adoptions(); len(adoptions) != 1 || adoptions[0] != ws {
		t.Fatalf("adoptions = %v, want the detached shim re-attached here", adoptions)
	}
	if standing := h.c.Standing(ws); standing != StandingOwned {
		t.Fatalf("standing = %v, want owned", standing)
	}
}

func TestATransferTakenBackGivesTheFleetItsWorkspaceBack(t *testing.T) {
	// Arrange: the release fails after HandOver, so the transfer is taken back.
	fail := &atomic.Bool{}
	h := newHarness(t, func(d *Deps) { d.DB = releaseFailingDB{DB: d.DB, fail: fail} })
	ws, _ := h.workspace(t)
	fail.Store(true)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()
	// The take-back is done once its re-offer waits out its pacing delay.
	h.clock.AwaitAsked(adoptionWindow)

	// Assert: a start on it serves it here again.
	h.fleet.mu.Lock()
	reclaimed := append([]ids.WorkspaceID(nil), h.fleet.reclaimed...)
	h.fleet.mu.Unlock()
	if len(reclaimed) != 1 || reclaimed[0] != ws {
		t.Fatalf("reclaimed = %v, want the taken-back workspace given back to the fleet", reclaimed)
	}
}

func TestGiveUpServingWritesWhatTheRosterDerivedFirst(t *testing.T) {
	tests := []struct {
		name      string
		flushErr  error
		wantOwned bool
	}{
		{name: "the roster's writes made", flushErr: nil},
		{name: "the roster's writes not made", flushErr: errFake, wantOwned: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.workspace(t)
			h.failFlushes(tt.flushErr)

			// Act
			err := h.c.giveUpServing(context.Background(), ws)

			// Assert
			if !errors.Is(err, tt.flushErr) {
				t.Fatalf("giveUpServing = %v, want %v", err, tt.flushErr)
			}
			if got := h.Flushed(); len(got) != 1 || got[0] != (rosterFlush{ws: ws, owned: true}) {
				t.Fatalf("flushes = %+v, want one of the workspace while its row was still held", got)
			}
			owner, err := h.db.Serving(context.Background(), ws)
			if err != nil || (owner != nil) != tt.wantOwned {
				t.Fatalf("Serving = (%v, %v), want the row kept: %v", owner, err, tt.wantOwned)
			}
			if released := slices.Equal(h.FactsReleased(), []ids.WorkspaceID{ws}); released == tt.wantOwned {
				t.Fatalf("facts released = %v, want them released exactly with the row", h.FactsReleased())
			}
		})
	}
}

func TestReleaseServingReleasesTheFactsOfARowItNoLongerHolds(t *testing.T) {
	tests := []struct {
		name string
		// successor is the instance holding the row, none when empty.
		successor ids.InstanceID
		flushErr  error
		wantMoved bool
		// wantFlushed is whether the roster's writes were waited for, which only
		// a row no daemon holds yet still takes.
		wantFlushed bool
	}{
		{name: "already released", wantFlushed: true},
		{name: "already released, the roster's writes not made", flushErr: errFake, wantFlushed: true},
		{name: "already another daemon's", successor: "daemon-other", wantMoved: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ctx := context.Background()
			h := newHarness(t)
			ws, _ := h.workspace(t)
			if err := h.db.ReleaseServing(ctx, ws, h.c.deps.Instance); err != nil {
				t.Fatalf("ReleaseServing: %v", err)
			}
			if tt.successor != "" {
				if err := h.db.ClaimServing(ctx, ws, tt.successor); err != nil {
					t.Fatalf("ClaimServing: %v", err)
				}
			}

			h.failFlushes(tt.flushErr)

			// Act
			moved, err := h.c.releaseServing(ctx, ws, dlog.Context{})

			// Assert
			if !errors.Is(err, tt.flushErr) || moved != tt.wantMoved {
				t.Fatalf("releaseServing = (%v, %v), want (%v, %v)", moved, err, tt.wantMoved, tt.flushErr)
			}
			if got := len(h.Flushed()) == 1; got != tt.wantFlushed {
				t.Fatalf("flushes = %+v, want one: %v", h.Flushed(), tt.wantFlushed)
			}
			if got := slices.Equal(h.FactsReleased(), []ids.WorkspaceID{ws}); got != (tt.flushErr == nil) {
				t.Fatalf("facts released = %v, want them released unless the writes failed", h.FactsReleased())
			}
			if got := loggedError(h.log, opTransfer, "could not write what the roster derived"); got != (tt.flushErr != nil) {
				t.Fatalf("the failed flush at ERROR = %v, want %v", got, tt.flushErr != nil)
			}
		})
	}
}

func TestAFailedReleaseKeepsTheWorkspacesFactsHere(t *testing.T) {
	// Arrange
	fail := &atomic.Bool{}
	h := newHarness(t, func(d *Deps) { d.DB = releaseFailingDB{DB: d.DB, fail: fail} })
	ws, _ := h.workspace(t)
	fail.Store(true)

	// Act
	err := h.c.giveUpServing(context.Background(), ws)

	// Assert
	if err == nil {
		t.Fatal("giveUpServing = nil, want the failed release")
	}
	if got := h.FactsReleased(); len(got) != 0 {
		t.Fatalf("facts released = %v, want none: the row is still this daemon's", got)
	}
}

// TestARefusedAdoptionGivesUpItsRowAfterTheRostersWrites: the row goes back even
// when they fail, since the shim is already let go.
func TestARefusedAdoptionGivesUpItsRowAfterTheRostersWrites(t *testing.T) {
	tests := []struct {
		name     string
		flushErr error
	}{
		{name: "the roster's writes made"},
		{name: "the roster's writes not made", flushErr: errFake},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a claimed workspace whose adoption is refused.
			h := newHarness(t)
			ws, _ := h.workspace(t)
			h.failFlushes(tt.flushErr)

			// Act
			err := h.c.refuseAdopted(context.Background(), ws, "a test's refusal", dlog.Context{})

			// Assert
			if !errors.Is(err, ErrMidWorkRefused) || !errors.Is(err, tt.flushErr) && tt.flushErr != nil {
				t.Fatalf("refuseAdopted = %v, want the refusal joined with %v", err, tt.flushErr)
			}
			if got := h.Flushed(); len(got) != 1 || got[0] != (rosterFlush{ws: ws, owned: true}) {
				t.Fatalf("flushes = %+v, want one while the row was still held", got)
			}
			if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner != nil {
				t.Fatalf("Serving = (%v, %v), want the row given back", owner, err)
			}
			if got := h.FactsReleased(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
				t.Fatalf("facts released = %v, want the workspace's", got)
			}
			if got := loggedError(h.log, opAdopt, "could not write what the roster derived"); got != (tt.flushErr != nil) {
				t.Fatalf("the failed flush at ERROR = %v, want %v", got, tt.flushErr != nil)
			}
		})
	}
}

func TestATransferWhoseRosterWritesFailIsTakenBack(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.failFlushes(errFake)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()
	// The take-back is done once its re-offer waits out its pacing delay.
	h.clock.AwaitArmed(adoptionWindow)

	// Assert
	if standing := h.c.Standing(ws); standing != StandingOwned {
		t.Fatalf("standing = %v, want owned", standing)
	}
	if !loggedError(h.log, opTransfer, "could not release serving ownership") {
		t.Fatalf("records = %+v, want the failed release at ERROR", h.log.Records())
	}
}

// TestATakenBackWorkspacesFactsAreSettledAgain: the roster hands its
// visibility to the store again on it, which refused it while the row was gone,
// and it is told before a call for the workspace is answered here again.
func TestATakenBackWorkspacesFactsAreSettledAgain(t *testing.T) {
	// Arrange
	var h *harness
	var standings []Standing
	h = newHarness(t, func(d *Deps) {
		told := d.FactsSettled
		d.FactsSettled = func(ws ids.WorkspaceID) {
			standing := h.c.Standing(ws)
			h.mu.Lock()
			standings = append(standings, standing)
			h.mu.Unlock()
			told(ws)
		}
	})
	ws, _ := h.workspace(t)

	// Act: the transfer went out, and no successor adopted the workspace.
	expireAdoption(t, h)

	// Assert
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Equal(h.settled, []ids.WorkspaceID{ws}) || !slices.Equal(standings, []Standing{StandingTransferringAway}) {
		t.Fatalf("settled = %v while it stood %v, want the taken-back workspace once, before it is served here", h.settled, standings)
	}
}

// releaseFailingDB refuses ReleaseServing while fail is set.
type releaseFailingDB struct {
	wsm.DB
	fail *atomic.Bool
}

func (d releaseFailingDB) ReleaseServing(ctx context.Context, ws ids.WorkspaceID, instance ids.InstanceID) error {
	if d.fail.Load() {
		return errFake
	}
	return d.DB.ReleaseServing(ctx, ws, instance)
}

func TestAnAdoptionThatLandedRecordsNoFault(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	successor := ids.InstanceID("daemon-successor")

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)
	if err := h.db.ClaimServing(context.Background(), ws, successor); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	h.clock.Advance(adoptionWindow)
	awaitExit(t, h)
	faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired})

	// Assert
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if len(faults) != 0 {
		t.Fatalf("adoption-expiry faults = %d, want none once the successor claimed the workspace", len(faults))
	}
}

// TestTheIncumbentDoesNotExitBeforeTheSuccessorDrainsTheHandedHold pins the
// ordering the successor's adoption rests on: it claims the serving row BEFORE
// it dials the shim and drains the handover hold, so a window that ended at the
// claim let this daemon exit mid-adoption, and its state handle's close
// released the hold under the successor's drain ("wsm: not found"). The window
// now ends only once the hold this transfer handed over is gone.
func TestTheIncumbentDoesNotExitBeforeTheSuccessorDrainsTheHandedHold(t *testing.T) {
	// Arrange
	var ws ids.WorkspaceID
	probe := &servingProbeDB{looks: make(chan struct{}, 64)}
	heldAtExit := make(chan bool, 1)
	h := newHarness(t, func(d *Deps) {
		probe.DB = d.DB
		d.DB = probe
		d.Exit = func(ctx context.Context) error {
			_, held, err := probe.DB.Lease(ctx, ws)
			if err != nil {
				t.Errorf("Lease at the exit: %v", err)
			}
			heldAtExit <- held
			return nil
		}
	})
	ws, _ = h.workspace(t)
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)
	hold, held, err := h.db.Lease(context.Background(), ws)
	if err != nil || !held {
		t.Fatalf("Lease after the transfer = (held %v, %v), want the handed quiesce hold", held, err)
	}

	// Act: the successor claims the row, and the window looks at it -- at the
	// claim's own commit -- while the hold it has yet to drain still stands.
	probe.armed.Store(true)
	if err := h.db.ClaimServing(context.Background(), ws, ids.InstanceID("daemon-successor")); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	select {
	case <-probe.looks:
	case held := <-heldAtExit:
		t.Fatalf("the incumbent exited after the successor's claim with the hold standing = %v, want it to wait for the drain", held)
	case <-time.After(10 * time.Second):
		t.Fatalf("the adoption window never looked at the claimed workspace")
	}
	if err := h.db.ReleaseLease(context.Background(), hold.ID); err != nil {
		t.Fatalf("ReleaseLease (the successor's drain): %v", err)
	}

	// Assert
	select {
	case held := <-heldAtExit:
		if held {
			t.Fatalf("the incumbent exited with the handed hold still standing")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the incumbent never exited after the successor drained the hold; steps %v", h.order.Taken())
	}
}

// TestAnAdoptionCommittedAsTheWindowFirstLooksStillEndsIt pins the order the
// adoption window follows pathfollow.Follow's contract in: it subscribes to
// the shared state's changes BEFORE its first look. Looking first, a successor
// whose claim and drain committed between that look and the subscription was
// never seen, so the window held the incumbent's exit for its whole length
// (TestWebappLayer/WebappLayerRestartHandover, "daemon did not exit" under a
// loaded merge gate, 2026-11-10).
func TestAnAdoptionCommittedAsTheWindowFirstLooksStillEndsIt(t *testing.T) {
	// Arrange: the successor's claim and drain commit inside the window's
	// first look, after the look has read the row unclaimed.
	probe := &adoptDuringLookDB{successor: ids.InstanceID("daemon-successor")}
	h := newHarness(t, func(d *Deps) {
		probe.DB = d.DB
		d.DB = probe
	})
	h.workspace(t)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}

	// Assert: the commit ends the window, with no expiry fired.
	awaitExit(t, h)
	if !probe.adopted.Load() {
		t.Fatalf("the incumbent exited before the successor adopted")
	}
}

// adoptDuringLookDB commits the successor's adoption, its claim and the drain
// of the handed hold, inside the first serving-ownership read that finds the
// row released with the hold still standing: the adoption window's first
// look. The read still answers what it found before the commit.
type adoptDuringLookDB struct {
	wsm.DB
	successor ids.InstanceID
	adopted   atomic.Bool
}

func (d *adoptDuringLookDB) Serving(ctx context.Context, ws ids.WorkspaceID) (*ids.InstanceID, error) {
	owner, err := d.DB.Serving(ctx, ws)
	if err != nil || owner != nil || d.adopted.Load() {
		return owner, err
	}
	hold, held, err := d.DB.Lease(ctx, ws)
	if err != nil || !held {
		return owner, err
	}
	if err := d.DB.ReleaseLease(ctx, hold.ID); err != nil {
		return nil, err
	}
	if err := d.DB.ClaimServing(ctx, ws, d.successor); err != nil {
		return nil, err
	}
	d.adopted.Store(true)
	return owner, nil
}

// servingProbeDB signals every serving-ownership read once armed, so a test
// knows the adoption window has looked at a claim it made.
type servingProbeDB struct {
	wsm.DB
	armed atomic.Bool
	looks chan struct{}
}

func (d *servingProbeDB) Serving(ctx context.Context, ws ids.WorkspaceID) (*ids.InstanceID, error) {
	owner, err := d.DB.Serving(ctx, ws)
	if d.armed.Load() {
		select {
		case d.looks <- struct{}{}:
		default:
		}
	}
	return owner, err
}

func TestTransferAcceptsServingOwnershipThatAlreadyMoved(t *testing.T) {
	successor := ids.InstanceID("daemon-successor")
	tests := []struct {
		name string
		// during says the successor claims the workspace while the transfer runs,
		// and otherwise it has before the transfer began.
		during  bool
		message string
	}{
		{name: "before the transfer", message: "the successor already owns the workspace; its intake is not held here"},
		{name: "during the transfer", during: true, message: "the successor already owns the workspace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			var h *harness
			claim := func(ws ids.WorkspaceID) {
				if err := h.db.ClaimServing(context.Background(), ws, successor); err != nil {
					t.Fatalf("ClaimServing(successor): %v", err)
				}
			}
			h = newHarness(t, func(d *Deps) {
				quiesce := d.Quiesce
				d.Quiesce = func(ctx context.Context, ws ids.WorkspaceID) (ids.LeaseID, error) {
					lease, err := quiesce(ctx, ws)
					if tt.during {
						claim(ws)
					}
					return lease, err
				}
			})
			ws, _ := h.workspace(t)
			record, err := h.db.Workspace(context.Background(), ws)
			if err != nil {
				t.Fatalf("Workspace: %v", err)
			}
			if !tt.during {
				claim(ws)
			}
			var windows sync.WaitGroup
			finished := make(chan struct{})
			close(finished)

			// Act.
			err = h.c.transfer(context.Background(), record, &handoverPlan{successor: "127.0.0.1:7788"}, &windows, finished)
			windows.Wait()

			// Assert.
			if err != nil {
				t.Fatalf("transfer after the successor claimed serving = %v, want success", err)
			}
			infos := levelRecords(records(h.log, opTransfer), "info")
			found := false
			for _, record := range infos {
				if record.Message == tt.message && record.Context["owner"] == string(successor) {
					found = true
				}
			}
			if !found {
				t.Fatalf("INFO records = %+v, want the already-owned transition", infos)
			}
		})
	}
}

func TestAHandoverAsksEveryTransferForTheDispatchQuietGate(t *testing.T) {
	// Arrange: two workspaces, the first busy.
	h := newHarness(t)
	busy, _ := h.workspace(t)
	h.workspace(t)
	h.freeness.SetFree(busy, false)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()

	// Assert: a handover never waits on work, busy or not.
	requests := h.registry.Requests()
	if len(requests) != 2 {
		t.Fatalf("requests = %+v, want one transfer per workspace", requests)
	}
	for _, call := range requests {
		if call.Req.WaitFor != bounce.GateDispatchQuiet {
			t.Fatalf("transfer of %s waits for %s, want dispatch_quiet", call.WS, call.Req.WaitFor)
		}
	}
}

func TestAForcedHandoverTransfersEveryWorkspaceNow(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.freeness.SetFree(ws, false)

	// Act
	accepted, err := h.c.HandOver(context.Background(), forcedAsk)
	if err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)
	h.successorAdopts(t)
	h.clock.Advance(adoptionWindow)
	awaitExit(t, h)

	// Assert
	if !accepted.Forced || accepted.Busy != 1 {
		t.Fatalf("acceptance = %+v, want forced with the one busy workspace counted", accepted)
	}
	requests := h.registry.Requests()
	if len(requests) != 1 || !requests[0].Req.Force || !requests[0].Req.KeepDraining {
		t.Fatalf("requests = %+v, want one forced, kept-draining transfer", requests)
	}
	m, found, err := ReadManifest(h.c.deps.IntentManifest)
	if err != nil || !found || !m.Forced {
		t.Fatalf("manifest forced = %v (found %v, err %v), want the successor told the handover was forced", m.Forced, found, err)
	}
}

func TestAHandoverWithATransferTheRegistryRefusedDoesNotExit(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	h.registry.err = errFake

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()

	// Assert
	select {
	case <-h.exits:
		t.Fatalf("the daemon exited with a workspace it still serves")
	default:
	}
	if !loggedError(h.log, opTransfer, "the bounce registry refused the workspace's transfer") {
		t.Fatalf("records = %+v, want the refusal at ERROR", h.log.Records())
	}
}

func TestAHandoverWithAFailedTransferDoesNotExit(t *testing.T) {
	// Arrange: the transfer fails and its take-back does too.
	h := newHarness(t)
	h.workspace(t)
	failTransferUncleanly(t, h)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()
	h.c.handoverDone.Wait()

	// Assert
	select {
	case <-h.exits:
		t.Fatalf("the daemon exited with a workspace whose transfer failed")
	default:
	}
	if !loggedError(h.log, opHandover, "the handover cannot finish") {
		t.Fatalf("records = %+v, want the unfinished handover at ERROR", h.log.Records())
	}
}

// TestTheManifestNamesAWorkspaceWithNoShimAsNoSession covers the write site of
// the bounce accounting: a workspace registered and never opened has no
// process to preserve, so calling its entry `preserve` would make its free
// lock read on the successor as a session that silently died — a fault raised
// on the most ordinary handover there is.
func TestTheManifestNamesAWorkspaceWithNoShimAsNoSession(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, h *harness, ws ids.WorkspaceID)
	}{
		{
			name: "a session row with no pid and no shim held",
			arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
				if err := h.db.SetShimPID(context.Background(), ws, nil); err != nil {
					t.Fatalf("SetShimPID: %v", err)
				}
				delete(h.fleet.live, ws)
			},
		},
		{
			// The row keeps the pid of a shim that left by a path other than
			// the park: the same dead pids were re-read as preserved at every
			// handover.
			name: "a session row whose pid names a shim the fleet no longer holds",
			arrange: func(_ *testing.T, h *harness, ws ids.WorkspaceID) {
				delete(h.fleet.live, ws)
			},
		},
		{
			name: "a shim the fleet holds that has died",
			arrange: func(_ *testing.T, h *harness, ws ids.WorkspaceID) {
				h.fleet.live[ws].Die()
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, dir := h.workspace(t)
			tc.arrange(t, h, ws)

			// Act
			m := h.c.manifest(context.Background(), "127.0.0.1:1", []workspacestate.Workspace{{ID: ws, Dir: dir}},
				map[ids.WorkspaceID]Participants{})

			// Assert
			if len(m.Sessions) != 1 {
				t.Fatalf("manifest sessions = %d, want the workspace's entry (it arms the rendezvous)", len(m.Sessions))
			}
			if got := m.Sessions[0]; got.Intent != IntentNoSession || got.ShimPID != 0 {
				t.Fatalf("entry = %+v, want %s with no pid", got, IntentNoSession)
			}
		})
	}
}

// TestTheManifestNamesAWorkspaceWithALiveShimAsPreserve is the other side: a
// running shim IS handed over alive, and its free lock on the successor is the
// genuine evidence that it died.
func TestTheManifestNamesAWorkspaceWithALiveShimAsPreserve(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, dir := h.workspace(t)

	// Act
	m := h.c.manifest(context.Background(), "127.0.0.1:1", []workspacestate.Workspace{{ID: ws, Dir: dir}},
		map[ids.WorkspaceID]Participants{})

	// Assert
	if len(m.Sessions) != 1 || m.Sessions[0].Intent != IntentPreserve {
		t.Fatalf("manifest sessions = %+v, want one preserve entry", m.Sessions)
	}
	if m.Sessions[0].ShimPID == 0 {
		t.Fatalf("shim pid = 0, want the running shim's pid on a preserve entry")
	}
}

// A MERGED WORKSPACE IS THE CASE THESE COVER. The merge removes the worktree
// and leaves the registry row, so the handover cannot transfer the workspace —
// the successor cannot even resolve a log sink for a directory that is gone.
// Its SHIM is still running, though, and this daemon is the only thing that
// knows the process exists.

// untransferableWorkspace is a workspace this daemon serves whose worktree has
// been removed under it, exactly as a merge's terminal removes it.
func untransferableWorkspace(t *testing.T, h *harness) *fakeShim {
	t.Helper()
	ws, dir := h.workspace(t)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove the merged workspace's worktree: %v", err)
	}
	return h.fleet.live[ws]
}

// TestHandoverStandsDownAWorkspaceItCannotTransfer asserts the obligation the
// split creates: a served workspace that is not handed over does not simply
// stay behind, because nothing after this daemon knows its shim exists.
func TestHandoverStandsDownAWorkspaceItCannotTransfer(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	merged := untransferableWorkspace(t, h)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	kills := merged.ForceKills()
	if len(kills) != 1 {
		t.Fatalf("the untransferred workspace's shim took %d kills, want 1", len(kills))
	}
	if !kills[0].Force {
		t.Fatalf("kill = %+v, want a forced one: this daemon is already exiting", kills[0])
	}
}

// TestStandDownLiveAnswersWhetherAShimWasHeld covers the one stand-down that a
// surrender, the exit and a finished workspace's transfer share.
func TestStandDownLiveAnswersWhetherAShimWasHeld(t *testing.T) {
	tests := []struct {
		name      string
		live      bool
		forceErr  error
		wantHeld  bool
		wantKills int
	}{
		{name: "no live shim, so nothing is stood down"},
		{name: "a live shim is stood down", live: true, wantHeld: true, wantKills: 1},
		{name: "a live shim that will not go", live: true, forceErr: errFake, wantHeld: true, wantKills: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.workspace(t)
			shim := h.fleet.live[ws]
			shim.SetForceError(tt.forceErr)
			if !tt.live {
				delete(h.fleet.live, ws)
			}

			// Act
			held, err := h.c.standDownLive(context.Background(), ws)

			// Assert
			if held != tt.wantHeld || !errors.Is(err, tt.forceErr) {
				t.Fatalf("standDownLive = (%v, %v), want (%v, %v)", held, err, tt.wantHeld, tt.forceErr)
			}
			if got := len(shim.ForceKills()); got != tt.wantKills {
				t.Fatalf("force kills = %d, want %d", got, tt.wantKills)
			}
		})
	}
}

// TestAStandDownThatHangsEndsAtItsBound: an unbounded one held every transfer
// behind it, and the successor never took over.
func TestAStandDownThatHangsEndsAtItsBound(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) { d.StandDownCallBound = time.Millisecond })
	ws, _ := h.linkedWorkspace(t)
	shim := h.fleet.live[ws]
	shim.killHangs = true
	finishWhileSuspended(t, h)

	// Act
	if err := runHandover(t, h, 0); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if kills := len(shim.ForceKills()); kills != 1 {
		t.Fatalf("force kills = %d, want the hung shim killed at the bound", kills)
	}
}

// TestHandoverNeverTransfersAClosedWorkspace asserts the defense in depth
// behind wsm.MarkFinished's release: a closed row still naming this daemon (the
// stale record 498b3b658c074bf4 carried, 2026-09-27) is never transferred.
func TestHandoverNeverTransfersAClosedWorkspace(t *testing.T) {
	tests := []struct {
		name         string
		close        bool
		live         bool
		wantTransfer bool
		wantKills    int
	}{
		{name: "an open served workspace is transferred", close: false, live: true, wantTransfer: true, wantKills: 0},
		{name: "a closed row with a stale serving claim is not transferred", close: true, live: false, wantTransfer: false, wantKills: 0},
		{name: "a closed row with a live session is stood down, not transferred", close: true, live: true, wantTransfer: false, wantKills: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ctx := context.Background()
			h := newHarness(t)
			workspace := h.workspace
			if tt.close {
				workspace = h.linkedWorkspace
			}
			ws, _ := workspace(t)
			shim := h.fleet.live[ws]
			if tt.close {
				if err := h.db.MarkFinished(ctx, ws, workspacestate.Finish{At: time.Now(), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
					t.Fatalf("MarkFinished: %v", err)
				}
				// The stale record: a closed row a leaked path left served.
				if claim, err := h.db.ClaimUnownedServingEvenFinished(ctx, ws, selfInstance); err != nil || !claim.Claimed {
					t.Fatalf("ClaimUnownedServingEvenFinished = %+v, %v; want the row claimed", claim, err)
				}
			}
			if !tt.live {
				delete(h.fleet.live, ws)
			}
			adoptions := 0
			if tt.wantTransfer {
				adoptions = 1
			}

			// Act
			if err := runHandover(t, h, adoptions); err != nil {
				t.Fatalf("Handover: %v", err)
			}

			// Assert
			transferred := false
			for _, call := range h.registry.Requests() {
				if call.WS == ws && call.Req.Reason == string(ReasonHandoverTransfer) {
					transferred = true
				}
			}
			if transferred != tt.wantTransfer {
				t.Fatalf("transferred = %v, want %v; requests %+v", transferred, tt.wantTransfer, h.registry.Requests())
			}
			if got := len(shim.ForceKills()); got != tt.wantKills {
				t.Fatalf("force kills = %d, want %d", got, tt.wantKills)
			}
		})
	}
}

// TestHandoverEndsAnUntransferredSessionBeforeStoppingItsProcess asserts the
// order: the shim writes its own terminals as the session ends, and a signal
// alone gives it no chance to.
func TestHandoverEndsAnUntransferredSessionBeforeStoppingItsProcess(t *testing.T) {
	// Arrange
	h := newHarness(t)
	merged := untransferableWorkspace(t, h)

	// Act
	if err := runHandover(t, h, 0); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if len(merged.KillRequests()) != 1 {
		t.Fatalf("the untransferred workspace's session took %d kill calls, want 1", len(merged.KillRequests()))
	}
	taken := h.order.Taken()
	kill, force := indexOf(taken, "kill_session"), indexOf(taken, "force_kill")
	if kill < 0 || force < 0 || kill > force {
		t.Fatalf("steps = %v, want the session ended before the process was stopped", taken)
	}
}

// TestHandoverStillExitsWhenAnUntransferredShimWillNotGo asserts the failure is
// RECORDED and stepped over: an exit skipped over a leaked shim leaks the
// daemon too.
func TestHandoverStillExitsWhenAnUntransferredShimWillNotGo(t *testing.T) {
	// Arrange
	h := newHarness(t)
	merged := untransferableWorkspace(t, h)
	merged.SetForceError(errors.New("the kernel will not let it go"))

	// Act
	err := runHandover(t, h, 0)

	// Assert
	if err != nil {
		t.Fatalf("Handover: %v, want the exit to happen anyway", err)
	}
	if !loggedError(h.log, opHandover, "will outlive this daemon") {
		t.Fatalf("no error record says the shim will outlive this daemon: %v", h.log.Records())
	}
}

// TestHandoverNeverStopsAShimItTransferred asserts the other half of the same
// accounting: a transferred shim is the successor's to adopt, and stopping it
// would take the workspace's kernel lock down with it.
func TestHandoverNeverStopsAShimItTransferred(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	transferred := h.fleet.live[ws]

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if kills := transferred.ForceKills(); len(kills) != 0 {
		t.Fatalf("a transferred shim took %d kills, want none: it is the successor's to adopt", len(kills))
	}
}

// loggedError reports whether an ERROR record under an operation carries the
// substring.
func loggedError(log *dlog.TestSurfaces, operation, substr string) bool {
	for _, rec := range records(log, operation) {
		if rec.Level == dlog.LevelError && strings.Contains(rec.Message, substr) {
			return true
		}
	}
	return false
}

// loggedErrorWith reports an ERROR under operation whose message holds substr
// and whose cause holds cause.
func loggedErrorWith(log *dlog.TestSurfaces, operation, substr, cause string) bool {
	for _, rec := range records(log, operation) {
		got, _ := rec.Context["cause"].(string)
		if rec.Level == dlog.LevelError && strings.Contains(rec.Message, substr) && strings.Contains(got, cause) {
			return true
		}
	}
	return false
}

// Quiesced answers the workspaces whose intake was quiesced, in order.
func (h *harness) Quiesced() []ids.WorkspaceID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]ids.WorkspaceID(nil), h.quiesced...)
}

// Drained answers the workspaces whose held intake was drained, in order.
func (h *harness) Drained() []ids.WorkspaceID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]ids.WorkspaceID(nil), h.drained...)
}

// DrainedHolds answers the hold each drain was handed, in drain order.
func (h *harness) DrainedHolds() []*ids.LeaseID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*ids.LeaseID(nil), h.drainedHolds...)
}

// listFailingDB is the state client with its workspace listing refusable, so
// the handover's `served` step fails AFTER the successor is up.
type listFailingDB struct {
	wsm.DB
	fail *atomic.Bool
}

func (d listFailingDB) ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error) {
	if d.fail.Load() {
		return nil, errFake
	}
	return d.DB.ListWorkspaces(ctx)
}

// failureAfterSpawn is one way a handover fails once its successor exists:
// how to cause it, how to heal it, and the ERROR that names it.
type failureAfterSpawn struct {
	name string
	// deps wires the failure into the controller's collaborators.
	deps func(t *testing.T, fail *atomic.Bool) func(*Deps)
	// arm causes the failure on the harness before the handover.
	arm func(t *testing.T, h *harness, fail *atomic.Bool)
	// heal undoes it, so the next handover can succeed.
	heal func(t *testing.T, h *harness, fail *atomic.Bool)
	// logged is the handover's own ERROR for the failure.
	logged string
}

// failuresAfterSpawn is every failure path between the spawn and the
// acceptance.
func failuresAfterSpawn() []failureAfterSpawn {
	noDeps := func(*testing.T, *atomic.Bool) func(*Deps) { return func(*Deps) {} }
	return []failureAfterSpawn{
		{
			name: "the successor started and never reported",
			deps: noDeps,
			arm: func(_ *testing.T, h *harness, _ *atomic.Bool) {
				h.spawner.err = errFake
				h.spawner.startedThenFailed = true
			},
			heal: func(_ *testing.T, h *harness, _ *atomic.Bool) {
				h.spawner.err = nil
				h.spawner.startedThenFailed = false
			},
			logged: "the successor did not come up",
		},
		{
			name: "the successor exited before it answered a health probe",
			deps: noDeps,
			arm: func(_ *testing.T, h *harness, _ *atomic.Bool) {
				h.spawner.readyErr = &SuccessorExitedError{PID: fakeSuccessorPID, Exit: "exit status 1"}
			},
			heal: func(_ *testing.T, h *harness, _ *atomic.Bool) {
				h.spawner.readyErr = nil
			},
			logged: "the successor never proved it was serving",
		},
		{
			name: "listing what is served failed",
			deps: func(_ *testing.T, fail *atomic.Bool) func(*Deps) {
				return func(d *Deps) { d.DB = listFailingDB{DB: d.DB, fail: fail} }
			},
			arm:    func(_ *testing.T, _ *harness, fail *atomic.Bool) { fail.Store(true) },
			heal:   func(_ *testing.T, _ *harness, fail *atomic.Bool) { fail.Store(false) },
			logged: "could not list what this daemon serves",
		},
		{
			name: "the manifest could not be written after the announcement",
			deps: noDeps,
			arm: func(t *testing.T, h *harness, _ *atomic.Bool) {
				// A regular file where the manifest's directory should be makes
				// the write fail at its MkdirAll.
				blocker := filepath.Join(t.TempDir(), "not-a-dir")
				if err := os.WriteFile(blocker, nil, 0o644); err != nil {
					t.Fatalf("write the blocker: %v", err)
				}
				h.c.deps.IntentManifest = filepath.Join(blocker, "manifest.json")
			},
			heal: func(t *testing.T, h *harness, _ *atomic.Bool) {
				h.c.deps.IntentManifest = filepath.Join(t.TempDir(), "intent", "manifest.json")
			},
			logged: "the intent manifest could not be written after the announcement",
		},
	}
}

// TestASuccessorThatDiesBeforeItIsReadyIsHandedNothing is invariant C, the
// 2026-09-27 incident's first half: the successor reported its address and
// exited before it could serve. Nothing may be quiesced, announced or asked
// of the bounce registry, no lease may be taken, and the ERROR names the
// successor's exit.
func TestASuccessorThatDiesBeforeItIsReadyIsHandedNothing(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.spawner.readyErr = &SuccessorExitedError{PID: fakeSuccessorPID, Exit: "exit status 1"}

	// Act
	_, err := h.c.HandOver(context.Background(), unforcedAsk)

	// Assert
	var exited *SuccessorExitedError
	if !errors.As(err, &exited) {
		t.Fatalf("HandOver = %v, want the successor's exit", err)
	}
	if len(h.announcer.Sent()) != 0 || len(h.registry.Requests()) != 0 || len(h.Quiesced()) != 0 {
		t.Fatalf("announced %d, transfers asked %d, quiesced %v: want nothing touched",
			len(h.announcer.Sent()), len(h.registry.Requests()), h.Quiesced())
	}
	if _, held, dbErr := h.db.Lease(context.Background(), ws); dbErr != nil || held {
		t.Fatalf("Lease after the abandoned handover = (held %v, %v), want none", held, dbErr)
	}
	if !loggedErrorWith(h.log, opHandover, "the successor never proved it was serving", "exit status 1") {
		t.Fatalf("records = %+v, want the ERROR naming the successor's exit", h.log.Records())
	}
}

func TestAHandoverThatFailsAfterTheSpawnStopsItsSuccessorAndReleasesTheSlot(t *testing.T) {
	for _, tc := range failuresAfterSpawn() {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			fail := &atomic.Bool{}
			h := newHarness(t, tc.deps(t, fail))
			h.workspace(t)
			tc.arm(t, h, fail)

			// Act
			_, err := h.c.HandOver(context.Background(), unforcedAsk)

			// Assert
			if err == nil {
				t.Fatalf("HandOver succeeded through the failure")
			}
			if live := h.spawner.Live(); live != 0 {
				t.Fatalf("successors still standing = %d, want the abandoned one stopped", live)
			}
			if _, rolling := h.c.RollingOut(); rolling {
				t.Fatalf("the handover is still in flight after it was abandoned")
			}
			if !loggedError(h.log, opHandover, tc.logged) {
				t.Fatalf("records = %+v, want %q at ERROR", h.log.Records(), tc.logged)
			}
		})
	}
}

func TestTheDeployAfterAFailedHandoverNeverHasTwoSuccessors(t *testing.T) {
	for _, tc := range failuresAfterSpawn() {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			fail := &atomic.Bool{}
			h := newHarness(t, tc.deps(t, fail))
			ws, _ := h.workspace(t)
			h.freeness.SetFree(ws, false)
			tc.arm(t, h, fail)
			if _, err := h.c.HandOver(context.Background(), unforcedAsk); err == nil {
				t.Fatalf("the first HandOver succeeded through the failure")
			}
			tc.heal(t, h, fail)

			// Act
			_, err := h.c.HandOver(context.Background(), unforcedAsk)

			// Assert
			if err != nil {
				t.Fatalf("second HandOver: %v, want it accepted", err)
			}
			if told := h.spawner.Told(); len(told) != 2 {
				t.Fatalf("spawns = %d, want the failed one and its replacement", len(told))
			}
			if live := h.spawner.Live(); live != 1 {
				t.Fatalf("successors standing = %d, want exactly the second handover's", live)
			}
		})
	}
}

func TestAnAbandonedHandoverDisarmsTheRendezvousItsAnnouncementArmed(t *testing.T) {
	// Arrange: the manifest fails after the announcement armed the rendezvous.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	var manifestFailure failureAfterSpawn
	for _, f := range failuresAfterSpawn() {
		if f.name == "the manifest could not be written after the announcement" {
			manifestFailure = f
		}
	}
	manifestFailure.arm(t, h, &atomic.Bool{})

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err == nil {
		t.Fatalf("HandOver succeeded with an unwritable manifest")
	}

	// Assert
	if n := h.c.ExpectedParticipants(ws); n != 0 {
		t.Fatalf("expected participants = %d after the abandon, want the rendezvous disarmed", n)
	}
	h.c.mu.Lock()
	_, armed := h.c.rendezvous[ws]
	h.c.mu.Unlock()
	if armed {
		t.Fatalf("the abandoned handover left its rendezvous armed")
	}
}

func TestAHandoverWhoseSuccessorWillNotStopStaysInFlight(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	h.spawner.err = errFake
	h.spawner.startedThenFailed = true
	h.spawner.stopErr = errors.New("the successor was killed but not reaped")
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err == nil {
		t.Fatalf("the first HandOver succeeded with a successor that never reported")
	}
	h.spawner.err = nil
	h.spawner.startedThenFailed = false

	// Act
	_, err := h.c.HandOver(context.Background(), unforcedAsk)

	// Assert
	var inFlight *ErrAlreadyRollingOut
	if !errors.As(err, &inFlight) {
		t.Fatalf("err = %v, want *ErrAlreadyRollingOut while the unstopped successor may still run", err)
	}
	if told := h.spawner.Told(); len(told) != 1 {
		t.Fatalf("spawns = %d, want no second successor beside the one that would not stop", len(told))
	}
	if !loggedError(h.log, opHandover, "could not be stopped") {
		t.Fatalf("records = %+v, want the unstoppable successor at ERROR", h.log.Records())
	}
}

func TestASpawnThatStartedNothingIsNotStopped(t *testing.T) {
	// Arrange: the binary would not start, so there is no process to own.
	h := newHarness(t)
	h.workspace(t)
	h.spawner.err = errFake

	// Act
	_, err := h.c.HandOver(context.Background(), unforcedAsk)

	// Assert
	if err == nil {
		t.Fatalf("HandOver succeeded with no successor")
	}
	if stops := h.spawner.Stops(); stops != 0 {
		t.Fatalf("stops = %d, want none: nothing was started", stops)
	}
	if _, rolling := h.c.RollingOut(); rolling {
		t.Fatalf("a handover that started nothing still holds the slot")
	}
}

// TestAHandoverRemovesAStaleManifestBeforeItsSuccessorBoots pins that a
// joining successor can never read an EARLIER bounce's manifest as this
// handover's intent: it starts looking the moment it boots, before the
// incumbent has written anything.
func TestAHandoverRemovesAStaleManifestBeforeItsSuccessorBoots(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.participants.Set(ws, Participants{Host: true})
	if err := h.c.writeManifest(context.Background(), Manifest{
		Daemon: ids.InstanceID("daemon-long-gone"), WrittenAt: instant,
	}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}
	var presentAtSpawn atomic.Bool
	h.spawner.onSpawn = func() {
		_, err := os.Stat(h.c.deps.IntentManifest)
		presentAtSpawn.Store(err == nil)
	}

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if presentAtSpawn.Load() {
		t.Fatalf("the stale intent manifest was still on disk when the successor was spawned")
	}
}

// TestATransferSuspendsTheWorkspacesMergeBeforeItsShimMoves pins the merge's
// move: it drives the workspace's own session, so it stops while the shim is
// still this daemon's.
func TestATransferSuspendsTheWorkspacesMergeBeforeItsShimMoves(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	taken := h.order.Taken()
	quiesce, suspend, detach := indexOf(taken, "quiesce"), indexOf(taken, "suspend_merge"), indexOf(taken, "detach")
	if quiesce < 0 || suspend < 0 || detach < 0 || quiesce > suspend || suspend > detach {
		t.Fatalf("steps = %v, want the merge suspended after the quiesce and before the detach", taken)
	}
	if calls := h.merges.called(); len(calls) != 1 || calls[0] != "suspend "+string(ws) {
		t.Fatalf("merge calls = %v, want one suspension of %s", calls, ws)
	}
}

// TestATransferWhoseMergeWillNotSuspendIsTakenBack covers the refusal: a merge
// still driving the session is never handed over under it, and the workspace
// is served here again with its merges taken back.
func TestATransferWhoseMergeWillNotSuspendIsTakenBack(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	shim := h.fleet.live[ws]
	h.merges.suspendErr = errors.New("the merge did not let go")

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()

	// Assert
	if shim.Detached() {
		t.Fatal("a workspace whose merge would not suspend had its shim detached")
	}
	if calls := h.merges.called(); len(calls) != 2 || calls[1] != "adopt "+string(ws) {
		t.Fatalf("merge calls = %v, want the suspension then this daemon taking the merges back", calls)
	}
	if !loggedError(h.log, opTransfer, "could not suspend the workspace's merge") {
		t.Fatalf("records = %+v, want the refused suspension at ERROR", h.log.Records())
	}
}

// markLanded finishes WS as its landing does, which frees its serving row too.
func markLanded(t *testing.T, db wsm.DB, ws ids.WorkspaceID) {
	t.Helper()
	if err := db.MarkFinished(context.Background(), ws, workspacestate.Finish{At: instant, By: workspacestate.FinishByAgent, Outcome: workspacestate.OutcomeLanded}); err != nil {
		t.Errorf("MarkFinished: %v", err)
	}
}

// finishWhileSuspended makes WS finish while its transfer waits for its merge,
// as a landing past its point of no return does. It finishes once: a transfer
// offered again finds it finished already.
func finishWhileSuspended(t *testing.T, h *harness) {
	t.Helper()
	var once sync.Once
	h.merges.suspended = func(ws ids.WorkspaceID) {
		once.Do(func() { markLanded(t, h.db, ws) })
	}
}

// staleRowDB answers a finished workspace's serving row as naming this daemon
// until it is released, the row an older daemon's claim may have left. This
// build's store refuses every claim that would write one. FAIL refuses the
// release, and ONRELEASE, when set, is told of one that is made.
type staleRowDB struct {
	wsm.DB
	fail      atomic.Bool
	released  atomic.Bool
	onRelease func()
}

func (d *staleRowDB) Serving(ctx context.Context, ws ids.WorkspaceID) (*ids.InstanceID, error) {
	record, err := d.DB.Workspace(ctx, ws)
	if err != nil {
		return nil, err
	}
	if !record.Finished || d.released.Load() {
		return d.DB.Serving(ctx, ws)
	}
	self := ids.InstanceID(selfInstance)
	return &self, nil
}

func (d *staleRowDB) ReleaseServing(ctx context.Context, ws ids.WorkspaceID, instance ids.InstanceID) error {
	if d.fail.Load() {
		return errFake
	}
	if d.onRelease != nil {
		d.onRelease()
	}
	d.released.Store(true)
	return nil
}

// finishBeforeTheHold makes the workspace finish after the handover listed it
// and before its transfer holds its intake, which the store then refuses.
func finishBeforeTheHold(t *testing.T) func(*Deps) {
	t.Helper()
	return func(d *Deps) {
		var once sync.Once
		db, quiesce := d.DB, d.Quiesce
		d.Quiesce = func(ctx context.Context, ws ids.WorkspaceID) (ids.LeaseID, error) {
			once.Do(func() { markLanded(t, db, ws) })
			return quiesce(ctx, ws)
		}
	}
}

// finishMoments are the two moments a workspace the handover listed can finish
// before its transfer hands it over.
var finishMoments = []struct {
	name string
	make func(*testing.T) *harness
}{
	{name: "before its intake is held", make: func(t *testing.T) *harness { return newHarness(t, finishBeforeTheHold(t)) }},
	{name: "while its transfer waits for its merge", make: func(t *testing.T) *harness {
		h := newHarness(t)
		finishWhileSuspended(t, h)
		return h
	}},
}

// setSealErr sets what sealing a queue answers from now on.
func setSealErr(h *harness, err error) {
	h.registry.mu.Lock()
	defer h.registry.mu.Unlock()
	h.registry.sealErr = err
}

// TestAWorkspaceThatFinishesDuringItsTransferIsNotHandedOver covers a workspace
// that finishes after the handover listed it: it is never handed over, and the
// handover goes on to its exit without a failure and without waiting for an
// adoption.
func TestAWorkspaceThatFinishesDuringItsTransferIsNotHandedOver(t *testing.T) {
	sessions := []struct {
		name      string
		live      bool
		wantKills int
	}{
		{name: "its session stopped by the finish", live: false, wantKills: 0},
		{name: "its session still running, which is stood down", live: true, wantKills: 1},
	}
	for _, moment := range finishMoments {
		for _, tt := range sessions {
			t.Run(moment.name+", "+tt.name, func(t *testing.T) {
				// Arrange
				h := moment.make(t)
				ws, _ := h.linkedWorkspace(t)
				shim := h.fleet.live[ws]
				if !tt.live {
					delete(h.fleet.live, ws)
				}

				// Act: no adoption window is armed, so none is awaited.
				if err := runHandover(t, h, 0); err != nil {
					t.Fatalf("Handover: %v", err)
				}

				// Assert
				if shim.Detached() {
					t.Fatal("the finished workspace's shim was handed over")
				}
				if got := len(shim.ForceKills()); got != tt.wantKills {
					t.Fatalf("force kills = %d, want %d", got, tt.wantKills)
				}
				for _, call := range h.pusher.Calls() {
					if call.WS == ws && call.Kind == "transferred" {
						t.Fatalf("pushes = %+v, want no transfer notice for a finished workspace", h.pusher.Calls())
					}
				}
				if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
					t.Fatalf("Lease = (held %v, %v), want no hold left", held, err)
				}
				if standing := h.c.Standing(ws); standing != StandingTransferringAway {
					t.Fatalf("Standing = %v, want transferring_away: the successor answers for it", standing)
				}
				if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opTransfer,
					Message: "the workspace finished before its transfer could hand it over; nothing is handed over"}); !ok {
					t.Fatalf("records = %+v, want the ended transfer at INFO", h.log.Records())
				}
				if failed := levelRecords(h.log.Records(), dlog.LevelError); len(failed) != 0 {
					t.Fatalf("ERROR records = %+v, want none: a workspace that finished is no failure", failed)
				}
			})
		}
	}
}

// reopenWhileSuspended reopens the workspace, once, while its transfer waits for
// its merge. REOPENED, when set, runs right after.
func reopenWhileSuspended(t *testing.T, h *harness, reopened func(*harness, ids.WorkspaceID)) {
	t.Helper()
	var once sync.Once
	h.merges.suspended = func(ws ids.WorkspaceID) {
		once.Do(func() {
			if err := h.db.Reopen(context.Background(), ws, selfInstance); err != nil {
				t.Errorf("Reopen: %v", err)
			}
			if reopened != nil {
				reopened(h, ws)
			}
		})
	}
}

// reopenedInItsTransfer is a harness and its one workspace, which finishes
// before its transfer holds it and is reopened while the transfer waits for its
// merge (reopenWhileSuspended).
func reopenedInItsTransfer(t *testing.T, reopened func(*harness, ids.WorkspaceID)) (*harness, ids.WorkspaceID) {
	t.Helper()
	h := newHarness(t, finishBeforeTheHold(t))
	ws, _ := h.linkedWorkspace(t)
	reopenWhileSuspended(t, h, reopened)
	return h, ws
}

// TestAWorkspaceReopenedDuringItsTransferIsHandedOverHeld: a transfer that went
// on without a hold because the workspace was finished takes the hold before it
// hands over one that is open again.
func TestAWorkspaceReopenedDuringItsTransferIsHandedOverHeld(t *testing.T) {
	// Arrange
	h, ws := reopenedInItsTransfer(t, nil)
	shim := h.fleet.live[ws]

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitArmed(adoptionWindow)

	// Assert
	if !shim.Detached() {
		t.Fatal("the reopened workspace's shim was not handed over")
	}
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || !held {
		t.Fatalf("Lease = (held %v, %v), want its intake held for the successor", held, err)
	}
	if failed := levelRecords(records(h.log, opTransfer), dlog.LevelError); len(failed) != 0 {
		t.Fatalf("ERROR records = %+v, want none: a reopen is no failure", failed)
	}
}

// TestAWorkspaceReopenedOnTheSuccessorTakesNoHoldHere: nothing would drain a
// hold this daemon took on a workspace the successor already serves.
func TestAWorkspaceReopenedOnTheSuccessorTakesNoHoldHere(t *testing.T) {
	// Arrange
	successor := ids.InstanceID("daemon-successor")
	h, ws := reopenedInItsTransfer(t, func(h *harness, ws ids.WorkspaceID) {
		if err := h.db.ClaimServing(context.Background(), ws, successor); err != nil {
			t.Errorf("ClaimServing: %v", err)
		}
	})
	shim := h.fleet.live[ws]

	// Act: the successor owns the workspace, so no adoption window is armed.
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	awaitExit(t, h)

	// Assert
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
		t.Fatalf("Lease = (held %v, %v), want no hold on the successor's workspace", held, err)
	}
	if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner == nil || *owner != successor {
		t.Fatalf("serving owner = %v (%v), want the successor", owner, err)
	}
	if !shim.Detached() || len(shim.ForceKills()) != 0 {
		t.Fatalf("detached = %v, force kills = %d, want its shim left running for the successor", shim.Detached(), len(shim.ForceKills()))
	}
	if got := h.FactsReleased(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("facts released = %v, want the workspace's: the successor decides them", got)
	}
}

// TestAWorkspaceFinishedAgainDuringItsTransferIsNotHandedOver: it finishes,
// reopens, and finishes once more just before its hold, which is no failure.
func TestAWorkspaceFinishedAgainDuringItsTransferIsNotHandedOver(t *testing.T) {
	// Arrange: the harness's Quiesce finishes the workspace before both holds.
	h := newHarness(t, func(d *Deps) {
		db, quiesce := d.DB, d.Quiesce
		d.Quiesce = func(ctx context.Context, ws ids.WorkspaceID) (ids.LeaseID, error) {
			markLanded(t, db, ws)
			return quiesce(ctx, ws)
		}
	})
	ws, _ := h.linkedWorkspace(t)
	shim := h.fleet.live[ws]
	reopenWhileSuspended(t, h, nil)

	// Act
	if err := runHandover(t, h, 0); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if quiesced := h.Quiesced(); len(quiesced) != 2 {
		t.Fatalf("quiesced = %v, want the hold asked for twice", quiesced)
	}
	if shim.Detached() {
		t.Fatal("the finished workspace's shim was handed over")
	}
	if failed := levelRecords(records(h.log, opTransfer), dlog.LevelError); len(failed) != 0 {
		t.Fatalf("ERROR records = %+v, want none: a finish is no failure", failed)
	}
}

// servingFailingDB refuses the next Serving read once fail is set.
type servingFailingDB struct {
	wsm.DB
	fail *atomic.Bool
}

func (d servingFailingDB) Serving(ctx context.Context, ws ids.WorkspaceID) (*ids.InstanceID, error) {
	if d.fail.CompareAndSwap(true, false) {
		return nil, errFake
	}
	return d.DB.Serving(ctx, ws)
}

// TestAWorkspaceReopenedDuringItsTransferThatCannotBeHeldIsTakenBack: it is
// never handed over with its intake open, and is offered again.
func TestAWorkspaceReopenedDuringItsTransferThatCannotBeHeldIsTakenBack(t *testing.T) {
	tests := []struct {
		name string
		fail func(h *harness, serving *atomic.Bool)
		want string
	}{
		{
			name: "its hold is refused",
			fail: func(h *harness, _ *atomic.Bool) {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.quiesceErr = errFake
			},
			want: "could not quiesce the reopened workspace's intake",
		},
		{
			name: "which daemon serves it cannot be read",
			fail: func(_ *harness, serving *atomic.Bool) { serving.Store(true) },
			want: "could not read which daemon serves the reopened workspace",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			serving := &atomic.Bool{}
			h := newHarness(t, func(d *Deps) { d.DB = servingFailingDB{DB: d.DB, fail: serving} }, finishBeforeTheHold(t))
			ws, _ := h.linkedWorkspace(t)
			shim := h.fleet.live[ws]
			reopenWhileSuspended(t, h, func(h *harness, _ ids.WorkspaceID) { tt.fail(h, serving) })

			// Act
			if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
				t.Fatalf("HandOver: %v", err)
			}
			// The take-back is done once the next offer waits out its pacing delay.
			h.clock.AwaitArmed(adoptionWindow)

			// Assert
			if shim.Detached() {
				t.Fatal("a workspace whose intake was not held had its shim handed over")
			}
			if standing := h.c.Standing(ws); standing != StandingOwned {
				t.Fatalf("Standing = %v, want owned until the next offer", standing)
			}
			if !loggedError(h.log, opTransfer, tt.want) {
				t.Fatalf("records = %+v, want %q at ERROR", h.log.Records(), tt.want)
			}
		})
	}
}

// TestAFinishedWorkspacesTransferAnswersTheReplacementsItCarried: a replacement
// the transfer took with it has nothing left to replace, which is an outcome
// and never a failed bounce.
func TestAFinishedWorkspacesTransferAnswersTheReplacementsItCarried(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.linkedWorkspace(t)
	finishWhileSuspended(t, h)
	told := make(chan error, 1)
	h.registry.across[ws] = []bounce.Request{{Reason: string(ReasonBuildStale), Done: func(err error) { told <- err }}}

	// Act
	if err := runHandover(t, h, 0); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert: the exit came after the transfer, so the answer is in.
	select {
	case err := <-told:
		if !errors.Is(err, bounce.ErrUnregistered) {
			t.Fatalf("the carried replacement was told %v, want bounce.ErrUnregistered", err)
		}
	default:
		t.Fatal("the carried replacement's requester was told nothing")
	}
}

// TestAFinishedWorkspacesTransferFreesARowThatNamesThisDaemon: the successor
// would wait on it.
func TestAFinishedWorkspacesTransferFreesARowThatNamesThisDaemon(t *testing.T) {
	// Arrange
	db := &staleRowDB{}
	h := newHarness(t, func(d *Deps) { db.DB, d.DB = d.DB, db })
	h.linkedWorkspace(t)
	finishWhileSuspended(t, h)

	// Act
	if err := runHandover(t, h, 0); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if !db.released.Load() {
		t.Fatal("the finished workspace's row was not released")
	}
}

// TestAFinishedWorkspaceTakenBackIsOfferedAgainWithoutAHold: the take-back
// claims no row for it, and the store refuses the next offer a hold.
func TestAFinishedWorkspaceTakenBackIsOfferedAgainWithoutAHold(t *testing.T) {
	// Arrange: the first offer is taken back.
	h := newHarness(t)
	ws, _ := h.linkedWorkspace(t)
	finishWhileSuspended(t, h)
	setSealErr(h, errFake)
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitArmed(adoptionWindow)
	if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner != nil {
		t.Fatalf("serving owner = %v (%v) after the take-back, want none for a finished workspace", owner, err)
	}
	setSealErr(h, nil)

	// Act: the next offer.
	h.clock.Advance(adoptionWindow)
	awaitExit(t, h)

	// Assert
	if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner != nil {
		t.Fatalf("serving owner = %v (%v), want none", owner, err)
	}
	if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opTransfer,
		Message: "the workspace is finished, so its intake is not held; its transfer goes on without a hold"}); !ok {
		t.Fatalf("records = %+v, want the next offer going on without a hold at INFO", h.log.Records())
	}
}

// TestAFinishedWorkspacesShimIsStoodDownBeforeItsRowIsFreed: an older build's
// daemon claims a free row and dials the shim that holds the lock, finished or
// not, so a shim still held here then would be held by both daemons.
func TestAFinishedWorkspacesShimIsStoodDownBeforeItsRowIsFreed(t *testing.T) {
	// Arrange: the row still names this daemon, its shim live.
	var h *harness
	h = newHarness(t, func(d *Deps) {
		d.DB = &staleRowDB{DB: d.DB, onRelease: func() { h.order.record("release_serving") }}
	})
	ws, _ := h.linkedWorkspace(t)
	shim := h.fleet.live[ws]
	finishWhileSuspended(t, h)

	// Act
	if err := runHandover(t, h, 0); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if kills := len(shim.ForceKills()); kills != 1 || shim.Detached() {
		t.Fatalf("force kills = %d, detached = %v, want the shim stood down once", kills, shim.Detached())
	}
	taken := h.order.Taken()
	stoodDown, released := indexOf(taken, "force_kill"), indexOf(taken, "release_serving")
	if stoodDown < 0 || released < 0 || stoodDown > released {
		t.Fatalf("steps = %v, want the stand-down before the row's release", taken)
	}
	if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opTransfer,
		Message: "stood down the shim the finished workspace still had here"}); !ok {
		t.Fatalf("records = %+v, want the stand-down at INFO", h.log.Records())
	}
}

// TestAShimThatComesUpAfterAFinishedWorkspacesTransferIsStoodDownAtTheExit: a
// session start under way when the workspace finished ends after its transfer.
func TestAShimThatComesUpAfterAFinishedWorkspacesTransferIsStoodDownAtTheExit(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.linkedWorkspace(t)
	delete(h.fleet.live, ws)
	finishWhileSuspended(t, h)
	late := newFakeShim(4343, h.order)
	h.registry.beforeDone = func(ws ids.WorkspaceID, _ bounce.Request) {
		h.fleet.mu.Lock()
		defer h.fleet.mu.Unlock()
		h.fleet.live[ws] = late
	}

	// Act
	if err := runHandover(t, h, 0); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if kills := len(late.ForceKills()); kills != 1 {
		t.Fatalf("force kills = %d, want the late shim stood down before the exit", kills)
	}
}

// TestAFinishedWorkspacesShimThatWillNotStandDownDoesNotKeepTheRollout: the
// fleet has let go of the session by then, so nothing is left to try again here
// and the transfer ends.
func TestAFinishedWorkspacesShimThatWillNotStandDownDoesNotKeepTheRollout(t *testing.T) {
	tests := []struct {
		name string
		run  func(*testing.T, *harness)
	}{
		{name: "of a handover", run: func(t *testing.T, h *harness) {
			if err := runHandover(t, h, 0); err != nil {
				t.Fatalf("Handover: %v", err)
			}
		}},
		{name: "of a restart", run: func(t *testing.T, h *harness) {
			runRestart(t, h)
			awaitExit(t, h)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.linkedWorkspace(t)
			shim := h.fleet.live[ws]
			shim.SetForceError(errFake)
			finishWhileSuspended(t, h)

			// Act
			tt.run(t, h)

			// Assert
			if kills := len(shim.ForceKills()); kills != 1 {
				t.Fatalf("force kills = %d, want the one try", kills)
			}
			if !loggedError(h.log, opTransfer, "the finished workspace's shim would not stand down") {
				t.Fatalf("records = %+v, want the failed stand-down at ERROR", h.log.Records())
			}
		})
	}
}

// TestAFinishedWorkspacesTransferThatCannotEndIsTakenBack covers the two steps
// that must succeed for the successor to take the workspace up. Each offer that
// fails one is taken back, and the first that fails none ends the transfer: no
// fault is opened and the workspace is not surrendered.
func TestAFinishedWorkspacesTransferThatCannotEndIsTakenBack(t *testing.T) {
	type failure struct {
		set  func(h *harness, row *staleRowDB, failing bool)
		want string
	}
	seal := failure{
		set: func(h *harness, _ *staleRowDB, failing bool) {
			if failing {
				setSealErr(h, errFake)
			} else {
				setSealErr(h, nil)
			}
		},
		want: "could not seal the queue of a finished workspace",
	}
	// Only a row an older build's daemon claimed is left to release: the finish
	// freed it, and this build claims none for a finished workspace.
	row := failure{
		set:  func(_ *harness, row *staleRowDB, failing bool) { row.fail.Store(failing) },
		want: "could not release serving ownership",
	}
	tests := []struct {
		name   string
		offers []failure
	}{
		{name: "its queue will not seal", offers: []failure{seal}},
		{name: "its queue will not seal, then its serving row will not release", offers: []failure{seal, row}},
		{name: "its serving row will not release", offers: []failure{row}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &staleRowDB{}
			h := newHarness(t, func(d *Deps) { db.DB, d.DB = d.DB, db })
			ws, _ := h.linkedWorkspace(t)
			finishWhileSuspended(t, h)

			// Act: each failing offer, up to the delay before the next one.
			pacing := adoptionWindow
			for i, offer := range tt.offers {
				offer.set(h, db, true)
				if i == 0 {
					if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
						t.Fatalf("HandOver: %v", err)
					}
				} else {
					h.clock.Advance(pacing)
					pacing *= 2
				}
				h.clock.AwaitArmed(pacing)
				offer.set(h, db, false)

				// Assert: taken back.
				if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
					t.Fatalf("offer %d: Lease = (held %v, %v), want no hold left", i+1, held, err)
				}
				if standing := h.c.Standing(ws); standing != StandingOwned {
					t.Fatalf("offer %d: Standing = %v, want owned until the next offer", i+1, standing)
				}
				if !loggedError(h.log, opTransfer, offer.want) {
					t.Fatalf("offer %d: records = %+v, want %q at ERROR", i+1, h.log.Records(), offer.want)
				}
			}

			// Act: the offer that fails nothing.
			h.clock.Advance(pacing)
			awaitExit(t, h)

			// Assert
			if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner != nil {
				t.Fatalf("serving owner = %v (%v), want none", owner, err)
			}
			if standing := h.c.Standing(ws); standing != StandingTransferringAway {
				t.Fatalf("Standing = %v, want transferring_away: the successor answers for it", standing)
			}
			faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired})
			if err != nil || len(faults) != 0 {
				t.Fatalf("OpenFaults = (%+v, %v), want none", faults, err)
			}
			if loggedError(h.log, opHandover, "the successor did not adopt the workspace in every offer") {
				t.Fatalf("records = %+v, want no surrender", h.log.Records())
			}
		})
	}
}

// TestATakeBackBeforeTheDetachReattachesNothing: the landing a transfer waited
// out stopped the session, so there is nothing to dial. A dial that failed made
// the take-back unclean, and the workspace was never offered again.
func TestATakeBackBeforeTheDetachReattachesNothing(t *testing.T) {
	tests := []struct {
		name string
		fail func(*testing.T, *harness)
	}{
		{name: "its merge will not suspend", fail: func(_ *testing.T, h *harness) { h.merges.suspendErr = errFake }},
		{name: "its queue will not seal", fail: func(_ *testing.T, h *harness) { h.registry.sealErr = errFake }},
		{name: "it finished and its queue will not seal", fail: func(t *testing.T, h *harness) {
			finishWhileSuspended(t, h)
			h.registry.sealErr = errFake
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the session is gone once the suspension returns.
			h := newHarness(t)
			ws, _ := h.linkedWorkspace(t)
			tt.fail(t, h)
			finish := h.merges.suspended
			h.merges.suspended = func(ws ids.WorkspaceID) {
				if finish != nil {
					finish(ws)
				}
				h.fleet.mu.Lock()
				defer h.fleet.mu.Unlock()
				delete(h.fleet.live, ws)
			}
			h.fleet.adoptErr[ws] = errFake

			// Act
			if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
				t.Fatalf("HandOver: %v", err)
			}
			h.registry.wait()

			// Assert: the next offer waits out its pacing delay, which only a
			// clean take-back is given.
			h.clock.AwaitArmed(adoptionWindow)
			if loggedError(h.log, opTransfer, "running shim could not be re-attached") {
				t.Fatalf("records = %+v, want no dial of a session that is gone", h.log.Records())
			}
		})
	}
}

// failingDB refuses ReleaseLease while failRelease is set, and the next
// Workspace read once failRead is.
type failingDB struct {
	wsm.DB
	failRelease, failRead *atomic.Bool
}

func (d failingDB) ReleaseLease(ctx context.Context, lease ids.LeaseID) error {
	if d.failRelease.Load() {
		return errFake
	}
	return d.DB.ReleaseLease(ctx, lease)
}

func (d failingDB) Workspace(ctx context.Context, ws ids.WorkspaceID) (workspacestate.Workspace, error) {
	if d.failRead.CompareAndSwap(true, false) {
		return workspacestate.Workspace{}, errFake
	}
	return d.DB.Workspace(ctx, ws)
}

// newFailingHarness is a harness over a failingDB, with its two switches.
func newFailingHarness(t *testing.T) (h *harness, failRelease, failRead *atomic.Bool) {
	t.Helper()
	failRelease, failRead = &atomic.Bool{}, &atomic.Bool{}
	h = newHarness(t, func(d *Deps) { d.DB = failingDB{DB: d.DB, failRelease: failRelease, failRead: failRead} })
	return h, failRelease, failRead
}

// TestAFinishedWorkspacesHoldThatWillNotReleaseDoesNotKeepTheHandover: the hold
// ends with this process, so the exit is what heals it.
func TestAFinishedWorkspacesHoldThatWillNotReleaseDoesNotKeepTheHandover(t *testing.T) {
	// Arrange
	h, failRelease, _ := newFailingHarness(t)
	h.linkedWorkspace(t)
	finishWhileSuspended(t, h)
	failRelease.Store(true)

	// Act
	err := runHandover(t, h, 0)

	// Assert
	if err != nil {
		t.Fatalf("Handover: %v, want the exit to happen anyway", err)
	}
	if !loggedError(h.log, opTransfer, "could not release the transfer's hold") {
		t.Fatalf("records = %+v, want the failed release at ERROR", h.log.Records())
	}
}

// TestAHandoverThatCannotFinishReleasesAFinishedWorkspacesLeftHold: the process
// the hold was left to end with lives on.
func TestAHandoverThatCannotFinishReleasesAFinishedWorkspacesLeftHold(t *testing.T) {
	tests := []struct {
		name string
		// fail makes OTHER, the workspace that did not finish, stay here.
		fail func(h *harness, other ids.WorkspaceID)
		// expires is whether OTHER stays here because its adoption expired.
		expires bool
		want    string
	}{
		{
			name: "for a workspace whose transfer failed uncleanly",
			fail: func(h *harness, other ids.WorkspaceID) {
				h.fleet.handOverErr[other] = errFake
				h.publishErr[other] = errFake
			},
			want: "workspaces that did not transfer are still served here",
		},
		{
			name:    "for a workspace taken back uncleanly",
			fail:    func(h *harness, other ids.WorkspaceID) { setAdoptErr(h.fleet, other, errFake) },
			expires: true,
			want:    "were reclaimed and are served here again",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the hold of the workspace that finishes will not release
			// until both transfers have run.
			h, failRelease, _ := newFailingHarness(t)
			ended, _ := h.linkedWorkspace(t)
			other, _ := h.workspace(t)
			h.merges.suspended = func(ws ids.WorkspaceID) {
				if ws == ended {
					markLanded(t, h.db, ws)
				}
			}
			tt.fail(h, other)
			failRelease.Store(true)
			var ran atomic.Int32
			h.registry.beforeDone = func(ids.WorkspaceID, bounce.Request) {
				if ran.Add(1) == 2 {
					failRelease.Store(false)
				}
			}

			// Act
			if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
				t.Fatalf("HandOver: %v", err)
			}
			if tt.expires {
				h.clock.AwaitArmed(adoptionWindow)
				h.clock.Advance(adoptionWindow)
			}
			h.c.handoverDone.Wait()

			// Assert
			if !loggedError(h.log, opHandover, tt.want) {
				t.Fatalf("records = %+v, want the unfinished handover at ERROR", h.log.Records())
			}
			if !loggedError(h.log, opTransfer, "could not release the transfer's hold") {
				t.Fatalf("records = %+v, want the transfer's own failed release at ERROR", h.log.Records())
			}
			if _, held, err := h.db.Lease(context.Background(), ended); err != nil || held {
				t.Fatalf("Lease = (held %v, %v), want the left hold released", held, err)
			}
		})
	}
}

// TestATransferThatCannotReadItsWorkspaceAgainIsTakenBackAndOfferedAgain: not
// knowing whether the workspace finished, the transfer hands nothing over.
func TestATransferThatCannotReadItsWorkspaceAgainIsTakenBackAndOfferedAgain(t *testing.T) {
	// Arrange
	h, _, failRead := newFailingHarness(t)
	ws, _ := h.workspace(t)
	shim := h.fleet.live[ws]
	h.merges.suspended = func(ids.WorkspaceID) { failRead.Store(true) }

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()
	// The take-back is done once its re-offer waits out its pacing delay.
	h.clock.AwaitArmed(adoptionWindow)

	// Assert
	if shim.Detached() {
		t.Fatal("a workspace that could not be read again had its shim handed over")
	}
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
		t.Fatalf("Lease = (held %v, %v), want the transfer's hold released", held, err)
	}
	if standing := h.c.Standing(ws); standing != StandingOwned {
		t.Fatalf("Standing = %v, want owned: it is served here again", standing)
	}
	if !loggedError(h.log, opTransfer, "could not read the workspace again") {
		t.Fatalf("records = %+v, want the failed read at ERROR", h.log.Records())
	}
}

// failTransferUncleanly makes every transfer of the registered workspaces fail
// and its take-back fail too: the merge will not suspend, and the taken-back
// workspace's views will not publish.
func failTransferUncleanly(t *testing.T, h *harness) {
	t.Helper()
	workspaces, err := h.db.ListWorkspaces(context.Background())
	if err != nil {
		t.Fatalf("ListWorkspaces: %v", err)
	}
	h.merges.suspendErr = errors.New("the merge did not let go")
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ws := range workspaces {
		h.publishErr[ws.ID] = errors.New("the views could not be republished")
	}
}

// TestATakeBackWhoseMergesWillNotComeBackIsWhole: the merge queue repeats the
// take by itself, so the workspace is offered to the successor again.
func TestATakeBackWhoseMergesWillNotComeBackIsWhole(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	h.merges.suspendErr, h.merges.adoptErr = errFake, errFake

	// Act: returns once the next offer waits out its pacing delay.
	handOverWithAWholeFailure(t, h)

	// Assert
	if !loggedError(h.log, opTransfer, "the taken-back workspace's merges could not be taken back") {
		t.Fatalf("records = %+v, want the failed take at ERROR", h.log.Records())
	}
}

// setSuspendErr sets what the merge suspension answers from now on.
func setSuspendErr(h *harness, err error) {
	h.merges.mu.Lock()
	defer h.merges.mu.Unlock()
	h.merges.suspendErr = err
}

// handOverWithAWholeFailure starts a handover whose one transfer fails with
// the workspace taken back whole, and waits for the re-offer's pacing delay.
func handOverWithAWholeFailure(t *testing.T, h *harness) {
	t.Helper()
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()
	h.clock.AwaitAsked(adoptionWindow)
}

// The whole-failure tests are the 2026-10-26 incident: a waiting merge's
// rebase let go of its transfer 0.3s past the bound, the transfer failed with
// the workspace taken back whole, and the handover ended there -- the
// incumbent kept serving it while the successor kept the other 58, and a
// fresh Emacs was refused every workspace. A transfer that fails whole is
// now offered again, as an expired adoption window's is.

func TestATransferWhoseMergeWillNotSuspendIsOfferedAgain(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	setSuspendErr(h, errors.New("the merge did not let go"))

	// Act
	handOverWithAWholeFailure(t, h)

	// Assert
	if !hasRecord(h, opHandover, "info", reofferAfterFailedTransfer) {
		t.Fatalf("records = %+v, want the workspace offered again", records(h.log, opHandover))
	}
}

func TestATransferWhoseQuiesceFailsIsOfferedAgain(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.Quiesce = func(context.Context, ids.WorkspaceID) (ids.LeaseID, error) { return "", errFake }
	})
	h.workspace(t)

	// Act
	handOverWithAWholeFailure(t, h)

	// Assert
	if !hasRecord(h, opHandover, "info", reofferAfterFailedTransfer) {
		t.Fatalf("records = %+v, want the workspace offered again", records(h.log, opHandover))
	}
}

func TestATransferThatFailsWholeDoesNotEndTheHandover(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	setSuspendErr(h, errors.New("the merge did not let go"))

	// Act
	handOverWithAWholeFailure(t, h)

	// Assert
	if loggedError(h.log, opHandover, "the handover cannot finish") {
		t.Fatalf("records = %+v, want the handover still converging", h.log.Records())
	}
}

func TestATransferThatFailsWholeIsLoggedAtError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	setSuspendErr(h, errors.New("the merge did not let go"))

	// Act
	handOverWithAWholeFailure(t, h)

	// Assert
	if !loggedErrorWith(h.log, opTransfer, "it is served here whole and is offered to the successor again", "the merge did not let go") {
		t.Fatalf("records = %+v, want the failed transfer at ERROR with its cause", records(h.log, opTransfer))
	}
}

func TestATransferAtFreenessThatFailsWholeIsOfferedAgainAfterALongerWait(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)
	setSuspendErr(h, errors.New("the merge did not let go"))
	handOverWithAWholeFailure(t, h)

	// Act: the offer at freeness fails whole too.
	h.clock.Advance(adoptionWindow)
	h.registry.wait()

	// Assert
	h.clock.AwaitAsked(2 * adoptionWindow)
}

func TestATransferOfferedAgainAfterAWholeFailureLandsAndTheHandoverExits(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	setSuspendErr(h, errors.New("the merge did not let go"))
	handOverWithAWholeFailure(t, h)
	setSuspendErr(h, nil)
	reofferOnce(t, h)
	lease, held, err := h.db.Lease(context.Background(), ws)
	if err != nil || !held {
		t.Fatalf("Lease = (%v, %v), want the re-offer's hold", held, err)
	}

	// Act: the successor adopts the second offer.
	if err := h.db.ClaimServing(context.Background(), ws, "daemon-successor"); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	if err := h.db.ReleaseLease(context.Background(), lease.ID); err != nil {
		t.Fatalf("ReleaseLease: %v", err)
	}

	// Assert
	awaitExit(t, h)
}

// workspaceRecords narrows captured records to those written to one
// workspace's own sink under one message.
func workspaceRecords(log *dlog.TestSurfaces, dir, message string) []dlog.Record {
	var out []dlog.Record
	for _, rec := range records(log, opTransfer) {
		if rec.Message == message && rec.Context[dlog.KeyWorkspaceDir] == dir {
			out = append(out, rec)
		}
	}
	return out
}

const (
	handingOverMessage = "a deploy found this daemon's build older, so it is handing the workspace to its successor; both daemons write for the workspace until the transfer lands"
	handedOverMessage  = "the workspace is the successor's now; any later record from this daemon about it is the predecessor winding down, not the workspace's status"
)

func TestATransferTellsTheWorkspacesOwnLogWhyItIsHandedOver(t *testing.T) {
	// Arrange
	h := newHarness(t)
	_, dir := h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert: on the workspace's sink, naming the successor by address and pid.
	got := workspaceRecords(h.log, dir, handingOverMessage)
	if len(got) != 1 {
		t.Fatalf("hand-over records on %s = %+v, want exactly one", dir, got)
	}
	if got[0].Context["successor"] != "127.0.0.1:7788" || got[0].Context["successor_pid"] != fakeSuccessorPID {
		t.Fatalf("context = %+v, want the successor's address and pid", got[0].Context)
	}
}

func TestATransferTellsTheWorkspacesOwnLogWhenTheSuccessorOwnsIt(t *testing.T) {
	// Arrange
	h := newHarness(t)
	_, dir := h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	if got := workspaceRecords(h.log, dir, handedOverMessage); len(got) != 1 {
		t.Fatalf("handed-over records on %s = %+v, want exactly one", dir, got)
	}
}

func TestAFailedTransferNeverTellsTheWorkspacesLogTheSuccessorOwnsIt(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, dir := h.workspace(t)
	h.fleet.handOverErr[ws] = errors.New("the watches would not close")

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.registry.wait()

	// Assert: the hand-over began, but the workspace stayed here.
	if got := workspaceRecords(h.log, dir, handingOverMessage); len(got) != 1 {
		t.Fatalf("hand-over records = %+v, want the attempt recorded", got)
	}
	if got := workspaceRecords(h.log, dir, handedOverMessage); len(got) != 0 {
		t.Fatalf("handed-over records = %+v, want none for a transfer that failed", got)
	}
}

func TestARestartWritesNoHandOverRecordToTheWorkspacesLog(t *testing.T) {
	// Arrange: a restart has no successor to hand the workspace to.
	h := newHarness(t)
	_, dir := h.workspace(t)

	// Act
	runRestart(t, h)

	// Assert
	if got := workspaceRecords(h.log, dir, handingOverMessage); len(got) != 0 {
		t.Fatalf("hand-over records = %+v, want none for a restart", got)
	}
}

func TestRendezvousClosed(t *testing.T) {
	closed := make(chan struct{})
	close(closed)
	tests := []struct {
		name string
		done <-chan struct{}
		want bool
	}{
		{name: "a closed rendezvous", done: closed, want: true},
		{name: "an open rendezvous", done: make(chan struct{}), want: false},
		{name: "no rendezvous", done: nil, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := rendezvousClosed(tc.done)

			// Assert
			if got != tc.want {
				t.Fatalf("rendezvousClosed = %v, want %v", got, tc.want)
			}
		})
	}
}

// manifestSessionsDB counts the manifest's session reads and can fail the bulk
// one.
type manifestSessionsDB struct {
	wsm.DB
	single, bulk *int
	err          error
}

func (d manifestSessionsDB) Session(ctx context.Context, ws ids.WorkspaceID) (sessionstate.Session, bool, error) {
	*d.single++
	return d.DB.Session(ctx, ws)
}

func (d manifestSessionsDB) Sessions(ctx context.Context) ([]sessionstate.Session, error) {
	*d.bulk++
	if d.err != nil {
		return nil, d.err
	}
	return d.DB.Sessions(ctx)
}

// TestTheManifestReadsEverySessionAtOnce pins the manifest onto the shared
// bulk index: it is written at the handover's busiest instant, when a read per
// workspace queued each behind every other reader.
func TestTheManifestReadsEverySessionAtOnce(t *testing.T) {
	// Arrange
	var single, bulk int
	h := newHarness(t)
	h.c.deps.DB = manifestSessionsDB{DB: h.c.deps.DB, single: &single, bulk: &bulk}
	var workspaces []workspacestate.Workspace
	for range 3 {
		ws, dir := h.workspace(t)
		workspaces = append(workspaces, workspacestate.Workspace{ID: ws, Dir: dir})
	}

	// Act
	m := h.c.manifest(context.Background(), "127.0.0.1:1", workspaces, map[ids.WorkspaceID]Participants{})

	// Assert
	if bulk != 1 || single != 0 {
		t.Fatalf("session reads: bulk = %d, single = %d; want one bulk read and no single reads", bulk, single)
	}
	for _, entry := range m.Sessions {
		if entry.Intent != IntentPreserve {
			t.Fatalf("manifest sessions = %+v, want every live shim preserved", m.Sessions)
		}
	}
}

// TestAManifestWhoseSessionReadFailsRecordsItOnce covers the read's failure:
// recorded at ERROR once for the whole manifest, and no entry claims a
// session the daemon could not read.
func TestAManifestWhoseSessionReadFailsRecordsItOnce(t *testing.T) {
	// Arrange
	var single, bulk int
	h := newHarness(t)
	h.c.deps.DB = manifestSessionsDB{DB: h.c.deps.DB, single: &single, bulk: &bulk, err: errFake}
	var workspaces []workspacestate.Workspace
	for range 2 {
		ws, dir := h.workspace(t)
		workspaces = append(workspaces, workspacestate.Workspace{ID: ws, Dir: dir})
	}

	// Act
	m := h.c.manifest(context.Background(), "127.0.0.1:1", workspaces, map[ids.WorkspaceID]Participants{})

	// Assert
	if len(m.Sessions) != len(workspaces) {
		t.Fatalf("manifest sessions = %d, want an entry per workspace (each arms the rendezvous)", len(m.Sessions))
	}
	// The live shims are the fleet's to say, so each is still preserved; the
	// unread session lends no entry its vendor session.
	for _, entry := range m.Sessions {
		if entry.Intent != IntentPreserve || entry.VendorSessionID != "" {
			t.Fatalf("manifest sessions = %+v, want each live shim preserved and no entry claiming an unread session", m.Sessions)
		}
	}
	var failures int
	for _, rec := range h.log.Records() {
		if rec.Level == "error" && rec.Operation == opManifest && rec.Message == "could not read the sessions for the intent manifest" {
			failures++
			if rec.Context["workspaces"] != len(workspaces) {
				t.Fatalf("failure context = %+v, want the workspace count", rec.Context)
			}
		}
	}
	if failures != 1 {
		t.Fatalf("manifest read failures recorded = %d, want exactly one; records = %+v", failures, h.log.Records())
	}
}

// THE TAKE-BACK CYCLE IS BOUNDED. On 2026-10-30 one workspace was taken back
// and offered again six times, and neither daemon could finish. After
// maxReoffers offers the incumbent surrenders it session-less, records the
// end of the cycle as the workspace's fault, and exits.
func TestATakeBackCycleEndsInASurrenderAfterItsLastOffer(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	expireAdoption(t, h)

	// Act: every offer's window expires in turn.
	expireEveryReoffer(t, h)

	// Assert
	awaitExit(t, h)
	faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired})
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	surrendered := false
	for _, f := range faults {
		if f.Evidence["disposition"] == "surrendered_sessionless" && f.Evidence["offers"] == fmt.Sprint(maxReoffers) {
			surrendered = true
		}
	}
	if !surrendered {
		t.Fatalf("faults = %+v, want the cycle's end recorded with its offers", faults)
	}
	if !loggedError(h.log, opHandover, "the successor did not adopt the workspace in every offer; standing its session down and handing it over without one") {
		t.Fatalf("records = %+v, want the surrender stated at ERROR", h.log.Records())
	}
	owner, err := h.db.Serving(context.Background(), ws)
	if err != nil || owner != nil {
		t.Fatalf("Serving = (%v, %v), want the row released for the successor", owner, err)
	}
}

// TestASurrenderStopsTheMergeFirst: a merge drives the session a surrender
// stands down, and the successor resumes the merge as it adopts the workspace.
func TestASurrenderStopsTheMergeFirst(t *testing.T) {
	const wouldNotLetGo = "the merge of the workspace to surrender would not let go; the workspace stays served here"
	const notReadAgain = "the workspace to surrender could not be read again once its merge had let go; it stays served here"
	const rowKept = "the surrendered workspace's serving row could not be released; it stays served here"
	const nothingToHandOver = "the workspace finished before it was surrendered; the successor takes its finished record up"
	tests := []struct {
		name string
		// arrange sets up what the suspension or a later step meets.
		arrange func(t *testing.T, h *harness, fail *atomic.Bool)
		// wrap, when set, is the store a step fails in once fail is set.
		wrap func(wsm.DB, *atomic.Bool) wsm.DB
		// kept is whether the workspace stays this daemon's, its merges taken
		// back; stoodDown whether its session was; fault whether its adoption
		// is recorded as failed.
		kept, stoodDown, fault bool
		level, message         string
	}{
		{name: "it is handed over without a session", stoodDown: true, fault: true, level: dlog.LevelError,
			message: "the successor did not adopt the workspace in every offer; standing its session down and handing it over without one"},
		{name: "its merge would not let go", kept: true, level: dlog.LevelError, message: wouldNotLetGo,
			arrange: func(_ *testing.T, h *harness, _ *atomic.Bool) { h.merges.suspendErr = errFake }},
		{name: "it cannot be read again", kept: true, level: dlog.LevelError, message: notReadAgain,
			wrap: func(db wsm.DB, fail *atomic.Bool) wsm.DB {
				return failingDB{DB: db, failRelease: &atomic.Bool{}, failRead: fail}
			},
			arrange: func(_ *testing.T, h *harness, fail *atomic.Bool) {
				h.merges.suspended = func(ids.WorkspaceID) { fail.Store(true) }
			}},
		{name: "its row cannot be released", kept: true, stoodDown: true, fault: true, level: dlog.LevelError, message: rowKept,
			wrap:    func(db wsm.DB, fail *atomic.Bool) wsm.DB { return releaseFailingDB{DB: db, fail: fail} },
			arrange: func(_ *testing.T, _ *harness, fail *atomic.Bool) { fail.Store(true) }},
		{name: "the landing waited out finished it", stoodDown: true, level: dlog.LevelInfo, message: nothingToHandOver,
			arrange: func(t *testing.T, h *harness, _ *atomic.Bool) {
				h.merges.suspended = func(ws ids.WorkspaceID) { finishAsALandingDoes(t, h, ws) }
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fail := &atomic.Bool{}
			h := newHarness(t, func(d *Deps) {
				if tt.wrap != nil {
					d.DB = tt.wrap(d.DB, fail)
				}
			})
			ws, dir := h.linkedWorkspace(t)
			if tt.arrange != nil {
				tt.arrange(t, h, fail)
			}
			suspended := h.merges.suspended
			h.merges.suspended = func(ws ids.WorkspaceID) {
				if _, stoodDown := h.fleet.InertAdoptionsAndStandDowns(); len(stoodDown) != 0 {
					t.Errorf("stood down %v before the merge let go", stoodDown)
				}
				if suspended != nil {
					suspended(ws)
				}
			}

			// Act
			kept := h.c.surrender(context.Background(), workspacestate.Workspace{ID: ws, Dir: dir}, &handoverPlan{successor: "127.0.0.1:7788"}, maxReoffers, dlog.Context{dlog.KeyWorkspaceID: string(ws)})

			// Assert
			if kept != tt.kept {
				t.Fatalf("surrender = %v, want kept %v", kept, tt.kept)
			}
			want := []string{"suspend " + string(ws)}
			if tt.kept {
				want = append(want, "adopt "+string(ws))
			}
			if got := h.merges.called(); !slices.Equal(got, want) {
				t.Fatalf("the merges were told %v, want %v", got, want)
			}
			if _, stoodDown := h.fleet.InertAdoptionsAndStandDowns(); (len(stoodDown) == 1) != tt.stoodDown {
				t.Fatalf("stood down %v, want stood down %v", stoodDown, tt.stoodDown)
			}
			faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired})
			if err != nil || (len(faults) == 1) != tt.fault {
				t.Fatalf("OpenFaults = (%+v, %v), want one %v", faults, err, tt.fault)
			}
			if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: tt.level, Operation: opHandover, Message: tt.message}); !ok {
				t.Fatalf("records = %+v, want %s %q", h.log.Records(), tt.level, tt.message)
			}
		})
	}
}

func TestASurrenderKeptWithoutItsMergesSaysSo(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, dir := h.linkedWorkspace(t)
	h.merges.suspendErr, h.merges.adoptErr = errFake, errFake

	// Act
	kept := h.c.surrender(context.Background(), workspacestate.Workspace{ID: ws, Dir: dir}, &handoverPlan{successor: "127.0.0.1:7788"}, maxReoffers, dlog.Context{dlog.KeyWorkspaceID: string(ws)})

	// Assert
	if !kept || !loggedError(h.log, opTransfer, "the taken-back workspace's merges could not be taken back") {
		t.Fatalf("surrender = %v, records %+v; want the workspace kept and its merges' failure recorded", kept, h.log.Records())
	}
}

// openAdoptionFault is the one writer of the workspace's adoption fault, for
// an expired window and for a surrendered take-back cycle alike.
func TestOpenAdoptionFaultRecordsTheWorkspacesFault(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	h.c.openAdoptionFault(context.Background(), ws, opHandover, "the detail", map[string]string{"k": "v"}, dlog.Context{})

	// Assert
	faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired})
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if len(faults) != 1 || faults[0].Detail != "the detail" || faults[0].Evidence["k"] != "v" {
		t.Fatalf("faults = %+v, want the one fault with its detail and evidence", faults)
	}
}

func TestOpenAdoptionFaultThatCannotBeWrittenSaysSoAtError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if err := h.db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Act
	h.c.openAdoptionFault(context.Background(), ws, opHandover, "the detail", nil, dlog.Context{dlog.KeyWorkspaceID: string(ws)})

	// Assert
	if !loggedError(h.log, opHandover, "could not record the workspace's failed adoption") {
		t.Fatalf("records = %+v, want the failed write stated at ERROR", h.log.Records())
	}
}

// A WORKSPACE TAKEN BACK WHOLE IS OFFERED AGAIN AT THE HANDOVER'S OWN GATE.
// Offered at freeness it waited for every lease, and a merge held by a
// hard-stopped queue never let go (2026-11-10: a handover held open for over
// an hour by one such workspace).
func TestATakenBackWorkspaceIsOfferedAgainAtDispatchQuiet(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	expireAdoption(t, h)

	// Act
	reofferOnce(t, h)

	// Assert
	h.registry.mu.Lock()
	defer h.registry.mu.Unlock()
	var offers []bounce.Gate
	for _, call := range h.registry.requests {
		if call.WS == ws && call.Req.Reason == string(ReasonHandoverTransfer) {
			offers = append(offers, call.Req.WaitFor)
		}
	}
	if len(offers) != 2 || offers[1] != bounce.GateDispatchQuiet {
		t.Fatalf("offers = %v, want the first transfer and its re-offer, both at dispatch quiet", offers)
	}
}

// ---- the rollout order and the page loads (owner ruling, 2026-11-13) -------

// notVisible persists WS as not visible, as the roster does for a row a fold
// keeps out of sight.
func notVisible(t *testing.T, h *harness, ws ids.WorkspaceID) {
	persistVisibility(t, h, ws, visibilitystate.NotVisible)
}

func TestFoldedRows(t *testing.T) {
	tests := []struct {
		name       string
		visibility visibilitystate.Visibility
		want       bool
	}{
		{name: "a workspace persisted not visible is folded", visibility: visibilitystate.NotVisible, want: true},
		{name: "a workspace persisted visible is unfolded", visibility: visibilitystate.UnselectedVisible, want: false},
		{name: "the persisted selection is unfolded", visibility: visibilitystate.Selected, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.workspace(t)
			persistVisibility(t, h, ws, tc.visibility)
			record, err := h.db.Workspace(context.Background(), ws)
			if err != nil {
				t.Fatalf("Workspace: %v", err)
			}

			// Act
			got := foldedRows([]workspacestate.Workspace{record})

			// Assert
			if got[ws] != tc.want {
				t.Fatalf("foldedRows = %v, want folded %v", got, tc.want)
			}
		})
	}
}

func TestUnfoldedFirst(t *testing.T) {
	a, b, c, d := workspacestate.Workspace{ID: "a"}, workspacestate.Workspace{ID: "b"}, workspacestate.Workspace{ID: "c"}, workspacestate.Workspace{ID: "d"}
	tests := []struct {
		name   string
		folded map[ids.WorkspaceID]bool
		want   []ids.WorkspaceID
	}{
		{name: "nothing folded keeps the order", folded: nil, want: []ids.WorkspaceID{"a", "b", "c", "d"}},
		{name: "the folded follow every unfolded, each group in order", folded: map[ids.WorkspaceID]bool{"a": true, "c": true}, want: []ids.WorkspaceID{"b", "d", "a", "c"}},
		{name: "everything folded keeps the order", folded: map[ids.WorkspaceID]bool{"a": true, "b": true, "c": true, "d": true}, want: []ids.WorkspaceID{"a", "b", "c", "d"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := unfoldedFirst([]workspacestate.Workspace{a, b, c, d}, tc.folded)

			// Assert
			var names []ids.WorkspaceID
			for _, ws := range got {
				names = append(names, ws.ID)
			}
			if !slices.Equal(names, tc.want) {
				t.Fatalf("order = %v, want %v", names, tc.want)
			}
		})
	}
}

func TestAFoldedWorkspaceIsTransferredOnlyOnceEveryUnfoldedTransferHasRun(t *testing.T) {
	// Arrange: the folded workspace is registered FIRST, so only the fold
	// puts it second.
	h := newHarness(t)
	folded, _ := h.workspace(t)
	unfolded, _ := h.workspace(t)
	notVisible(t, h, folded)
	var foldedAskedAtUnfoldedSeal []bool
	h.registry.onSeal = func(ws ids.WorkspaceID) {
		if ws != unfolded {
			return
		}
		asked := false
		for _, call := range h.registry.requests {
			asked = asked || call.WS == folded
		}
		foldedAskedAtUnfoldedSeal = append(foldedAskedAtUnfoldedSeal, asked)
	}

	// Act
	handOverUntilWindow(t, h)
	h.registry.awaitRequest(t, func(c registryCall) bool { return c.WS == folded })

	// Assert
	h.registry.mu.Lock()
	defer h.registry.mu.Unlock()
	if len(foldedAskedAtUnfoldedSeal) != 1 || foldedAskedAtUnfoldedSeal[0] {
		t.Fatalf("folded asked at the unfolded transfer's seal = %v, want asked only after it", foldedAskedAtUnfoldedSeal)
	}
}

func TestAFoldedTransferDoesNotWaitOnAnUnfoldedOneRegisteredBehindItsWork(t *testing.T) {
	// Arrange: every request is registered unrun, as one behind its work is.
	h := newHarness(t)
	folded, _ := h.workspace(t)
	unfolded, _ := h.workspace(t)
	notVisible(t, h, folded)
	h.registry.park = true

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	call := h.registry.awaitRequest(t, func(c registryCall) bool { return c.WS == folded })

	// Assert
	if call.WS != folded || !h.registry.Pending(unfolded) {
		t.Fatalf("requests %+v, want the folded transfer asked while the unfolded one waits", h.registry.Requests())
	}
}

// yieldsInto wires the boot claim's yield to count on YIELDED, failing with
// ERR when set.
func yieldsInto(yielded chan<- struct{}, err error) func(d *Deps) {
	return func(d *Deps) {
		d.YieldBootClaim = func() error {
			yielded <- struct{}{}
			return err
		}
	}
}

func TestAHandoverYieldsTheBootClaimOnceItsTransferPassIsOver(t *testing.T) {
	// Arrange: one workspace, whose adoption window the yield never waits on.
	yielded := make(chan struct{}, 1)
	h := newHarness(t, yieldsInto(yielded, nil))
	h.workspace(t)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	<-yielded

	// Assert: the yield comes before this daemon's exit, and is said.
	select {
	case <-h.exits:
		t.Fatal("the daemon exited before it yielded; the yield must not wait for the handover's end")
	default:
	}
	awaitRecord(t, h, opHandover, "the transfer pass is over: the successor takes over now, and this daemon serves what is still busy here until each workspace is free to move")
}

func TestAHandoverDrainsItsMergesBeforeItYieldsTheBootClaim(t *testing.T) {
	// Arrange: the yield records itself on the shared order, so the drain's
	// place relative to it is read from one sequence.
	yielded := make(chan struct{}, 1)
	var h *harness
	h = newHarness(t, func(d *Deps) {
		d.YieldBootClaim = func() error {
			h.order.record("yield")
			yielded <- struct{}{}
			return nil
		}
	})
	h.workspace(t)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	<-yielded

	// Assert
	taken := h.order.Taken()
	drain, yield := indexOf(taken, "drain_merges"), indexOf(taken, "yield")
	if drain < 0 || drain > yield {
		t.Fatalf("steps = %v, want the merges drained before the boot claim is yielded", taken)
	}
}

func TestAHandoverWhoseYieldFailsSaysSo(t *testing.T) {
	// Arrange
	yielded := make(chan struct{}, 1)
	h := newHarness(t, yieldsInto(yielded, errors.New("the boot lock could not be released")))
	ws, _ := h.workspace(t)
	h.freeness.SetFree(ws, false)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	<-yielded

	// Assert
	awaitRecord(t, h, opHandover, "the transfer pass is over but the boot claim could not be yielded; the successor takes over at this daemon's exit")
}

// yieldOnce runs the end of a transfer pass: the yield of the boot claim to
// the successor, and what follows it.
func yieldOnce(h *harness) {
	h.c.mu.Lock()
	h.c.handover = &handoverSlot{}
	h.c.unlock()
	h.c.yieldToSuccessor(context.Background(), dlog.Context{})
}

func TestTheYieldEndsThePageStreamsOnceTheSuccessorAccepts(t *testing.T) {
	// Arrange
	var h *harness
	h = newHarness(t, func(d *Deps) {
		d.YieldBootClaim = func() error {
			h.order.record("yield")
			return nil
		}
	})

	// Act
	yieldOnce(h)

	// Assert
	taken := h.order.Taken()
	yield, ended := indexOf(taken, "yield"), indexOf(taken, "end_page_streams")
	if yield < 0 || ended < yield {
		t.Fatalf("steps = %v, want the page streams ended after the boot claim is yielded", taken)
	}
}

func TestAYieldThatFailsEndsNoPageStream(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.YieldBootClaim = func() error { return errors.New("the boot lock could not be released") }
	})

	// Act
	yieldOnce(h)

	// Assert: the pages stay where the daemon still accepts, and end with its exit.
	if taken := h.order.Taken(); indexOf(taken, "end_page_streams") >= 0 {
		t.Fatalf("steps = %v, want no page stream ended after a failed yield", taken)
	}
}

func TestTheEditorIsToldToDialTheSuccessorOnceItAccepts(t *testing.T) {
	// Arrange
	var h *harness
	h = newHarness(t, func(d *Deps) {
		d.YieldBootClaim = func() error {
			h.order.record("yield")
			return nil
		}
	})

	// Act
	yieldOnce(h)

	// Assert
	taken := h.order.Taken()
	yield, moved := indexOf(taken, "yield"), indexOf(taken, "move_editors")
	if yield < 0 || moved < yield {
		t.Fatalf("steps = %v, want the editor told after the boot claim is yielded", taken)
	}
}

func TestAYieldThatFailsMovesNoEditor(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.YieldBootClaim = func() error { return errors.New("the boot lock could not be released") }
	})

	// Act
	yieldOnce(h)

	// Assert: this daemon still accepts, so Emacs's stream belongs here.
	if taken := h.order.Taken(); indexOf(taken, "move_editors") >= 0 {
		t.Fatalf("steps = %v, want no editor moved after a failed yield", taken)
	}
}

// orderedAnnouncer records the announcement on the harness's shared order.
type orderedAnnouncer struct{ h **harness }

func (a orderedAnnouncer) ShutdownAnnounced(*zettelv1.DaemonShutdownAnnounced) {
	(*a.h).order.record("announce")
}

func TestTheSuccessorKnowsTheEditorBeforeTheHandoverIsAnnounced(t *testing.T) {
	// Arrange
	var h *harness
	h = newHarness(t, func(d *Deps) { d.Announcer = orderedAnnouncer{&h} })
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert
	taken := h.order.Taken()
	relayed, announced := indexOf(taken, "relay_editors"), indexOf(taken, "announce")
	if relayed < 0 || announced < relayed {
		t.Fatalf("steps = %v, want the editor relayed to the successor before the announcement", taken)
	}
}

func TestARestartNeverYieldsTheBootClaim(t *testing.T) {
	// Arrange
	yielded := make(chan struct{}, 1)
	h := newHarness(t, yieldsInto(yielded, nil))
	h.workspace(t)

	// Act
	runRestart(t, h)

	// Assert
	select {
	case <-yielded:
		t.Fatal("a restart yielded the boot claim; its replacement takes it at the exit")
	default:
	}
}

// announced records each move announced to a newer daemon.
type announced struct {
	mu    sync.Mutex
	moves []string
	err   error
}

// newestIs wires daemon.addr to name NEWEST, and the announcements into A.
func newestIs(newest string, a *announced) func(d *Deps) {
	return func(d *Deps) {
		d.NewestDaemon = func() (string, error) { return newest, nil }
		d.AnnounceHanded = func(ctx context.Context, address string, ws workspacestate.Workspace, outgoing ids.InstanceID, expected Participants) error {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.moves = append(a.moves, fmt.Sprintf("%s->%s by %s", ws.ID, address, outgoing))
			return a.err
		}
	}
}

func TestAMoveGoesToTheNewestDaemon(t *testing.T) {
	tests := []struct {
		name         string
		newest       string
		wantAnnounce bool
		wantTo       string
	}{
		{name: "a newer daemon took over since the handover began", newest: "127.0.0.1:9999", wantAnnounce: true, wantTo: "127.0.0.1:9999"},
		{name: "the advertisement still names this daemon", newest: "127.0.0.1:7777"},
		{name: "the advertisement names no daemon", newest: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			a := &announced{}
			h := newHarness(t, newestIs(tt.newest, a))
			ws, _ := h.workspace(t)

			// Act
			handOverUntilWindow(t, h)

			// Assert: the move is told to the newest only when it is newer.
			a.mu.Lock()
			moves := slices.Clone(a.moves)
			a.mu.Unlock()
			if tt.wantAnnounce != (len(moves) == 1) {
				t.Fatalf("announcements = %v, want one %v", moves, tt.wantAnnounce)
			}
			want := tt.wantTo
			if want == "" {
				want = h.spawner.address
			}
			var to string
			for _, c := range h.pusher.Calls() {
				if c.WS == ws && c.Kind == "transferred" {
					to = c.Address
				}
			}
			if to != want {
				t.Fatalf("transferred to %q, want %q", to, want)
			}
		})
	}
}

func TestAMoveTheNewestDaemonCannotBeToldOfStaysServedHere(t *testing.T) {
	// Arrange
	a := &announced{err: ErrNotNewest}
	h := newHarness(t, newestIs("127.0.0.1:9999", a))
	ws, _ := h.workspace(t)

	// Act
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}

	// Assert: nothing of the workspace moved, and the failure is said.
	awaitRecord(t, h, opTransfer, "the newest daemon could not be told of the move; the workspace stays served here and is offered again")
	for _, c := range h.pusher.Calls() {
		if c.WS == ws && c.Kind == "transferred" {
			t.Fatalf("pushes = %+v, want no transfer announced", h.pusher.Calls())
		}
	}
}

func TestAcceptHandedArmsTheRendezvousForTheMove(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	err := h.c.AcceptHanded(context.Background(), ws, "elder", Participants{Host: true})

	// Assert: the workspace is the elder's until it is adopted here.
	if err != nil {
		t.Fatalf("AcceptHanded = %v", err)
	}
	h.c.mu.Lock()
	e, armed := h.c.rendezvous[ws]
	h.c.unlock()
	if !armed || e.outgoing != "elder" || !e.expected.Host || e.expected.Web {
		t.Fatalf("rendezvous = %+v (armed %v), want it armed from elder expecting the host", e, armed)
	}
	if h.c.ServesWorkspace(ws) || h.c.Standing(ws) != StandingNotYetAdopted {
		t.Fatalf("serves %v, standing %v; want the workspace not yet adopted", h.c.ServesWorkspace(ws), h.c.Standing(ws))
	}
}

func TestAcceptHandedRefusesWhileThisDaemonHandsOverItself(t *testing.T) {
	// Arrange: this daemon hands over to a newer one.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.freeness.SetFree(ws, false)
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}

	// Act
	err := h.c.AcceptHanded(context.Background(), ws, "elder", Participants{})

	// Assert
	if !errors.Is(err, ErrNotNewest) {
		t.Fatalf("AcceptHanded = %v, want ErrNotNewest", err)
	}
}

func TestAHandoverWithASharedAddressTellsClientsOnlyTheSharedAddress(t *testing.T) {
	// Arrange: the daemons share one address through their socket holder.
	h := newHarness(t)
	h.sharedAddress = "127.0.0.1:41000"
	h.workspace(t)

	// Act
	if err := runHandover(t, h, 1); err != nil {
		t.Fatalf("Handover: %v", err)
	}

	// Assert: the announcement and every transfer push name the shared
	// address, and the forwarding target is still the successor's own.
	sent := h.announcer.Sent()
	if len(sent) != 1 || sent[0].GetAddress() != "127.0.0.1:41000" {
		t.Fatalf("announcements = %v, want the shared address", sent)
	}
	pushed := 0
	for _, call := range h.pusher.Calls() {
		if call.Kind != "transferred" {
			continue
		}
		pushed++
		if call.Address != "127.0.0.1:41000" {
			t.Fatalf("a transfer push named %q, want the shared address", call.Address)
		}
	}
	if pushed == 0 {
		t.Fatal("no transfer was pushed")
	}
	if got := h.c.SuccessorAddress(); got != "127.0.0.1:7788" {
		t.Fatalf("the forwarding target = %q, want the successor's own address", got)
	}
}

func TestNewRefusesWithoutTheSharedAddress(t *testing.T) {
	// Arrange
	h := newHarness(t)
	deps := h.c.deps
	deps.SharedAddress = nil

	// Act
	_, err := New(deps)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "shared address") {
		t.Fatalf("New = %v, want the missing shared address refused", err)
	}
}

// TestTheManifestNamesTheViewedWorkspaceAndTheWorkInFlight pins the two facts
// the successor orders its adoptions by: they are written for each session
// from the handover's own reading, never left for the successor to guess.
func TestTheManifestNamesTheViewedWorkspaceAndTheWorkInFlight(t *testing.T) {
	// Arrange: one viewed and idle, one busy, one idle.
	h := newHarness(t)
	viewed, viewedDir := h.workspace(t)
	busy, busyDir := h.workspace(t)
	idle, idleDir := h.workspace(t)
	h.freeness.SetFree(viewed, true)
	h.freeness.SetFree(busy, false)
	h.freeness.SetFree(idle, true)
	workspaces := []workspacestate.Workspace{
		{ID: viewed, Dir: viewedDir, Current: true}, {ID: busy, Dir: busyDir}, {ID: idle, Dir: idleDir},
	}

	// Act
	m := h.c.manifest(context.Background(), "127.0.0.1:1", workspaces, map[ids.WorkspaceID]Participants{})

	// Assert
	want := map[ids.WorkspaceID][2]bool{viewed: {true, false}, busy: {false, true}, idle: {false, false}}
	for _, session := range m.Sessions {
		if got := [2]bool{session.Viewed, session.WorkInFlight}; got != want[session.Workspace] {
			t.Fatalf("session %s (viewed, in flight) = %v, want %v", session.Workspace, got, want[session.Workspace])
		}
	}
}

func TestTheHandoverMovesTheViewedWorkspaceFirstThenTheWorkInFlight(t *testing.T) {
	// Arrange: listed idle, busy, viewed.
	h := newHarness(t)
	idle, busy, viewed := ids.WorkspaceID("idle"), ids.WorkspaceID("busy"), ids.WorkspaceID("viewed")
	h.freeness.SetFree(idle, true)
	h.freeness.SetFree(viewed, true)
	listed := []workspacestate.Workspace{{ID: idle}, {ID: busy}, {ID: viewed, Current: true}}

	// Act
	ordered := h.c.adoptionOrdered(listed)

	// Assert
	var got []ids.WorkspaceID
	for _, ws := range ordered {
		got = append(got, ws.ID)
	}
	if want := []ids.WorkspaceID{viewed, busy, idle}; !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if listed[0].ID != idle {
		t.Fatalf("the listed slice was reordered in place: %v", listed)
	}
}

// TestAWorkspaceThatFinishesAfterItWasHandedOver covers the two ways the
// incumbent's window ends for one: nobody serves a finished workspace, so its
// row never names the successor.
func TestAWorkspaceThatFinishesAfterItWasHandedOver(t *testing.T) {
	tests := []struct {
		name string
		// act is what happens once it finished; the handover then exits.
		act func(*testing.T, *harness, ids.WorkspaceID)
	}{
		{name: "the successor takes it up and retires its carry", act: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
			lease, held, err := h.db.Lease(context.Background(), ws)
			if err != nil || !held {
				t.Fatalf("Lease = (held %v, %v), want the handed hold", held, err)
			}
			if err := h.db.ReleaseLease(context.Background(), lease.ID); err != nil {
				t.Fatalf("ReleaseLease: %v", err)
			}
			if err := h.c.removeCarry(ws); err != nil {
				t.Fatalf("removeCarry: %v", err)
			}
		}},
		{name: "nobody takes it up, so its next offer ends it here", act: func(t *testing.T, h *harness, _ ids.WorkspaceID) {
			h.clock.Advance(adoptionWindow)
			h.registry.wait()
			// The next offer waits out its pacing delay.
			h.clock.AwaitAsked(adoptionWindow)
			h.clock.Advance(adoptionWindow)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.linkedWorkspace(t)
			handOverUntilWindow(t, h)
			finishAsALandingDoes(t, h, ws)

			// Act
			tt.act(t, h, ws)
			awaitExit(t, h)

			// Assert
			if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner != nil {
				t.Fatalf("serving = %v (%v), want nobody serving a finished workspace", owner, err)
			}
			if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
				t.Fatalf("Lease = (held %v, %v), want the transfer's hold ended", held, err)
			}
			if exists(t, h.c.carryPath(ws)) {
				t.Fatal("the carry is still on disk, want it retired")
			}
			if got := h.fleet.Adoptions(); len(got) != 0 {
				t.Fatalf("adoptions = %v, want no dial of a finished workspace's shim", got)
			}
			// NOTHING OF IT FAILED: nobody was to serve it.
			if faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired}); err != nil || len(faults) != 0 {
				t.Fatalf("OpenFaults = (%+v, %v), want none", faults, err)
			}
			if errs := levelRecords(records(h.log, opAdoption), "error"); len(errs) != 0 {
				t.Fatalf("records = %+v, want no ERROR", errs)
			}
		})
	}
}

// TestATakeBackBeforeTheReleaseRetiresTheCarryNobodyReads: the successor serves
// the workspace because it was reopened there, so nothing would ever retire it.
func TestATakeBackBeforeTheReleaseRetiresTheCarryNobodyReads(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	move, err := h.c.seal(context.Background(), ws, "", dlog.Context{})
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if err := h.db.ClaimServing(context.Background(), ws, "daemon-successor"); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}

	// Act
	err = h.c.takeBack(context.Background(), ws, "", false, move, dlog.Context{})

	// Assert
	if err != nil || exists(t, h.c.carryPath(ws)) {
		t.Fatalf("takeBack = %v, carry on disk %v; want the unread carry retired", err, exists(t, h.c.carryPath(ws)))
	}
	if got := h.FactsReleased(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("facts released = %v, want the workspace's: the successor decides them", got)
	}
}

// TestATakeBackWhoseClaimFails: a workspace no other daemon can serve is taken
// back all the same, its handed-off hold and its merges with it, and one a
// successor may serve is left to that successor.
func TestATakeBackWhoseClaimFails(t *testing.T) {
	const taken = "the serving ownership of a workspace no other daemon can serve could not be claimed; it is taken back all the same"
	tests := []struct {
		name string
		row  takenRow
		// wantOurs is whether the workspace, its hold and its merges are this
		// daemon's again, and wantHeld whether the hold still stands.
		wantOurs, wantHeld bool
	}{
		{name: "the row was never released", row: rowKept, wantOurs: true},
		{name: "the row was released to a replacement never spawned", row: rowReleasedToNone, wantOurs: true},
		{name: "the row was released to a successor", row: rowReleased, wantHeld: true},
		{name: "the successor serves the workspace already", row: rowMoved},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) { d.DB = claimFailingDB{DB: d.DB, err: errFake} })
			ws, _ := h.workspace(t)
			hold, err := h.db.AcquireLease(context.Background(), ws, sessionstate.HolderRestart, sessionstate.PolicyHold)
			if err != nil {
				t.Fatalf("AcquireLease: %v", err)
			}
			h.db.HandOffLease(hold.ID)

			// Act
			reclaimed, err := h.c.reclaim(context.Background(), ws, hold.ID, false, tt.row, nil, dlog.Context{})

			// Assert
			if reclaimed != tt.wantOurs || !errors.Is(err, errFake) {
				t.Fatalf("reclaim = (%v, %v), want (%v, the failed claim)", reclaimed, err, tt.wantOurs)
			}
			if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held != tt.wantHeld {
				t.Fatalf("Lease = (held %v, %v), want held %v", held, err, tt.wantHeld)
			}
			if took := slices.Equal(h.merges.called(), []string{"adopt " + string(ws)}); took != tt.wantOurs {
				t.Fatalf("the merges were told %v, want them taken back %v", h.merges.called(), tt.wantOurs)
			}
			if loggedError(h.log, opTransfer, taken) != tt.wantOurs {
				t.Fatalf("records = %+v, want the take-back over the failed claim at ERROR %v", h.log.Records(), tt.wantOurs)
			}
		})
	}
}

// TestATakeBackThatIsNotMadeEndsTheHoldNobodyWasHanded: a hold no carry names
// is this daemon's to end whatever became of the claim, and a handed-off one is
// its carry's reader's.
func TestATakeBackThatIsNotMadeEndsTheHoldNobodyWasHanded(t *testing.T) {
	tests := []struct {
		name      string
		handedOff bool
		// row is what became of the row first: only a released one can have been
		// claimed by the carry's own reader.
		row      takenRow
		claimErr error
		wantHeld bool
	}{
		{name: "the claim is lost with the hold kept here"},
		{name: "the claim is lost to a reopen on the successor with the hold handed off", handedOff: true},
		{name: "the claim is lost to the successor's adoption with the hold kept here", row: rowReleased},
		{name: "the claim is lost to the successor's adoption with the hold handed off", row: rowReleased, handedOff: true, wantHeld: true},
		{name: "the claim fails with the hold kept here", row: rowReleased, claimErr: errFake},
		{name: "the claim fails with the hold handed off", row: rowReleased, claimErr: errFake, handedOff: true, wantHeld: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) {
				if tt.claimErr != nil {
					d.DB = claimFailingDB{DB: d.DB, err: tt.claimErr}
				}
			})
			ws, _ := h.workspace(t)
			if err := h.db.ClaimServing(context.Background(), ws, "daemon-successor"); err != nil {
				t.Fatalf("ClaimServing: %v", err)
			}
			hold, err := h.db.AcquireLease(context.Background(), ws, sessionstate.HolderRestart, sessionstate.PolicyHold)
			if err != nil {
				t.Fatalf("AcquireLease: %v", err)
			}
			if tt.handedOff {
				h.db.HandOffLease(hold.ID)
			}

			// Act
			reclaimed, err := h.c.reclaim(context.Background(), ws, hold.ID, false, tt.row, nil, dlog.Context{})

			// Assert
			if reclaimed || !errors.Is(err, tt.claimErr) {
				t.Fatalf("reclaim = (%v, %v), want (false, %v)", reclaimed, err, tt.claimErr)
			}
			if h.db.LeaseHandedOff(hold.ID) != tt.wantHeld {
				t.Fatalf("LeaseHandedOff = %v, want %v", !tt.wantHeld, tt.wantHeld)
			}
			if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held != tt.wantHeld {
				t.Fatalf("Lease = (held %v, %v), want held %v", held, err, tt.wantHeld)
			}
		})
	}
}

// TestATakeBackTellsTheFleetWhetherItsWorkspaceFinished: the fleet stands an
// open workspace's cold gate again and drops a finished one's.
func TestATakeBackTellsTheFleetWhetherItsWorkspaceFinished(t *testing.T) {
	tests := []struct {
		name     string
		finished bool
	}{
		{name: "an open workspace is served here again"},
		{name: "a workspace that finished during its transfer is given back finished", finished: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.linkedWorkspace(t)
			var open, finished []ids.WorkspaceID
			if tt.finished {
				finishAsALandingDoes(t, h, ws)
				finished = []ids.WorkspaceID{ws}
			} else {
				open = []ids.WorkspaceID{ws}
			}

			// Act
			reclaimed, err := h.c.reclaim(context.Background(), ws, "", false, rowReleasedToNone, nil, dlog.Context{})

			// Assert
			if !reclaimed || err != nil {
				t.Fatalf("reclaim = (%v, %v), want the workspace taken back", reclaimed, err)
			}
			if !slices.Equal(h.fleet.reclaimed, open) || !slices.Equal(h.fleet.reclaimedFinished, finished) {
				t.Fatalf("given back = %v, given back finished = %v; want %v, %v",
					h.fleet.reclaimed, h.fleet.reclaimedFinished, open, finished)
			}
		})
	}
}

func TestATakeBackTakesItsMergesUnlessTheDaemonIsExiting(t *testing.T) {
	tests := []struct {
		name    string
		exiting bool
		want    []string
	}{
		{name: "a daemon that serves on", want: []string{"adopt"}},
		{name: "a daemon that is exiting", exiting: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.workspace(t)
			if tt.exiting {
				h.endLifetime()
			}

			// Act
			reclaimed, err := h.c.reclaim(context.Background(), ws, "", false, rowKept, nil, dlog.Context{})

			// Assert
			if !reclaimed || err != nil {
				t.Fatalf("reclaim = (%v, %v), want the workspace taken back", reclaimed, err)
			}
			var want []string
			for _, call := range tt.want {
				want = append(want, call+" "+string(ws))
			}
			if got := h.merges.called(); !slices.Equal(got, want) {
				t.Fatalf("the merges were told %v, want %v", got, want)
			}
			_, left := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opTransfer,
				Message: "the daemon is exiting; the taken-back workspace's merges are left to the next daemon that serves it"})
			if left != tt.exiting {
				t.Fatalf("merges left to the next daemon recorded: %v, want %v", left, tt.exiting)
			}
		})
	}
}

// TestATransferOfAWorkspaceTheSuccessorAlreadyOwnedLeavesNothingBehind: the
// successor began serving it without the transfer, so it drains no hold and
// reads no carry of it. A carry written mid-work used to be waited for, for the
// whole adoption window, which no test clock here ever ends.
func TestATransferOfAWorkspaceTheSuccessorAlreadyOwnedLeavesNothingBehind(t *testing.T) {
	tests := []struct {
		name    string
		midWork bool
	}{
		{name: "a free workspace"},
		{name: "a workspace whose turn runs", midWork: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the successor takes the row while the merge is suspended.
			h := newHarness(t)
			ws, _ := h.workspace(t)
			h.freeness.SetFree(ws, !tt.midWork)
			shim := h.fleet.live[ws]
			told := make(chan error, 2)
			h.registry.across[ws] = []bounce.Request{{Reason: string(ReasonRestartVerb), Done: func(err error) { told <- err }}}
			h.merges.suspended = func(ws ids.WorkspaceID) { serveOnSuccessor(t, h, ws) }

			// Act
			if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
				t.Fatalf("HandOver: %v", err)
			}
			awaitExit(t, h)

			// Assert
			if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
				t.Fatalf("Lease = (held %v, %v), want the transfer's hold released", held, err)
			}
			if exists(t, h.c.carryPath(ws)) {
				t.Fatal("the carry is still on disk, want it retired unread")
			}
			if !shim.Detached() || len(shim.ForceKills()) != 0 {
				t.Fatalf("detached = %v, force kills = %d, want its shim left running for the successor", shim.Detached(), len(shim.ForceKills()))
			}
			if standing := h.c.Standing(ws); standing != StandingTransferringAway {
				t.Fatalf("Standing = %v, want transferring_away: the successor answers for it", standing)
			}
			if got := h.releases(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
				t.Fatalf("released = %q, want the workspace the successor serves released once", got)
			}
			// THE EXIT CAME AFTER THE TRANSFER, so every answer is in.
			if len(told) != 1 {
				t.Fatalf("the carried restart was told %d times, want once", len(told))
			}
			if err := <-told; !errors.Is(err, bounce.ErrHandedAcross) {
				t.Fatalf("the carried restart was told %v, want handed across", err)
			}
		})
	}
}

// serveOnSuccessor makes the workspace one another daemon serves.
func serveOnSuccessor(t *testing.T, h *harness, ws ids.WorkspaceID) {
	t.Helper()
	if err := h.db.ClaimServing(context.Background(), ws, "daemon-successor"); err != nil {
		t.Errorf("ClaimServing: %v", err)
	}
}

// TestAWorkspaceTheSuccessorServesIsNeverHeldHere: an offer that failed is made
// again, and a hold taken then would refuse the successor's prompts.
func TestAWorkspaceTheSuccessorServesIsNeverHeldHere(t *testing.T) {
	// Arrange: the first offer's suspension fails, the successor owning the row
	// by then.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.merges.suspendErr = errFake
	h.merges.suspended = func(ws ids.WorkspaceID) { serveOnSuccessor(t, h, ws) }

	// Act: the next offer goes out after its pacing delay.
	if _, err := h.c.HandOver(context.Background(), unforcedAsk); err != nil {
		t.Fatalf("HandOver: %v", err)
	}
	h.clock.AwaitAsked(adoptionWindow)
	h.merges.mu.Lock()
	h.merges.suspendErr = nil
	h.merges.mu.Unlock()
	h.clock.Advance(adoptionWindow)
	awaitExit(t, h)

	// Assert
	if got := h.Quiesced(); len(got) != 1 {
		t.Fatalf("quiesced = %v, want only the first offer's hold", got)
	}
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
		t.Fatalf("Lease = (held %v, %v), want no hold on the successor's workspace", held, err)
	}
}

// TestATransferThatCannotReadWhoServesHoldsNothing: a hold on a workspace that
// may be the successor's is not taken on a guess.
func TestATransferThatCannotReadWhoServesHoldsNothing(t *testing.T) {
	// Arrange
	fail := &atomic.Bool{}
	h := newHarness(t, func(d *Deps) { d.DB = servingFailingDB{DB: d.DB, fail: fail} })
	ws, _ := h.workspace(t)
	record, err := h.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	fail.Store(true)
	var windows sync.WaitGroup

	// Act
	err = h.c.transfer(context.Background(), record, &handoverPlan{successor: "127.0.0.1:7788"}, &windows, make(chan struct{}))

	// Assert
	if !errors.Is(err, errFake) || !errors.Is(err, errServedWhole) {
		t.Fatalf("transfer = %v, want the failed read, and the workspace offered again", err)
	}
	if got := h.Quiesced(); len(got) != 0 {
		t.Fatalf("quiesced = %v, want nothing held", got)
	}
	if !loggedError(h.log, opTransfer, "could not read which daemon serves the workspace before holding its intake") {
		t.Fatalf("records = %+v, want the failed read at ERROR", h.log.Records())
	}
}

// TestAMovedWorkspacesTransferThatCannotEndIsOfferedAgain covers both steps a
// moved workspace's transfer can fail in.
func TestAMovedWorkspacesTransferThatCannotEndIsOfferedAgain(t *testing.T) {
	tests := []struct {
		name string
		fail func(h *harness, ws ids.WorkspaceID)
		want string
	}{
		{name: "its queue will not seal", want: "could not seal the queue of a workspace the successor already owns",
			fail: func(h *harness, _ ids.WorkspaceID) { h.registry.sealErr = errFake }},
		{name: "its shim is not let go", want: "could not let go of the shim of a workspace the successor already owns",
			fail: func(h *harness, ws ids.WorkspaceID) { h.fleet.handOverErr[ws] = errFake }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, dir := h.workspace(t)
			serveOnSuccessor(t, h, ws)
			tt.fail(h, ws)

			// Act
			err := h.c.endMoved(context.Background(), workspacestate.Workspace{ID: ws, Dir: dir}, &handoverPlan{}, "127.0.0.1:7788", "", nil, dlog.Context{})

			// Assert
			if !errors.Is(err, errFake) || !errors.Is(err, errServedWhole) {
				t.Fatalf("endMoved = %v, want the failure, and the workspace offered again", err)
			}
			if !loggedError(h.log, opTransfer, tt.want) {
				t.Fatalf("records = %+v, want %q at ERROR", h.log.Records(), tt.want)
			}
		})
	}
}

// TestAFinishedWorkspaceReopenedOnTheSuccessorKeepsItsShim: its transfer read it
// finished, and the successor may be using the shim by the time it is ended.
func TestAFinishedWorkspaceReopenedOnTheSuccessorKeepsItsShim(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, dir := h.workspace(t)
	shim := h.fleet.live[ws]
	hold, err := h.db.AcquireLease(context.Background(), ws, sessionstate.HolderRestart, sessionstate.PolicyHold)
	if err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	serveOnSuccessor(t, h, ws)
	plan := &handoverPlan{}

	// Act
	err = h.c.endFinished(context.Background(), workspacestate.Workspace{ID: ws, Dir: dir, Finished: true}, plan, "127.0.0.1:7788", hold.ID, dlog.Context{})

	// Assert
	if err != nil {
		t.Fatalf("endFinished: %v", err)
	}
	if !shim.Detached() || len(shim.ForceKills()) != 0 {
		t.Fatalf("detached = %v, force kills = %d, want its shim left running for the successor", shim.Detached(), len(shim.ForceKills()))
	}
	if _, held, err := h.db.Lease(context.Background(), ws); err != nil || held {
		t.Fatalf("Lease = (held %v, %v), want the transfer's hold released", held, err)
	}
	if len(plan.untransferable) != 0 {
		t.Fatalf("untransferable = %v, want nothing left to stand down at the exit", plan.untransferable)
	}
}

// TestAFinishedWorkspaceWhoseServingCannotBeReadIsTakenBack: whose shim it is
// decides whether it may be stopped.
func TestAFinishedWorkspaceWhoseServingCannotBeReadIsTakenBack(t *testing.T) {
	// Arrange
	fail := &atomic.Bool{}
	h := newHarness(t, func(d *Deps) { d.DB = servingFailingDB{DB: d.DB, fail: fail} })
	ws, dir := h.workspace(t)
	shim := h.fleet.live[ws]
	fail.Store(true)

	// Act
	err := h.c.endFinished(context.Background(), workspacestate.Workspace{ID: ws, Dir: dir, Finished: true}, &handoverPlan{}, "127.0.0.1:7788", "", dlog.Context{})

	// Assert
	if !errors.Is(err, errFake) || !errors.Is(err, errServedWhole) {
		t.Fatalf("endFinished = %v, want the failed read, and the workspace offered again", err)
	}
	if shim.Detached() || len(shim.ForceKills()) != 0 {
		t.Fatalf("detached = %v, force kills = %d, want its shim untouched", shim.Detached(), len(shim.ForceKills()))
	}
	if !loggedError(h.log, opTransfer, "could not read which daemon serves the finished workspace") {
		t.Fatalf("records = %+v, want the failed read at ERROR", h.log.Records())
	}
}

// TestATakeBackThatIsNotMadeAnswersTheCarriedReplacements: they left the
// registry with the seal, so nobody else answers whoever asked for them.
func TestATakeBackThatIsNotMadeAnswersTheCarriedReplacements(t *testing.T) {
	tests := []struct {
		name     string
		claimErr error
		want     error
	}{
		{name: "the successor owns the workspace", want: bounce.ErrHandedAcross},
		{name: "the claim fails", claimErr: errFake, want: errFake},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) {
				if tt.claimErr != nil {
					d.DB = claimFailingDB{DB: d.DB, err: tt.claimErr}
				}
			})
			ws, _ := h.workspace(t)
			serveOnSuccessor(t, h, ws)
			var told []error
			done := func(err error) { told = append(told, err) }
			move := &sealedMove{carried: []bounce.Request{{Done: done}}, rejudged: []bounce.Request{{Done: done}}}

			// Act: the caller that ends the move answers for it as well.
			if reclaimed, err := h.c.reclaim(context.Background(), ws, "", false, rowReleased, move, dlog.Context{}); reclaimed || !errors.Is(err, tt.claimErr) {
				t.Fatalf("reclaim = (%v, %v), want (false, %v)", reclaimed, err, tt.claimErr)
			}
			handedAcross(move)

			// Assert
			if len(told) != 2 || !errors.Is(told[0], tt.want) || !errors.Is(told[1], tt.want) {
				t.Fatalf("the requesters were told %v, want each told %v once", told, tt.want)
			}
		})
	}
}

// TestTheExitStopsNoShimAnotherDaemonServes: a session that came up here after
// its workspace finished is used by the successor once the workspace is
// reopened there.
func TestTheExitStopsNoShimAnotherDaemonServes(t *testing.T) {
	const detached = "detached from the shim of an untransferred workspace another daemon serves, leaving it running"
	const notRead = "could not read which daemon serves an untransferred workspace; a shim it has here is left running for the next daemon to adopt"
	const notLetGo = "could not let go of the shim of an untransferred workspace another daemon serves"
	tests := []struct {
		name string
		// arrange sets the row, or what fails, before the exit.
		arrange         func(t *testing.T, h *harness, ws ids.WorkspaceID, fail *atomic.Bool)
		wantKills       int
		wantDetached    bool
		level, wantSaid string
	}{
		{name: "this daemon's own is stood down", wantKills: 1, level: dlog.LevelInfo,
			arrange:  func(*testing.T, *harness, ids.WorkspaceID, *atomic.Bool) {},
			wantSaid: "stood down the shim of a workspace this handover does not transfer"},
		{name: "the successor's is detached", wantDetached: true, level: dlog.LevelInfo, wantSaid: detached,
			arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, _ *atomic.Bool) { serveOnSuccessor(t, h, ws) }},
		{name: "the successor's that is not let go", level: dlog.LevelError, wantSaid: notLetGo,
			arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, _ *atomic.Bool) {
				serveOnSuccessor(t, h, ws)
				h.fleet.handOverErr[ws] = errFake
			}},
		{name: "the successor's with no shim here", level: dlog.LevelDebug,
			wantSaid: "another daemon serves the untransferred workspace, which has no live shim here",
			arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID, _ *atomic.Bool) {
				serveOnSuccessor(t, h, ws)
				delete(h.fleet.live, ws)
			}},
		{name: "one whose row cannot be read is left running", level: dlog.LevelError, wantSaid: notRead,
			arrange: func(_ *testing.T, _ *harness, _ ids.WorkspaceID, fail *atomic.Bool) { fail.Store(true) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fail := &atomic.Bool{}
			h := newHarness(t, func(d *Deps) { d.DB = servingFailingDB{DB: d.DB, fail: fail} })
			ws, dir := h.workspace(t)
			shim := h.fleet.live[ws]
			tt.arrange(t, h, ws, fail)

			// Act
			h.c.standDownTheUntransferred(context.Background(), []workspacestate.Workspace{{ID: ws, Dir: dir}})

			// Assert
			if got := len(shim.ForceKills()); got != tt.wantKills || shim.Detached() != tt.wantDetached {
				t.Fatalf("force kills = %d, detached = %v, want %d and %v", got, shim.Detached(), tt.wantKills, tt.wantDetached)
			}
			if !hasRecord(h, opHandover, tt.level, tt.wantSaid) {
				t.Fatalf("records = %+v, want %q at %s", records(h.log, opHandover), tt.wantSaid, tt.level)
			}
		})
	}
}

// TestASurrenderEndsNoSessionTheSuccessorServes: nothing failed of a workspace
// the successor serves, and its session is not this daemon's to end.
func TestASurrenderEndsNoSessionTheSuccessorServes(t *testing.T) {
	tests := []struct {
		name           string
		unread         bool
		kept, detached bool
		level, want    string
	}{
		{name: "the successor serves it", detached: true, level: dlog.LevelInfo,
			want: "the successor already serves the workspace that was to be surrendered; nothing is stood down"},
		{name: "who serves it cannot be read", unread: true, kept: true, level: dlog.LevelError,
			want: "could not read which daemon serves the workspace to surrender; it stays served here"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fail := &atomic.Bool{}
			h := newHarness(t, func(d *Deps) { d.DB = servingFailingDB{DB: d.DB, fail: fail} })
			ws, dir := h.workspace(t)
			shim := h.fleet.live[ws]
			serveOnSuccessor(t, h, ws)
			fail.Store(tt.unread)

			// Act
			kept := h.c.surrender(context.Background(), workspacestate.Workspace{ID: ws, Dir: dir}, &handoverPlan{successor: "127.0.0.1:7788"}, maxReoffers, dlog.Context{})

			// Assert
			if kept != tt.kept || shim.Detached() != tt.detached || len(shim.ForceKills()) != 0 {
				t.Fatalf("kept = %v, detached = %v, force kills = %d, want %v, %v and none", kept, shim.Detached(), len(shim.ForceKills()), tt.kept, tt.detached)
			}
			var released []ids.WorkspaceID
			if !tt.kept {
				released = []ids.WorkspaceID{ws}
			}
			if got := h.releases(); !slices.Equal(got, released) {
				t.Fatalf("released = %q, want %q", got, released)
			}
			faults, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: FaultAdoptionExpired})
			if err != nil || len(faults) != 0 {
				t.Fatalf("adoption faults = (%v, %v), want none", faults, err)
			}
			if !hasRecord(h, opHandover, tt.level, tt.want) {
				t.Fatalf("records = %+v, want %q at %s", records(h.log, opHandover), tt.want, tt.level)
			}
		})
	}
}

// TestALiveSessionWhoseWorkspaceFinishesAsItIsListedIsStoodDown: its claim is
// refused, which abandons no handover.
func TestALiveSessionWhoseWorkspaceFinishesAsItIsListedIsStoodDown(t *testing.T) {
	// Arrange: the row names nobody and the claim meets the finish.
	h := newHarness(t, func(d *Deps) { d.DB = finishedClaimDB{DB: d.DB} })
	ws, _ := h.workspace(t)
	releaseServing(t, h, ws)

	// Act
	transfer, left, err := h.c.served(context.Background())

	// Assert
	if err != nil || len(transfer) != 0 || len(left) != 1 || left[0].ID != ws {
		t.Fatalf("served = (%v, %v, %v), want the workspace among the ones stood down", transfer, left, err)
	}
	if errs := levelRecords(records(h.log, opHandover), "error"); len(errs) != 0 {
		t.Fatalf("records = %+v, want no ERROR", errs)
	}
}

// finishedClaimDB refuses every unconditional claim as a finished workspace's.
type finishedClaimDB struct{ wsm.DB }

func (finishedClaimDB) ClaimServing(context.Context, ids.WorkspaceID, ids.InstanceID) error {
	return fmt.Errorf("wsm: %w", workspacestate.ErrFinished)
}
