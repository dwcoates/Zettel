package rollout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
	"zettel/daemon/internal/resolve/ladder"
	"zettel/daemon/internal/rostermirror"
	"zettel/daemon/internal/rostermirror/rostermirrortest"
	"zettel/daemon/internal/sessionlock"
)

// writeHandoverManifest writes the incumbent's intent manifest naming one
// workspace with the given expected participants. It is separate from `arm`
// because the manifest's ARRIVAL is an edge in its own right: the incumbent
// announces the successor's address before it writes the manifest, so a test
// that forces that ordering has to place the write itself.
func writeHandoverManifest(t *testing.T, h *harness, ws ids.WorkspaceID, expected Participants) {
	t.Helper()
	record, err := h.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if err := h.c.writeManifest(context.Background(), Manifest{
		Daemon:    previousInstance,
		Successor: "127.0.0.1:7788",
		WrittenAt: instant,
		Sessions: []ManifestSession{{
			Workspace:       ws,
			Dir:             record.Dir,
			ShimPID:         4242,
			VendorSessionID: "vendor-1",
			Intent:          IntentPreserve,
			ExpectedHost:    expected.Host,
			ExpectedWeb:     expected.Web,
		}},
	}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}
}

// arm writes an intent manifest naming one workspace with the given expected
// participants, then Joins — the joining daemon's whole boot half.
func arm(t *testing.T, h *harness, ws ids.WorkspaceID, expected Participants) {
	t.Helper()
	writeHandoverManifest(t, h, ws, expected)
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}
}

// holdAdoption holds H's daemon-side adoption of every workspace until the
// test ends, set before any arm so no adoption can begin unheld.
func holdAdoption(t *testing.T, h *harness) {
	t.Helper()
	held := make(chan struct{})
	h.fleet.onAdopt = func(ids.WorkspaceID) { <-held }
	t.Cleanup(func() { close(held) })
}

func TestJoinAdoptsAHeadlessWorkspaceAtOnce(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 1 || got[0] != ws {
		t.Fatalf("adoptions = %v, want the headless workspace adopted at boot", got)
	}
}

func TestJoinWaitsForTheParticipantsOfANonHeadlessWorkspace(t *testing.T) {
	// Arrange: the seam holds the daemon's own adoption, which arming starts,
	// until the participant calls.
	h := newHarness(t, func(d *Deps) { d.AdoptAwaitsParticipants = true })
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{Host: true})

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want none until the host participant calls", got)
	}
}

func TestJoinDoesNothingWithNoManifest(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want none: this daemon is not joining anything", got)
	}
}

func TestAdoptHostCompletesASingleHostRendezvous(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true})

	// Act
	err := h.c.AdoptHost(context.Background(), ws)

	// Assert
	if err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}
	if got := h.fleet.Adoptions(); len(got) != 1 {
		t.Fatalf("adoptions = %v, want the workspace adopted once its one participant called", got)
	}
}

func TestAdoptionWaitsForTheIncumbentServingRelease(t *testing.T) {
	tests := []struct {
		name     string
		outgoing ids.InstanceID
	}{
		{name: "an early participant call waits on the serving latch", outgoing: "daemon-outgoing-previous"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: the participant calls the successor while the manifest's
			// incumbent still owns the workspace, exactly as a shutdown
			// announcement can race a busy incumbent's freeness gate.
			h := newHarness(t)
			ws, _ := h.workspace(t)
			// The claim stands before the workspace is armed: arming starts the
			// daemon's own adoption, which finds nothing to wait for if it reads
			// the row first.
			if err := h.db.ClaimServing(context.Background(), ws, test.outgoing); err != nil {
				t.Fatalf("ClaimServing(outgoing): %v", err)
			}
			arm(t, h, ws, Participants{Host: true})

			// Act: call adoption before the incumbent releases its serving
			// claim.
			done := make(chan error, 1)
			go func() { done <- h.c.AdoptHost(context.Background(), ws) }()
			awaitRecord(t, h, opAdopt, "waiting for the incumbent to release serving ownership at freeness")

			// Assert: no shim adoption starts on timing alone. It begins only
			// after the serving row becomes the durable released latch and the
			// test advances the controller's observation clock.
			if got := h.fleet.Adoptions(); len(got) != 0 {
				t.Fatalf("adoptions before serving release = %v, want none", got)
			}
			if err := h.db.ReleaseServing(context.Background(), ws, test.outgoing); err != nil {
				t.Fatalf("ReleaseServing(outgoing): %v", err)
			}
			if err := <-done; err != nil {
				t.Fatalf("AdoptHost after serving release: %v", err)
			}
			if got := h.fleet.Adoptions(); len(got) != 1 || got[0] != ws {
				t.Fatalf("adoptions after serving release = %v, want %q once", got, ws)
			}
			infos := levelRecords(records(h.log, opAdopt), "info")
			waits := 0
			for _, record := range infos {
				if record.Message == "waiting for the incumbent to release serving ownership at freeness" {
					waits++
				}
			}
			if waits != 1 {
				t.Fatalf("adoption INFO records = %+v, want the serving-release wait named once", infos)
			}
		})
	}
}

// TestEveryExpectedParticipantSucceedsTogether pins the rendezvous's meaning:
// the participants call CONCURRENTLY and "all calls succeed together", so the
// caller that arrives first waits for the one that completes it rather than
// being told not_yet_adopted. That answer is reserved for a caller whose own
// context expires first, which the next test covers.
func TestEveryExpectedParticipantSucceedsTogether(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true, Web: true})

	// Act
	var wg sync.WaitGroup
	var hostErr, webErr error
	wg.Add(2)
	go func() { defer wg.Done(); hostErr = h.c.AdoptHost(context.Background(), ws) }()
	go func() { defer wg.Done(); webErr = h.c.AdoptWeb(context.Background(), ws) }()
	wg.Wait()

	// Assert
	if hostErr != nil {
		t.Fatalf("AdoptHost answered %v, want success", hostErr)
	}
	if webErr != nil {
		t.Fatalf("AdoptWeb answered %v, want success", webErr)
	}
}

// TestAnAdoptCallerThatGivesUpFirstAnswersNotYetAdopted covers the one case
// the arm is for: the other participant has not called, and this caller's own
// context expired. It is the retry-with-backoff answer.
func TestAnAdoptCallerThatGivesUpFirstAnswersNotYetAdopted(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	// THE DAEMON'S ADOPTION IS HELD until the caller has answered, from
	// before the arm: the daemon adopts every armed workspace itself, from
	// the arm's own manifest read, so an adoption finishing first would
	// rightly answer the caller success, and the race between it and the
	// caller's cancel would decide the test.
	holdAdoption(t, h)
	arm(t, h, ws, Participants{Host: true, Web: true})
	ctx, cancel := context.WithCancel(context.Background())

	// Act: the host calls and gives up before the adoption settles.
	done := make(chan error, 1)
	go func() { done <- h.c.AdoptHost(ctx, ws) }()
	cancel()

	// Assert
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotYetAdopted) {
			t.Fatalf("AdoptHost answered %v, want not_yet_adopted", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("AdoptHost never answered after its context was cancelled")
	}
}

// TestAWaitingParticipantIsRecordedAtInfo pins the visibility of a
// participant waiting on the other: on 2026-10-06 queen-model's host adopt
// waited 10s for a page whose own adopt had been refused, and nothing above
// DEBUG on the successor said the host was waiting or on whom.
func TestAWaitingParticipantIsRecordedAtInfo(t *testing.T) {
	// Arrange: the adoption is held, so it cannot finish first and answer
	// the host "already adopted" (the gate's run, 2026-11-18).
	h := newHarness(t)
	ws, _ := h.workspace(t)
	holdAdoption(t, h)
	arm(t, h, ws, Participants{Host: true, Web: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act: the host calls, and the call waits on the web participant.
	done := make(chan error, 1)
	go func() { done <- h.c.AdoptHost(ctx, ws) }()
	cancel()
	<-done

	// Assert
	var waiting bool
	for _, rec := range levelRecords(records(h.log, opAdoptHost), "info") {
		if rec.Message == "a participant called; it waits for the daemon's adoption of the workspace" &&
			rec.Context["web_called"] == false {
			waiting = true
		}
	}
	if !waiting {
		t.Fatalf("records = %+v, want an INFO saying the host waits on the web participant", records(h.log, opAdoptHost))
	}
}

// TestACallerThatGivesUpNamesTheParticipantItWaitedOn pins the other edge: a
// caller whose context ends first says so at INFO, naming who never called.
func TestACallerThatGivesUpNamesTheParticipantItWaitedOn(t *testing.T) {
	// Arrange: the adoption is held, or it finishes first and the caller is
	// answered "already adopted" (the gate's run, 2026-11-17).
	h := newHarness(t)
	ws, _ := h.workspace(t)
	holdAdoption(t, h)
	arm(t, h, ws, Participants{Host: true, Web: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act
	done := make(chan error, 1)
	go func() { done <- h.c.AdoptHost(ctx, ws) }()
	cancel()
	<-done

	// Assert
	var gaveUp bool
	for _, rec := range levelRecords(records(h.log, opAdoptHost), "info") {
		if rec.Message == "the caller gave up before the rendezvous completed" &&
			rec.Context["host_called"] == true && rec.Context["web_called"] == false {
			gaveUp = true
		}
	}
	if !gaveUp {
		t.Fatalf("records = %+v, want an INFO naming the web participant that never called", records(h.log, opAdoptHost))
	}
}

func TestAnAdoptAfterTheTakeoverArmsFromAManifestItsWatchHasNotRead(t *testing.T) {
	// Arrange: this daemon took over (joining no more) before its watch read
	// the manifest naming the workspace.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHandoverManifest(t, h, ws, Participants{Host: true})
	h.c.mu.Lock()
	h.c.joiningMode = false
	h.c.mu.Unlock()

	// Act
	err := h.c.AdoptHost(context.Background(), ws)

	// Assert
	if err != nil {
		t.Fatalf("AdoptHost: %v, want the transfer found in the manifest", err)
	}
	if got := h.fleet.Adoptions(); len(got) != 1 || got[0] != ws {
		t.Fatalf("adoptions = %v, want the workspace adopted", got)
	}
}

func TestAdoptWebAnswersNoTransferAnnouncedOnAnOrdinaryPageBoot(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	err := h.c.AdoptWeb(context.Background(), ws)

	// Assert
	if !errors.Is(err, ErrNoTransferAnnounced) {
		t.Fatalf("AdoptWeb answered %v, want no_transfer_announced", err)
	}
}

func TestTheOrdinaryPageBootIsRecordedAtInfoAndNeverAsAWarning(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	_ = h.c.AdoptWeb(context.Background(), ws)

	// Assert
	if warns := levelRecords(records(h.log, opAdoptWeb), "warn"); len(warns) != 0 {
		t.Fatalf("warnings = %+v, want none: every non-handover page boot makes this call", warns)
	}
	if infos := levelRecords(records(h.log, opAdoptWeb), "info"); len(infos) != 1 {
		t.Fatalf("info records = %d, want the one INFO the ruling allows", len(infos))
	}
}

func TestAnAdoptCallOnTheDaemonThatHandedTheWorkspaceAwayIsPointedOnwardAtOnce(t *testing.T) {
	tests := []struct {
		name string
		call func(c *controller, ctx context.Context, ws ids.WorkspaceID) error
		op   string
	}{
		{"the page", (*controller).AdoptWeb, opAdoptWeb},
		{"the host", (*controller).AdoptHost, opAdoptHost},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: the outgoing daemon's own entry is armed, as the
			// announcement arms it, and the workspace has been transferred.
			h := newHarness(t)
			ws, _ := h.workspace(t)
			h.c.mu.Lock()
			h.c.rendezvous[ws] = &entry{expected: Participants{Host: true, Web: true}, run: newAdoptionRun()}
			h.c.mu.Unlock()
			h.c.recordTransfer(ws, "127.0.0.1:7788")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Act: a parked call would block until ctx ends, which nothing here ends.
			err := test.call(h.c, ctx, ws)

			// Assert
			if !errors.Is(err, ErrTransferredAway) {
				t.Fatalf("answered %v, want ErrTransferredAway", err)
			}
			infos := levelRecords(records(h.log, test.op), "info")
			if len(infos) != 1 || infos[0].Context["successor"] != "127.0.0.1:7788" {
				t.Fatalf("info records = %+v, want one naming the successor", infos)
			}
		})
	}
}

func TestAnAdoptCallOnTheDaemonStillServingTheWorkspaceItIsHandingOver(t *testing.T) {
	calls := []struct {
		name string
		call func(c *controller, ctx context.Context, ws ids.WorkspaceID) error
		op   string
	}{
		{"the page", (*controller).AdoptWeb, opAdoptWeb},
		{"the host", (*controller).AdoptHost, opAdoptHost},
	}
	// arrange arms the outgoing daemon's own entry, as its announcement
	// arms it, for a workspace not transferred yet (a busy one, waiting on
	// its freeness).
	arrange := func(t *testing.T) (*harness, ids.WorkspaceID, *entry) {
		h := newHarness(t)
		ws, _ := h.workspace(t)
		e := &entry{servedHere: true, expected: Participants{Host: true, Web: true}, run: newAdoptionRun()}
		h.c.mu.Lock()
		h.c.rendezvous[ws] = e
		h.c.mu.Unlock()
		return h, ws, e
	}
	for _, call := range calls {
		t.Run(call.name+" is answered as an ordinary boot here", func(t *testing.T) {
			// Arrange
			h, ws, _ := arrange(t)

			// Act
			err := call.call(h.c, context.Background(), ws)

			// Assert
			if !errors.Is(err, ErrNoTransferAnnounced) {
				t.Fatalf("answered %v, want ErrNoTransferAnnounced", err)
			}
			if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{
				Level: dlog.LevelInfo, Operation: call.op,
				Message: "this daemon still serves the workspace it is handing over; the caller is served here until the transfer, which its streams are told of",
			}); !ok {
				t.Fatalf("records = %+v, want the INFO naming the workspace served here", h.log.Records())
			}
		})
		t.Run(call.name+" starts no adoption on the outgoing daemon", func(t *testing.T) {
			// Arrange
			h, ws, e := arrange(t)

			// Act
			_ = call.call(h.c, context.Background(), ws)

			// Assert
			h.c.mu.Lock()
			claimed, filled := e.adoptionClaimed, e.hostCalled || e.webCalled
			h.c.mu.Unlock()
			if claimed || filled {
				t.Fatalf("entry claimed=%v filled=%v, want neither", claimed, filled)
			}
			if _, ok := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Operation: opAdopt}); ok {
				t.Fatalf("records = %+v, want no adoption recorded", h.log.Records())
			}
		})
	}
}

func TestAnAdoptCallOnTheDaemonThatHandedTheWorkspaceAwayFillsNoParticipantSlot(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	e := &entry{expected: Participants{Host: true, Web: true}, run: newAdoptionRun()}
	h.c.mu.Lock()
	h.c.rendezvous[ws] = e
	h.c.mu.Unlock()
	h.c.recordTransfer(ws, "127.0.0.1:7788")

	// Act
	_ = h.c.AdoptWeb(context.Background(), ws)

	// Assert
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if e.webCalled || e.hostCalled {
		t.Fatalf("participants = host %v web %v, want neither filled by a lagging call", e.hostCalled, e.webCalled)
	}
}

func TestAnUnexpectedParticipantIsRefused(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true})

	// Act
	err := h.c.AdoptWeb(context.Background(), ws)

	// Assert
	if !errors.Is(err, ErrParticipantNotExpected) {
		t.Fatalf("AdoptWeb answered %v, want participant_not_expected", err)
	}
	if _, warned := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelWarn}); warned {
		t.Fatalf("the ordinary answer was recorded at WARN: %+v", h.log.Records())
	}
}

func TestACallOnAnAlreadyAdoptedWorkspaceSucceedsAtOnce(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true})
	if err := h.c.AdoptHost(context.Background(), ws); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}

	// Act
	err := h.c.AdoptHost(context.Background(), ws)

	// Assert
	if err != nil {
		t.Fatalf("the second call answered %v, want success", err)
	}
	if got := h.fleet.Adoptions(); len(got) != 1 {
		t.Fatalf("adoptions = %v, want the workspace adopted exactly once", got)
	}
}

func TestAdoptionClaimsServingOwnershipForThisDaemon(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{})
	owner, err := h.db.Serving(context.Background(), ws)

	// Assert
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner == nil || *owner != selfInstance {
		t.Fatalf("serving owner = %v, want this daemon", owner)
	}
}

func TestAdoptionDrainsTheHeldIntakeBeforePublishingViews(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	taken := h.order.Taken()
	drain, publish := indexOf(taken, "drain_intake"), indexOf(taken, "publish_views")
	if drain < 0 || publish < 0 || drain > publish {
		t.Fatalf("steps = %v, want the held intake drained before the fresh views", taken)
	}
}

// An adoption takes the durable feed rows the elder drew since this daemon's
// boot, before any watch of its own can deliver a row under one, and whether
// or not there is a shim to dial.
func TestAdoptionTakesTheEldersFeedRowsOnceItOwnsTheWorkspace(t *testing.T) {
	for _, tt := range []struct {
		name string
		lock sessionlock.State
		dial bool
	}{
		{name: "with its shim", lock: sessionlock.StateHeld, dial: true},
		{name: "with no shim", lock: sessionlock.StateFree},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var owner *ids.InstanceID
			var h *harness
			h = newHarness(t, func(d *Deps) {
				d.LockProbe = func(string) (sessionlock.State, error) { return tt.lock, nil }
				inner := d.TakeFeedRows
				d.TakeFeedRows = func(ws ids.WorkspaceID) {
					owner, _ = h.db.Serving(context.Background(), ws)
					inner(ws)
				}
			})
			ws, _ := h.workspace(t)

			// Act
			arm(t, h, ws, Participants{})

			// Assert
			taken := h.order.Taken()
			rows, adopt, publish := indexOf(taken, "take_feed_rows"), indexOf(taken, "adopt"), indexOf(taken, "publish_views")
			if rows < 0 || publish < rows || (adopt >= 0) != tt.dial || tt.dial && adopt < rows {
				t.Fatalf("steps = %v, want the feed rows taken before the shim is dialed and the views published", taken)
			}
			if owner == nil || *owner != selfInstance {
				t.Fatalf("owner as the rows were taken = %v, want this daemon", owner)
			}
		})
	}
}

// TestAdoptionClaimsServingBeforeDialingTheShim pins the arbitration order
// (invariant D): the incumbent's reclaim of an expired window and this
// adoption race for one released row, and only the side whose claim stood may
// dial the shim -- so the claim is taken first. It replaces the earlier pin
// of the opposite order, which let both daemons hold a client for one shim.
func TestAdoptionClaimsServingBeforeDialingTheShim(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	var ownerAtDial *ids.InstanceID
	h.fleet.onAdopt = func(adopted ids.WorkspaceID) {
		owner, err := h.db.Serving(context.Background(), adopted)
		if err != nil {
			t.Errorf("Serving: %v", err)
		}
		ownerAtDial = owner
	}

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if ownerAtDial == nil || *ownerAtDial != selfInstance {
		t.Fatalf("serving owner when the shim was dialed = %v, want this daemon's claim already standing", ownerAtDial)
	}
}

// servingBlindDB answers every serving read as released, so an adoption
// passes its wait for the incumbent's release while the row itself names the
// incumbent: the instant between that wait and the claim, frozen.
type servingBlindDB struct{ State }

func (servingBlindDB) Serving(context.Context, ids.WorkspaceID) (*ids.InstanceID, error) {
	return nil, nil
}

func (servingBlindDB) ServingOf(_ context.Context, workspaces []ids.WorkspaceID) (map[ids.WorkspaceID]*ids.InstanceID, error) {
	out := make(map[ids.WorkspaceID]*ids.InstanceID, len(workspaces))
	for _, ws := range workspaces {
		out[ws] = nil
	}
	return out, nil
}

func TestAnAdoptionTheIncumbentTookBackDialsNothing(t *testing.T) {
	// Arrange: the incumbent took the workspace back after the adoption saw
	// it released.
	h := newHarness(t, func(d *Deps) { d.DB = servingBlindDB{State: d.DB} })
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, previousInstance); err != nil {
		t.Fatalf("ClaimServing(incumbent): %v", err)
	}

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want no dial of a shim the incumbent took back", got)
	}
	if got := h.Drained(); len(got) != 0 {
		t.Fatalf("drained = %v, want the incumbent's hold left to the incumbent", got)
	}
	if !loggedError(h.log, opAdopt, "the incumbent took the workspace back") {
		t.Fatalf("records = %+v, want the lost claim at ERROR", h.log.Records())
	}
}

// claimFailingDB fails every unowned-serving claim with one error, leaving the
// rest of the store as it is.
type claimFailingDB struct {
	State
	err error
}

func (d claimFailingDB) ClaimUnownedServing(context.Context, ids.WorkspaceID, ids.InstanceID) (sessionstate.ServingClaim, error) {
	return sessionstate.ServingClaim{}, d.err
}

func TestAnAdoptionWhoseServingClaimFailsDialsNothing(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) { d.DB = claimFailingDB{State: d.DB, err: errFake} })
	ws, _ := h.workspace(t)
	releaseServing(t, h, ws)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want no dial of a shim whose row was never claimed", got)
	}
	if got := h.Drained(); len(got) != 0 {
		t.Fatalf("drained = %v, want no intake drained for an unclaimed workspace", got)
	}
	if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner != nil {
		t.Fatalf("Serving = %v, %v, want the row still unowned", owner, err)
	}
	if !loggedError(h.log, opAdopt, "could not claim serving ownership") {
		t.Fatalf("records = %+v, want the failed claim at ERROR", h.log.Records())
	}
}

func TestAnAdoptionWhoseShimWillNotAnswerStillDrainsTheIntake(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.fleet.adoptErr[ws] = errFake

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.Drained(); len(got) != 1 || got[0] != ws {
		t.Fatalf("drained = %v, want the claimed workspace's hold drained though its shim did not answer", got)
	}
}

func TestDaemonAddrIsWrittenOnlyWhenEveryWorkspaceIsOwned(t *testing.T) {
	// Arrange: the incumbent still holds the second workspace's serving row,
	// so the daemon's own adoption of it waits on the release.
	h := newHarness(t)
	first, _ := h.workspace(t)
	second, _ := h.workspace(t)
	firstRecord, _ := h.db.Workspace(context.Background(), first)
	secondRecord, _ := h.db.Workspace(context.Background(), second)
	const outgoing = previousInstance
	if err := h.c.writeManifest(context.Background(), Manifest{
		Daemon: outgoing, WrittenAt: instant,
		Sessions: []ManifestSession{
			{Workspace: first, Dir: firstRecord.Dir, Intent: IntentPreserve, ExpectedHost: true},
			{Workspace: second, Dir: secondRecord.Dir, Intent: IntentPreserve, ExpectedHost: true},
		},
	}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}
	if err := h.db.ClaimServing(context.Background(), second, outgoing); err != nil {
		t.Fatalf("ClaimServing(second): %v", err)
	}
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}

	// Act
	if err := h.c.AdoptHost(context.Background(), first); err != nil {
		t.Fatalf("AdoptHost(first): %v", err)
	}
	h.mu.Lock()
	afterFirst := h.addrWrites
	h.mu.Unlock()
	awaitRecord(t, h, opAdopt, "waiting for the incumbent to release serving ownership at freeness")
	if err := h.db.ReleaseServing(context.Background(), second, outgoing); err != nil {
		t.Fatalf("ReleaseServing(second): %v", err)
	}
	if err := h.c.AdoptHost(context.Background(), second); err != nil {
		t.Fatalf("AdoptHost(second): %v", err)
	}
	// The call is answered at ownership; daemon.addr is the adoption's tail.
	h.awaitAdoptionEnded(t, second)
	h.mu.Lock()
	afterSecond := h.addrWrites
	h.mu.Unlock()

	// Assert
	if afterFirst != 0 {
		t.Fatalf("daemon.addr writes after the first adoption = %d, want none", afterFirst)
	}
	if afterSecond != 1 {
		t.Fatalf("daemon.addr writes after the last adoption = %d, want 1", afterSecond)
	}
}

// TestAdoptionOfAFreeLockDialsNoShim pins the never-opened workspace: its lock
// is free because no process was ever spawned for it, so it transfers on its
// WSM facts alone. Dialing a shim that does not exist would fail the adoption
// of a workspace in no trouble at all, and the incumbent would then wait out an
// adoption window for it.
func TestAdoptionOfAFreeLockDialsNoShim(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, dir := h.workspace(t)
	h.setLock(dir, sessionlock.StateFree)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("shim adoptions = %v, want none: no process holds the lock", got)
	}
	if warns := levelRecords(records(h.log, opAdopt), "warn"); len(warns) != 0 {
		t.Fatalf("adoption warnings = %v, want none: a never-opened workspace is an ordinary transfer", warns)
	}
}

// TestAnAdoptionOfAParkedWorkspaceStandsDownItsInertSurvivor pins the inert
// shim a handover detaches for a workspace that runs nothing: its lock reads
// free, no bring-up reaches it, so the adoption stands it down rather than
// leaving it served by no daemon.
func TestAnAdoptionOfAParkedWorkspaceStandsDownItsInertSurvivor(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, dir := h.workspace(t)
	h.park(t, ws)
	h.setLock(dir, sessionlock.StateFree)
	h.fleet.mu.Lock()
	h.fleet.listening[ws] = true
	h.fleet.mu.Unlock()

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	held, stood := h.fleet.InertAdoptionsAndStandDowns()
	if !slices.Equal(held, []ids.WorkspaceID{ws}) || !slices.Equal(stood, []ids.WorkspaceID{ws}) {
		t.Fatalf("inert survivors held %v and stood down %v, want the workspace's both", held, stood)
	}
}

// TestAnAdoptionRecordsAnInertSurvivorItCouldNotStandDown pins the failure
// of the inert stand-down: the workspace's own loud error, naming the cause.
func TestAnAdoptionRecordsAnInertSurvivorItCouldNotStandDown(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, dir := h.workspace(t)
	h.park(t, ws)
	h.setLock(dir, sessionlock.StateFree)
	h.fleet.mu.Lock()
	h.fleet.listening[ws] = true
	h.fleet.inertErr[ws] = errFake
	h.fleet.mu.Unlock()

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	failed := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Level: "error", Operation: opOrphans, Message: "could not stand down the inert survivor of a workspace that runs nothing; it is left running"})
	if len(failed) != 1 || failed[0].Context[dlog.KeyWorkspaceID] != string(ws) || failed[0].Context["cause"] != errFake.Error() {
		t.Fatalf("stand-down failures recorded = %+v, want one naming the workspace and the cause", failed)
	}
	if _, stood := h.fleet.InertAdoptionsAndStandDowns(); len(stood) != 0 {
		t.Fatalf("stood down %v, want nothing stood down after the failure", stood)
	}
}

func TestAdoptionSurfacesAFailedShimAdoption(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.fleet.adoptErr[ws] = errFake
	arm(t, h, ws, Participants{Host: true})

	// Act
	err := h.c.AdoptHost(context.Background(), ws)

	// Assert
	if err == nil {
		t.Fatalf("AdoptHost succeeded with no shim to adopt")
	}
}

func TestExpectedParticipantsIsZeroForAWorkspaceWithNoTransfer(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	got := h.c.ExpectedParticipants(ws)

	// Assert
	if got != 0 {
		t.Fatalf("expected participants = %d, want none with no transfer announced", got)
	}
}

func TestRendezvousArmedNamesTheJoiningDaemonsArmedEntries(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, h *harness, ws ids.WorkspaceID)
		want    bool
	}{
		{name: "a workspace with no rendezvous is not armed", arrange: func(*testing.T, *harness, ids.WorkspaceID) {}},
		{name: "a rendezvous armed from the intent manifest is armed", arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
			holdAdoption(t, h)
			arm(t, h, ws, Participants{Host: true})
		}, want: true},
		{name: "the outgoing daemon's own entry is not armed", arrange: func(_ *testing.T, h *harness, ws ids.WorkspaceID) {
			h.c.mu.Lock()
			h.c.rendezvous[ws] = &entry{servedHere: true, expected: Participants{Host: true, Web: true}, run: newAdoptionRun()}
			h.c.mu.Unlock()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.workspace(t)
			tc.arrange(t, h, ws)

			// Act
			got := h.c.RendezvousArmed(ws)

			// Assert
			if got != tc.want {
				t.Fatalf("RendezvousArmed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestASecondManifestReadDoesNotReArmAnAdoptedRendezvous(t *testing.T) {
	// Arrange — one host participant adopts the workspace, then the joining
	// daemon reads the same stand-down manifest again, as its awaiting poll
	// does when the manifest was already on disk.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true})
	if err := h.c.AdoptHost(context.Background(), ws); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}

	// Act
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join (second manifest read): %v", err)
	}

	// Assert — a recovered page's own boot adopt succeeds at once against the
	// workspace that is already adopted.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.c.AdoptWeb(ctx, ws); err != nil {
		t.Fatalf("AdoptWeb after a second manifest read = %v, want the adopted workspace to succeed at once", err)
	}
}

func TestASecondManifestReadKeepsAPartialRendezvousLedger(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true, Web: true})
	h.c.mu.Lock()
	first := h.c.rendezvous[ws]
	first.hostCalled = true
	h.c.mu.Unlock()

	// Act
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join (second manifest read): %v", err)
	}

	// Assert
	h.c.mu.Lock()
	again := h.c.rendezvous[ws]
	h.c.mu.Unlock()
	if again != first || !again.hostCalled {
		t.Fatalf("rendezvous entry was re-armed (same=%v, host_called=%v), want the ledger kept", again == first, again.hostCalled)
	}
}

// writeHeadlessManifest lays down an intent manifest naming workspaces that
// nobody holds the streams of, WITHOUT joining from it.
func writeHeadlessManifest(t *testing.T, h *harness, workspaces ...ids.WorkspaceID) {
	t.Helper()
	sessions := make([]ManifestSession, 0, len(workspaces))
	for _, ws := range workspaces {
		record, err := h.db.Workspace(context.Background(), ws)
		if err != nil {
			t.Fatalf("Workspace: %v", err)
		}
		sessions = append(sessions, ManifestSession{
			Workspace: ws, Dir: record.Dir, ShimPID: 4242,
			VendorSessionID: "vendor-1", Intent: IntentPreserve,
		})
	}
	if err := h.c.writeManifest(context.Background(), Manifest{
		Daemon:    previousInstance,
		Successor: "127.0.0.1:7788",
		WrittenAt: instant,
		Sessions:  sessions,
	}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}
}

// TestHeadlessWorkspaceArmedByAnEarlierReadIsStillAdopted pins the case that
// stalled a handover: a participant's own adopt call re-reads the manifest and
// arms every session in it, so the joining poll that follows adds nothing. A
// headless workspace has NO participant to adopt it, so if the join skipped
// what it did not itself arm, nobody ever adopted it and the outgoing daemon
// waited out the entire adoption window.
func TestHeadlessWorkspaceArmedByAnEarlierReadIsStillAdopted(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHeadlessManifest(t, h, ws)
	if err := h.c.armFromManifest(); err != nil {
		t.Fatalf("armFromManifest: %v", err)
	}

	// Act
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 1 || got[0] != ws {
		t.Fatalf("adoptions = %v, want the headless workspace adopted despite the earlier arming", got)
	}
}

// TestHeadlessWorkspaceIsAdoptedOnceAcrossTwoReads pins the other side: the
// manifest is read more than once by design, and each read must not re-adopt
// what an earlier one already took.
func TestHeadlessWorkspaceIsAdoptedOnceAcrossTwoReads(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHeadlessManifest(t, h, ws)
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}

	// Act
	if _, err := h.c.joinFromManifest(context.Background()); err != nil {
		t.Fatalf("joinFromManifest: %v", err)
	}

	// Assert
	if got := h.fleet.Adoptions(); len(got) != 1 {
		t.Fatalf("adoptions = %v, want exactly one across the two manifest reads", got)
	}
}

// TestEveryHeadlessAdoptionRunsWhileAnotherIsUnfinished pins the line that
// cost a deploy two take-backs (2026-11-14 16:10): headless workspaces were
// adopted one after another, so one adoption still waiting held every
// headless workspace behind it until their 30s adoption windows expired.
// Each adoption here blocks until released, so only adoptions that run side
// by side can all begin.
func TestEveryHeadlessAdoptionRunsWhileAnotherIsUnfinished(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	began := make(chan ids.WorkspaceID, 2)
	h := newHarness(t, func(d *Deps) {
		inner := d.PublishViews
		d.PublishViews = func(ctx context.Context, ws ids.WorkspaceID) error {
			began <- ws
			<-release
			return inner(ctx, ws)
		}
	})
	first, _ := h.workspace(t)
	second, _ := h.workspace(t)
	writeHeadlessManifest(t, h, first, second)
	joined := make(chan error, 1)

	// Act
	go func() { joined <- h.c.Join(context.Background()) }()

	// Assert
	seen := map[ids.WorkspaceID]bool{}
	for len(seen) < 2 {
		select {
		case ws := <-began:
			seen[ws] = true
		case err := <-joined:
			t.Fatalf("Join returned %v before every headless adoption began", err)
		case <-time.After(10 * time.Second):
			t.Fatalf("adoptions begun = %v, want both headless workspaces adopting while neither has finished", seen)
		}
	}
	select {
	case err := <-joined:
		t.Fatalf("Join returned %v while its headless adoptions were unfinished, want it to wait for them", err)
	default:
	}
	close(release)
	select {
	case err := <-joined:
		if err != nil {
			t.Fatalf("Join: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("Join never returned once its headless adoptions were released")
	}
	if got := h.fleet.Adoptions(); len(got) != 2 {
		t.Fatalf("adoptions = %v, want both headless workspaces adopted", got)
	}
}

// ---------------------------------------------------------------------------
// A headless adopt that FAILS is retried.
// ---------------------------------------------------------------------------

// setAdoptErr makes the fleet's next Adopt of WS fail with ERR, or succeed when
// ERR is nil. It lives here rather than in the shared harness because the retry
// is the only thing that turns an adopt failure on and off mid-test.
func setAdoptErr(f *fakeFleet, ws ids.WorkspaceID, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.adoptErr, ws)
		return
	}
	f.adoptErr[ws] = err
}

// harnessSignallingAdoptions is a harness that announces every completed
// adoption on ADOPTED.
//
// PUBLISHVIEWS IS THE COMPLETION EDGE. It is the last thing `adopt` does before
// it marks the workspace owned, so a test synchronizes on it rather than
// polling the fleet's adoption list.
func harnessSignallingAdoptions(t *testing.T, adopted chan<- ids.WorkspaceID) *harness {
	t.Helper()
	return newHarness(t, func(d *Deps) {
		inner := d.PublishViews
		d.PublishViews = func(ctx context.Context, published ids.WorkspaceID) error {
			err := inner(ctx, published)
			adopted <- published
			return err
		}
	})
}

// TestHeadlessAdoptFailureIsRetriedUntilItAdopts is the defect this retry
// exists for.
//
// A headless workspace has no participant whose own adopt call would come
// round, `awaitManifest` stops the moment a manifest is read, and
// `armFromManifest` arms without adopting — so before this retry a SINGLE
// transient failure stranded the workspace on the incumbent, which then waited
// out its whole 30s adoption window. Observed as a handover that took 32s and
// 42s under load against ~2s healthy.
func TestHeadlessAdoptFailureIsRetriedUntilItAdopts(t *testing.T) {
	// Arrange: the first adopt fails; the workspace is otherwise ordinary.
	adopted := make(chan ids.WorkspaceID, 4)
	h := harnessSignallingAdoptions(t, adopted)
	ws, _ := h.workspace(t)
	setAdoptErr(h.fleet, ws, errors.New("the shim was not reachable yet"))
	writeHeadlessManifest(t, h, ws)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Act: the join adopts nothing, and the retry window opens.
	if err := h.c.Join(ctx); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if got := h.fleet.Adoptions(); len(got) != 0 {
		t.Fatalf("adoptions = %v, want none while the adopt is failing", got)
	}
	h.clock.AwaitAsked(adoptRetryInitial)
	setAdoptErr(h.fleet, ws, nil)
	h.clock.Advance(adoptRetryInitial)

	// Assert
	select {
	case got := <-adopted:
		if got != ws {
			t.Fatalf("the retry adopted %q, want the headless workspace %q", got, ws)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the headless workspace was never adopted on a retry")
	}
}

// TestHeadlessAdoptRetryBacksOffWhileItKeepsFailing pins the cadence: a
// workspace that will never adopt must not turn the adoption window into a
// retry-per-millisecond log flood, so each failure doubles the wait.
func TestHeadlessAdoptRetryBacksOffWhileItKeepsFailing(t *testing.T) {
	// Arrange: an adopt that never succeeds.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	setAdoptErr(h.fleet, ws, errors.New("the shim is gone"))
	writeHeadlessManifest(t, h, ws)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Act
	if err := h.c.Join(ctx); err != nil {
		t.Fatalf("Join: %v", err)
	}
	h.clock.AwaitAsked(adoptRetryInitial)
	h.clock.Advance(adoptRetryInitial)

	// Assert: the second window is twice the first.
	h.clock.AwaitAsked(2 * adoptRetryInitial)
}

// TestReclaimArmedRefusesAWorkspaceAnotherAdopterHolds is why the retry can
// never adopt behind somebody else: it re-claims before every attempt, and the
// claim is one-at-a-time.
func TestReclaimArmedRefusesAWorkspaceAnotherAdopterHolds(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHeadlessManifest(t, h, ws)
	if err := h.c.armFromManifest(); err != nil {
		t.Fatalf("armFromManifest: %v", err)
	}
	if claimed := h.c.claimArmed(); len(claimed) != 1 || claimed[0] != ws {
		t.Fatalf("claimArmed = %v, want the armed headless workspace", claimed)
	}

	// Act
	got := h.c.reclaimArmed(ws)

	// Assert
	if got {
		t.Fatalf("reclaimArmed took a claim another adopter already holds")
	}
}

// TestReclaimArmedRefusesAnAlreadyAdoptedWorkspace pins the other stand-down
// edge: a released claim on a workspace that has since adopted must not be
// taken again.
func TestReclaimArmedRefusesAnAlreadyAdoptedWorkspace(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHeadlessManifest(t, h, ws)
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if got := h.fleet.Adoptions(); len(got) != 1 {
		t.Fatalf("adoptions = %v, want the headless workspace adopted at boot", got)
	}
	h.c.releaseAdoption(ws)

	// Act
	got := h.c.reclaimArmed(ws)

	// Assert
	if got {
		t.Fatalf("reclaimArmed took a claim on a workspace that has already adopted")
	}
}

// TestAnAdoptionOutLivesTheCallerThatCompletedIt pins the one edge that cost
// the handover its whole adoption window: the participant whose call satisfied
// the rendezvous gives up MID-ADOPTION, and the takeover must finish anyway.
//
// Emacs's adopt is an ordinary unary call under a 10s client timeout while the
// steps of `adopt' are writes against a SQLite handle the outgoing daemon is
// still writing; on a loaded box the client expires first. Run on the caller's
// own context, the adoption then stopped half-done and settled the rendezvous
// failed, and nothing anywhere tried again -- so the incumbent waited out its
// full 30s window before exiting, which is the promotion Emacs never made.
func TestAnAdoptionOutLivesTheCallerThatCompletedIt(t *testing.T) {
	// Arrange: an adoption that is INSIDE its drain step when the caller
	// gives up, and that reports the context it was actually handed.
	entered := make(chan struct{})
	release := make(chan struct{})
	var seen error
	h := newHarness(t, func(deps *Deps) {
		deps.DrainIntake = func(ctx context.Context, _ ids.WorkspaceID, _ *ids.LeaseID) error {
			close(entered)
			<-release
			seen = ctx.Err()
			return ctx.Err()
		}
	})
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)

	// Act: the caller gives up mid-adoption; a later call waits on the same
	// adoption the daemon is still running.
	go func() { done <- h.c.AdoptHost(ctx, ws) }()
	<-entered
	cancel()
	gaveUp := <-done
	close(release)
	err := h.c.AdoptHost(context.Background(), ws)

	// Assert
	if !errors.Is(gaveUp, ErrNotYetAdopted) {
		t.Fatalf("the cancelled AdoptHost = %v, want not_yet_adopted for the caller that gave up", gaveUp)
	}
	if err != nil {
		t.Fatalf("AdoptHost = %v, want the adoption to complete after the first caller gave up", err)
	}
	if seen != nil {
		t.Fatalf("the adoption ran under a context the caller cancelled (%v), want one it cannot cancel", seen)
	}
	if got := h.publishedWorkspaces(); len(got) != 1 || got[0] != ws {
		t.Fatalf("published views = %v, want the adoption to have finished for %q", got, ws)
	}
}

// TestAnAdoptCallThatArrivesBeforeTheManifestWaitsForTheArm is the ordering
// the shutdown announcement makes reachable: `Handover` announces the
// successor's address FIRST and writes the intent manifest afterwards
// (handover.go, `ShutdownAnnounced` then `writeManifest`), so a participant
// that dials the announced address at once can reach a successor that has been
// told nothing yet. The call is HELD for the arm, the way adoption is held for
// the incumbent's serving release one step later — not refused.
func TestAnAdoptCallThatArrivesBeforeTheManifestWaitsForTheArm(t *testing.T) {
	// Arrange: a successor in joining mode whose incumbent has announced but
	// has not written the manifest yet.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}

	// Act: the host participant adopts on the address it was just handed.
	done := make(chan error, 1)
	go func() { done <- h.c.AdoptHost(context.Background(), ws) }()

	// Assert: the call is held for the arm rather than answered.
	awaitRecord(t, h, opAdoptHost, "no intent manifest yet; holding this adopt call until the incumbent writes one")
	select {
	case err := <-done:
		t.Fatalf("AdoptHost answered %v before the incumbent armed the rendezvous, want the call held for the arm", err)
	default:
	}

	// Act: the incumbent's manifest lands, which the held call is watching
	// for.
	writeHandoverManifest(t, h, ws, Participants{Host: true})

	// Assert: the held call completes the rendezvous and adopts.
	if err := <-done; err != nil {
		t.Fatalf("AdoptHost after the manifest arrived = %v, want success", err)
	}
	if got := h.fleet.Adoptions(); len(got) != 1 || got[0] != ws {
		t.Fatalf("adoptions = %v, want %q adopted once the manifest armed it", got, ws)
	}
}

// TestAnAdoptCallPastTheAdoptionWindowIsStillRefused is the other side of the
// same bound: the wait is the handover's own AdoptionWindow, and a manifest
// that never arrives still answers no_transfer_announced.
func TestAnAdoptCallPastTheAdoptionWindowIsStillRefused(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}
	var once sync.Once
	bounded := make(chan struct{})
	h.clock.ElapseWhen(func(d time.Duration) bool {
		if d == adoptionWindow {
			once.Do(func() { close(bounded) })
		}
		return false
	})

	// Act
	done := make(chan error, 1)
	go func() { done <- h.c.AdoptHost(context.Background(), ws) }()
	select {
	case err := <-done:
		t.Fatalf("AdoptHost answered %v before its bound was armed, want the call held", err)
	case <-bounded:
	}
	h.clock.Advance(adoptionWindow)

	// Assert
	if err := <-done; !errors.Is(err, ErrNoTransferAnnounced) {
		t.Fatalf("AdoptHost after the adoption window = %v, want no_transfer_announced", err)
	}
}

// TestAnAdoptCallForAWorkspaceAnArrivedManifestDoesNotNameIsRefusedAtOnce
// keeps the wait from swallowing the ordinary answer: once the manifest is in
// hand the transfer set is known, so a workspace it does not name is refused
// immediately rather than held for a bound.
func TestAnAdoptCallForAWorkspaceAnArrivedManifestDoesNotNameIsRefusedAtOnce(t *testing.T) {
	// Arrange: the manifest arrived and names a DIFFERENT workspace.
	h := newHarness(t)
	transferred, _ := h.workspace(t)
	untouched, _ := h.workspace(t)
	arm(t, h, transferred, Participants{Host: true})

	// Act
	err := h.c.AdoptWeb(context.Background(), untouched)

	// Assert
	if !errors.Is(err, ErrNoTransferAnnounced) {
		t.Fatalf("AdoptWeb answered %v, want no_transfer_announced", err)
	}
	for _, waited := range h.clock.Asked() {
		if waited == adoptionWindow {
			t.Fatalf("the refusal armed the %s adoption window, want it answered at once", adoptionWindow)
		}
	}
}

// addrWritesSoFar answers how many times daemon.addr was written.
func (h *harness) addrWritesSoFar() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.addrWrites
}

// recordWithMessage reports whether OPERATION recorded MESSAGE at LEVEL.
func recordWithMessage(h *harness, operation, level, message string) bool {
	_, ok := dlog.FindRecord(records(h.log, operation), dlog.RecordQuery{Level: level, Message: message})
	return ok
}

// TestTheAdvertiseRetryEndsWithTheDaemonsLifetime pins that the retry is not
// a goroutine that outlives the daemon's serving lifetime.
func TestTheAdvertiseRetryEndsWithTheDaemonsLifetime(t *testing.T) {
	// Arrange: the incumbent never lets go.
	h := newHarness(t)
	lifetime, end := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.retryAdvertise(lifetime, nil)
	}()
	h.clock.AwaitAsked(advertiseRefusedBound)

	// Act
	end()

	// Assert: the retry returns, writing nothing and recording no ERROR.
	<-done
	if h.addrWritesSoFar() != 0 {
		t.Fatalf("daemon.addr writes = %d, want none", h.addrWritesSoFar())
	}
	if got := len(levelRecords(records(h.log, opAdopt), "error")); got != 0 {
		t.Fatalf("ERROR records = %d, want none for a lifetime that ended", got)
	}
}

func TestTheAdvertiseRetryWritesOnceTheClaimIsReleased(t *testing.T) {
	// Arrange
	h := newHarness(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.retryAdvertise(context.Background(), nil)
	}()
	h.clock.AwaitAsked(advertiseRefusedBound)

	// Act
	h.incumbentExits()

	// Assert
	<-done
	<-h.c.tookOverSignal()
	if h.addrWritesSoFar() != 1 {
		t.Fatalf("daemon.addr writes = %d, want 1", h.addrWritesSoFar())
	}
}

func TestAClaimHeldPastItsBoundIsReportedOnceAndStillAwaited(t *testing.T) {
	// Arrange
	h := newHarness(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.retryAdvertise(context.Background(), nil)
	}()
	h.clock.AwaitAsked(advertiseRefusedBound)

	// Act: the bound passes, then the incumbent exits.
	h.clock.Advance(advertiseRefusedBound)
	awaitRecord(t, h, opAdopt, "the boot claim is still held long after the outgoing daemon should have exited; still waiting")
	h.incumbentExits()

	// Assert
	<-done
	if got := len(levelRecords(records(h.log, opAdopt), "error")); got != 1 {
		t.Fatalf("ERROR records = %d, want the held claim reported once", got)
	}
	if h.addrWritesSoFar() != 1 {
		t.Fatalf("daemon.addr writes = %d, want 1 once the claim was released", h.addrWritesSoFar())
	}
}

func TestAClaimThatCannotBeAwaitedIsAnErrorAndWritesNothing(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.claimErr = errors.New("open the boot lock: no such directory")
	h.incumbentExits()

	// Act
	h.c.retryAdvertise(context.Background(), nil)

	// Assert
	if h.addrWritesSoFar() != 0 {
		t.Fatalf("daemon.addr writes = %d, want none", h.addrWritesSoFar())
	}
	if !recordWithMessage(h, opAdopt, "error", "the boot claim could not be awaited; daemon.addr is not written") {
		t.Fatalf("records = %+v, want the failed wait at ERROR", records(h.log, opAdopt))
	}
}

func TestAWriteThatFailsUnderTheHeldClaimIsAnError(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.WriteDaemonAddr = func(context.Context) error { return errors.New("the state root is gone") }
	})
	h.incumbentExits()

	// Act
	h.c.retryAdvertise(context.Background(), nil)

	// Assert
	if !recordWithMessage(h, opAdopt, "error", "daemon.addr could not be written under the held boot claim") {
		t.Fatalf("records = %+v, want the failed write at ERROR", records(h.log, opAdopt))
	}
}

// TestAdvertiseDoesNotRetryAFailureThatIsNotAHeldClaim pins the first
// attempt's own refusal: nothing is armed and the failure is an ERROR.
func TestAdvertiseDoesNotRetryAFailureThatIsNotAHeldClaim(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.WriteDaemonAddr = func(context.Context) error { return errors.New("the state root is gone") }
	})

	// Act
	h.c.advertise(context.Background(), nil)

	// Assert
	if waits := h.clock.Asked(); len(waits) != 0 {
		t.Fatalf("waits armed = %v, want none for a failure that is not a held claim", waits)
	}
	if got := len(levelRecords(records(h.log, opAdopt), "error")); got != 1 {
		t.Fatalf("ERROR records = %d, want 1", got)
	}
}

// A DAEMON BESIDE AN OLDER ONE HOLDS THE BOOT CLAIM FROM ITS START, so an
// adoption that finished during its boot would write daemon.addr before it can
// serve what it announces.
func TestADaemonBesideAnOlderOneDoesNotAdvertiseFromAnAdoption(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) { d.Beside = true })

	// Act
	h.c.advertise(context.Background(), nil)

	// Assert
	if got := h.addrWritesSoFar(); got != 0 {
		t.Fatalf("daemon.addr written %d times, want none before its own takeover", got)
	}
	if !hasRecord(h, opAdopt, "debug", "every workspace handed here is owned; this daemon's own takeover writes daemon.addr") {
		t.Fatalf("records = %+v, want why nothing was written", records(h.log, opAdopt))
	}
}

// TestADaemonStandingDownRecordsThatItPublishedNothing pins the incident of
// 2026-11-22: a successor whose adoption finished after it began standing
// down logged "wrote daemon.addr". Its claim refuses (ErrDeparted), and each
// write site records that refusal once at INFO, naming this daemon's address,
// with no "wrote" record, no ERROR and no retry. A take the stopped shared
// accept refused (the shutdown's stop landing between the departed check and
// the take) answers ErrDeparted too, and is the same one record.
func TestADaemonStandingDownRecordsThatItPublishedNothing(t *testing.T) {
	departed := fmt.Errorf("publish daemon.addr: %w", daemonaddr.ErrDeparted)
	// stoppedTake is sharedTake.take's refusal; server.ErrSharedStopped
	// stands in as a plain error, since server imports this package.
	stoppedTake := fmt.Errorf("add the shared listener: %w: %w", daemonaddr.ErrDeparted, errors.New("the shared listener was stopped, so this daemon accepts on it no more"))
	advertise := func(h *harness) { h.c.advertise(context.Background(), nil) }
	underClaim := func(h *harness) {
		h.incumbentExits()
		h.c.retryAdvertise(context.Background(), nil)
	}
	tests := []struct {
		name     string
		writeErr error
		act      func(h *harness)
		// armsNoWait: the advertise arms no retry; retryAdvertise arms its own
		// held-claim bound before the claim arrives, whatever follows.
		armsNoWait bool
	}{
		{name: "the adoption's advertise", writeErr: departed, act: advertise, armsNoWait: true},
		{name: "the write under the held boot claim", writeErr: departed, act: underClaim},
		{name: "the adoption's advertise refused by the stopped shared accept", writeErr: stoppedTake, act: advertise, armsNoWait: true},
		{name: "the write under the held boot claim refused by the stopped shared accept", writeErr: stoppedTake, act: underClaim},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) {
				d.WriteDaemonAddr = func(context.Context) error { return tt.writeErr }
			})

			// Act
			tt.act(h)

			// Assert
			got := dlog.FilterRecords(records(h.log, opAdopt), dlog.RecordQuery{Level: "info", Message: "daemon.addr was not published: this daemon is standing down"})
			if len(got) != 1 {
				t.Fatalf("standing-down records = %d, want 1; records %+v", len(got), records(h.log, opAdopt))
			}
			if got[0].Context["address"] != "127.0.0.1:7777" {
				t.Fatalf("address = %v, want this daemon's own", got[0].Context["address"])
			}
			for _, wrote := range []string{"every workspace is owned; wrote daemon.addr", "the incumbent exited; wrote daemon.addr"} {
				if recordWithMessage(h, opAdopt, "", wrote) {
					t.Fatalf("recorded %q for a daemon that published nothing", wrote)
				}
			}
			if errs := levelRecords(records(h.log, opAdopt), "error"); len(errs) != 0 {
				t.Fatalf("ERROR records = %+v, want none for an expected refusal", errs)
			}
			if waits := h.clock.Asked(); tt.armsNoWait && len(waits) != 0 {
				t.Fatalf("waits armed = %v, want no retry", waits)
			}
		})
	}
}

// joinedWithOneOfTwo is a successor that joined with a manifest naming only
// FIRST: SECOND is registered but was never handed over (a closed workspace).
func joinedWithOneOfTwo(t *testing.T, h *harness) (first, second ids.WorkspaceID) {
	t.Helper()
	return joinedWithOneOfTwoServedBy(t, h, selfInstance)
}

// previousInstance is the outgoing daemon joinedWithOneOfTwo's manifest names.
const previousInstance = ids.InstanceID("daemon-outgoing-previous")

// joinedWithOneOfTwoServedBy is joinedWithOneOfTwo with FIRST's serving row
// held by SERVER at the join. Held by previousInstance, the daemon's own
// adoption of FIRST waits for that daemon's release, so FIRST stays not yet
// adopted for as long as the outgoing daemon serves it.
func joinedWithOneOfTwoServedBy(t *testing.T, h *harness, server ids.InstanceID) (first, second ids.WorkspaceID) {
	t.Helper()
	return joinedWithOneOfTwoArranged(t, h, func(first, _ ids.WorkspaceID) {
		if server == selfInstance {
			return
		}
		if err := h.db.ClaimServing(context.Background(), first, server); err != nil {
			t.Fatalf("ClaimServing: %v", err)
		}
	})
}

// joinedWithOneOfTwoArranged is joinedWithOneOfTwo with ARRANGE run on both
// workspaces once they are registered and before the join, so what the
// join's own adoption of FIRST meets (its serving row, a publication that
// fails or holds) is in place before that adoption starts.
func joinedWithOneOfTwoArranged(t *testing.T, h *harness, arrange func(first, second ids.WorkspaceID)) (first, second ids.WorkspaceID) {
	t.Helper()
	first, _ = h.workspace(t)
	second, _ = h.workspace(t)
	arrange(first, second)
	firstRecord, _ := h.db.Workspace(context.Background(), first)
	if err := h.c.writeManifest(context.Background(), Manifest{
		Daemon: previousInstance, WrittenAt: instant,
		Sessions: []ManifestSession{
			{Workspace: first, Dir: firstRecord.Dir, Intent: IntentPreserve, ExpectedHost: true},
		},
	}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}
	if err := h.c.Join(context.Background()); err != nil {
		t.Fatalf("Join: %v", err)
	}
	return first, second
}

func TestAWorkspaceNeverHandedOverIsNotYetAdoptedWhileTheOutgoingDaemonLives(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.WriteDaemonAddr = func(context.Context) error { return daemonaddr.ErrClaimed }
	})
	_, second := joinedWithOneOfTwo(t, h)

	// Act
	standing := h.c.Standing(second)

	// Assert
	if standing != StandingNotYetAdopted {
		t.Fatalf("standing = %v, want not_yet_adopted while another daemon may still serve it", standing)
	}
}

func TestAWorkspaceNeverHandedOverIsOwnedOnceTheSuccessorAdvertises(t *testing.T) {
	// Arrange
	h := newHarness(t)
	first, second := joinedWithOneOfTwo(t, h)

	// Act: the one handed-over workspace is adopted, which advertises (the
	// adoption's tail, after the call is answered at ownership).
	if err := h.c.AdoptHost(context.Background(), first); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}
	h.awaitAdoptionEnded(t, first)

	// Assert
	if standing := h.c.Standing(second); standing != StandingOwned {
		t.Fatalf("standing = %v, want owned: no other daemon is left to serve it", standing)
	}
}

func TestTheSuccessorTakesOverOnceTheIncumbentLetsGoOfTheClaim(t *testing.T) {
	// Arrange: the claim is the incumbent's until it exits.
	h := newHarness(t)
	_, second := joinedWithOneOfTwo(t, h)
	if standing := h.c.Standing(second); standing != StandingNotYetAdopted {
		t.Fatalf("standing = %v before the exit, want not_yet_adopted", standing)
	}

	// Act: the incumbent exits; Join's own watcher is waiting on the claim.
	h.incumbentExits()
	<-h.c.tookOverSignal()

	// Assert
	if standing := h.c.Standing(second); standing != StandingOwned {
		t.Fatalf("standing = %v, want owned once daemon.addr was written", standing)
	}
}

func TestAWorkspaceWhoseHandoverNeverFinishedIsOwnedAfterTheTakeover(t *testing.T) {
	// Arrange: FIRST was being handed over, and nobody ever adopted it — its
	// participants never called (closed mid-handover).
	h := newHarness(t)
	first, _ := joinedWithOneOfTwo(t, h)

	// Act: the incumbent exits.
	h.incumbentExits()
	<-h.c.tookOverSignal()
	h.c.stragglerAdoptions.Wait()

	// Assert: it is this daemon's, never not_yet_adopted again.
	if standing := h.c.Standing(first); standing != StandingOwned {
		t.Fatalf("standing = %v, want the unfinished workspace owned after the takeover", standing)
	}
}

func TestAWorkspaceMidAdoptionAtTheTakeoverIsOwnedAtOnce(t *testing.T) {
	// Arrange: the join's own adoption of FIRST fails and ends, and a carry
	// look then claims FIRST for a headless adoption, which is still in
	// flight when the incumbent exits. The claim marks the rendezvous entry
	// alone: its adoption has not begun, so nothing else marks it yet, and a
	// straggler adoption started beside it would run on FIRST at once.
	h := newHarness(t)
	first, _ := joinedWithOneOfTwoArranged(t, h, func(first, _ ids.WorkspaceID) {
		h.publishErr[first] = errors.New("views refused")
	})
	h.awaitAdoptionEnded(t, first)
	h.c.mu.Lock()
	e := h.c.rendezvous[first]
	e.beginAdoption()
	run := e.run
	h.c.unlock()

	// Act
	h.c.adoptStragglers(lastdaemontest.Last(t, string(selfInstance)), &h.c.stragglerAdoptions, nil)
	// The claimed run ends as driveAdoption ends it, so the takeover's watch
	// of it ends too.
	h.c.mu.Lock()
	e.settle(errors.New("the claimed run failed"))
	e.adopting = false
	h.c.unlock()
	close(run.ended)
	h.c.stragglerAdoptions.Wait()

	// Assert
	if standing := h.c.Standing(first); standing != StandingOwned {
		t.Fatalf("standing = %v, want the workspace mid-adoption owned once the incumbent is gone", standing)
	}
	var said, startedBeside bool
	for _, rec := range levelRecords(records(h.log, opAdopt), "info") {
		switch rec.Message {
		case "workspaces still mid-adoption at the takeover are owned from now; their own adoptions finish them":
			said = true
		case "adopting the workspaces whose handover never finished":
			startedBeside = true
		}
	}
	if !said || startedBeside {
		t.Fatalf("adopt INFO records = %+v, want the mid-adoption ownership said and no straggler adoption started beside it", levelRecords(records(h.log, opAdopt), "info"))
	}
}

// midAdoptionAtTheTakeover joins with FIRST served by the outgoing daemon,
// so the join's own adoption of FIRST waits for its release, and takes over
// while it waits: the incumbent exits holding FIRST's serving row, and the
// takeover finds FIRST mid-adoption (it waits for no adoption short of its
// serving claim, awaitClaimedOwned). The takeover then releases the row the
// gone daemon left (releaseGoneServing), and the adoption goes on, its view
// publication answering PUBLISHERR.
func midAdoptionAtTheTakeover(t *testing.T, h *harness, publishErr error) (first ids.WorkspaceID) {
	t.Helper()
	first, _ = joinedWithOneOfTwoArranged(t, h, func(first, _ ids.WorkspaceID) {
		if err := h.db.ClaimServing(context.Background(), first, previousInstance); err != nil {
			t.Fatalf("ClaimServing: %v", err)
		}
		h.publishErr[first] = publishErr
	})
	h.incumbentExits()
	<-h.c.tookOverSignal()
	return first
}

// mergeAdopts counts the merge mover's takes of WS's merges.
func mergeAdopts(h *harness, ws ids.WorkspaceID) int {
	n := 0
	for _, call := range h.merges.called() {
		if call == "adopt "+string(ws) {
			n++
		}
	}
	return n
}

func TestAFailedMidAdoptionAtTheTakeoverStillHandsTheWorkspacesMerges(t *testing.T) {
	const watchedFailed = "a workspace mid-adoption at the takeover could not have its session adopted; it is served without one, and its merges are taken here"
	tests := []struct {
		name       string
		publishErr error
		wantFailed bool
	}{
		{name: "the run fails after the takeover, and the watch hands the merges", publishErr: errors.New("views refused"), wantFailed: true},
		{name: "the run adopts after the takeover, and hands the merges itself"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: FIRST's join-time adoption waits for the outgoing
			// daemon's serving release when the incumbent exits.
			h := newHarness(t)
			// Act: the takeover releases the row the gone daemon held, and the
			// run goes on to its end.
			first := midAdoptionAtTheTakeover(t, h, tc.publishErr)
			watched := hasRecord(h, opAdopt, "info", "workspaces still mid-adoption at the takeover are owned from now; their own adoptions finish them")
			startedBeside := hasRecord(h, opAdopt, "info", "adopting the workspaces whose handover never finished")
			h.c.stragglerAdoptions.Wait()

			// Assert
			if !watched || startedBeside {
				t.Fatalf("mid-adoption said %v, straggler adoption started %v; want the workspace watched mid-adoption and no adoption started beside it", watched, startedBeside)
			}
			if n := mergeAdopts(h, first); n != 1 {
				t.Fatalf("merge calls = %v, want the workspace's merges taken exactly once", h.merges.called())
			}
			if h.c.adoptionHandsMerges(first) {
				t.Fatal("adoptionHandsMerges = true once the watched run ended, want false")
			}
			if failed := hasRecord(h, opAdopt, "error", watchedFailed); failed != tc.wantFailed {
				t.Fatalf("watched run's failure recorded = %v, want %v; adopt ERROR records = %+v", failed, tc.wantFailed, levelRecords(records(h.log, opAdopt), "error"))
			}
		})
	}
}

func TestARetryAdoptingAfterTheTakeoversWatchTookTheMergesTakesNothing(t *testing.T) {
	// Arrange: FIRST's join-time adoption fails after the takeover, whose
	// watch takes its merges, and the failed adoption's retry waits on its
	// backoff.
	h := newHarness(t)
	first := midAdoptionAtTheTakeover(t, h, errors.New("views refused"))
	h.c.stragglerAdoptions.Wait()
	h.clock.AwaitAsked(adoptRetryInitial)
	h.mu.Lock()
	delete(h.publishErr, first)
	h.mu.Unlock()

	// Act: the retry runs, and adopts.
	h.clock.Advance(adoptRetryInitial)
	awaitRecord(t, h, opJoin, "adopted the workspace on a retry")

	// Assert
	if n := mergeAdopts(h, first); n != 1 {
		t.Fatalf("merge calls = %v, want the workspace's merges taken exactly once", h.merges.called())
	}
}

func TestTheTakeoverDoesNotWaitForEveryRendezvous(t *testing.T) {
	// Arrange: the one handed-over workspace is never adopted.
	h := newHarness(t)
	joinedWithOneOfTwo(t, h)

	// Act
	h.incumbentExits()
	<-h.c.tookOverSignal()
	h.c.stragglerAdoptions.Wait()

	// Assert: daemon.addr was written although no rendezvous completed.
	h.mu.Lock()
	writes := h.addrWrites
	h.mu.Unlock()
	if writes != 1 {
		t.Fatalf("daemon.addr writes = %d, want 1", writes)
	}
}

func TestTheSuccessorBouncesAnAdoptedShimOnAnOlderBuild(t *testing.T) {
	// Arrange: two live shims report their builds as they are attached — one
	// an older build, one the installed build — before either is adopted. The
	// outgoing daemon holds the stale one's serving row, so the join's own
	// adoption of it cannot own it before its report, and the report is judged
	// not this daemon's to bounce. The adoption judges the shim again before it
	// advertises, so before the takeover's sweep can.
	h := newHarness(t)
	stale, current := joinedWithOneOfTwoServedBy(t, h, previousInstance)
	h.fleet.live[current] = newFakeShim(4343, h.order)
	h.fleet.live[stale].Reap() // the old process exits when it is stood down
	h.c.ShimReported(stale, "0ldbu1ld")
	h.c.ShimReported(current, "installed-build")
	h.c.staleChecks.Wait()
	if taken := h.order.Taken(); indexOf(taken, "resume") >= 0 {
		t.Fatalf("steps before the adoption = %v, want nothing relaunched yet", taken)
	}
	if err := h.db.ReleaseServing(context.Background(), stale, previousInstance); err != nil {
		t.Fatalf("ReleaseServing(outgoing): %v", err)
	}

	// Act: adopting the handed-over workspace makes it this daemon's to bounce.
	if err := h.c.AdoptHost(context.Background(), stale); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}
	// The call is answered at ownership; the staleness judgement is the
	// adoption's tail.
	h.awaitAdoptionEnded(t, stale)
	h.registry.wait()

	// Assert
	if indexOf(h.order.Taken(), "resume") < 0 {
		t.Fatalf("steps = %v, want the stale shim relaunched onto the installed build", h.order.Taken())
	}
	// The takeover's sweep would bounce the shim too, so the relaunch alone
	// does not say the adoption judged it: the bounce's record does.
	bounced, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{
		Level: dlog.LevelInfo, Operation: opStaleness,
		Message: "the shim runs an older build than the installed one; bouncing it",
	})
	if !found || bounced.Context["judged_for"] != string(judgedForAdoption) {
		t.Fatalf("bounce record = %+v (found %v), want the bounce judged for the adoption", bounced, found)
	}
	h.fleet.mu.Lock()
	_, touched := h.fleet.prelaunched[current]
	h.fleet.mu.Unlock()
	if touched {
		t.Fatalf("the shim already on the installed build was prelaunched; it must be left alone")
	}
}

func TestAReportBeforeTheAdoptionIsNotActedOn(t *testing.T) {
	// Arrange: a joining successor hears a stale build from a shim it has not
	// adopted yet. The outgoing daemon holds the workspace's serving row, so
	// the join's own adoption of it waits on that release and cannot finish
	// before the report: on a row nobody holds, the adoption runs at the join
	// and may own the workspace first, making the report one after it.
	h := newHarness(t)
	stale, _ := joinedWithOneOfTwoServedBy(t, h, previousInstance)

	// Act
	h.c.ShimReported(stale, "0ldbu1ld")
	h.c.staleChecks.Wait()

	// Assert
	if got := h.c.Standing(stale); got != StandingNotYetAdopted {
		t.Fatalf("standing = %v, want not yet adopted: the report must come before the adoption", got)
	}
	if got := h.registry.Requests(); len(got) != 0 {
		t.Fatalf("requests = %+v, want no bounce before the adoption", got)
	}
}

func TestTheSuccessorChecksEveryLiveShimOnlyOnce(t *testing.T) {
	// Arrange
	h := newHarness(t)
	first, _ := joinedWithOneOfTwo(t, h)

	// Act: the takeover is announced twice (a retried advertise landing late).
	// The call is answered at ownership, and the first announcement (the
	// advertise, and the takeover it runs) is the adoption's tail, so it is
	// joined before the second is made.
	if err := h.c.AdoptHost(context.Background(), first); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}
	h.awaitAdoptionEnded(t, first)
	h.c.becomeIncumbent(nil)
	h.registry.wait()

	// Assert
	checks := 0
	for _, r := range records(h.log, opStaleness) {
		if r.Message == "judged every adopted shim against the installed build" {
			checks++
		}
	}
	if checks != 1 {
		t.Fatalf("fleet checks = %d, want exactly 1", checks)
	}
}

// awaitRecord waits, bounded, for a record the controller writes as it takes a
// decision, which is how a test knows a concurrent caller has reached it.
func awaitRecord(t *testing.T, h *harness, operation, message string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.log.Await(ctx, dlog.RecordQuery{Operation: operation, Message: message}); err != nil {
		t.Fatalf("no %s record %q was written: %v", operation, message, err)
	}
}

// TestALateCallerOfASatisfiedRendezvousDoesNotAdoptASecondTime is the forced
// interleaving the webapp layer's restart handover lost at random: the page's
// own AdoptWebWorkspace reaches the successor while the adoption the test's
// call started is still waiting on the serving release. Two adoptions ran,
// both drained the handover hold, and the second's release met "not found".
func TestALateCallerOfASatisfiedRendezvousDoesNotAdoptASecondTime(t *testing.T) {
	// Arrange: the first caller's adoption is parked on the serving latch.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	const outgoing = previousInstance
	if err := h.db.ClaimServing(context.Background(), ws, outgoing); err != nil {
		t.Fatalf("ClaimServing(outgoing): %v", err)
	}
	arm(t, h, ws, Participants{Web: true})
	first := make(chan error, 1)
	go func() { first <- h.c.AdoptWeb(context.Background(), ws) }()
	awaitRecord(t, h, opAdopt, "waiting for the incumbent to release serving ownership at freeness")

	// Act: a second web call arrives, then the incumbent lets go.
	second := make(chan error, 1)
	go func() { second <- h.c.AdoptWeb(context.Background(), ws) }()
	awaitRecord(t, h, opAdoptWeb, "a participant called; it waits for the daemon's adoption of the workspace")
	if err := h.db.ReleaseServing(context.Background(), ws, outgoing); err != nil {
		t.Fatalf("ReleaseServing(outgoing): %v", err)
	}

	// Assert.
	if err := <-first; err != nil {
		t.Fatalf("the first AdoptWeb = %v, want success", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("the second AdoptWeb = %v, want the first's success", err)
	}
	drains := 0
	for _, step := range h.order.Taken() {
		if step == "drain_intake" {
			drains++
		}
	}
	if drains != 1 {
		t.Fatalf("the held intake was drained %d time(s), want once", drains)
	}
}

// TestAFailedAdoptionMayBeRunAgainByALaterCaller: the latch forbids only a
// concurrent second run; a later call after a failure still runs the adoption.
func TestAFailedAdoptionMayBeRunAgainByALaterCaller(t *testing.T) {
	// Arrange: the first adoption fails dialing the shim.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.fleet.adoptErr[ws] = errFake
	arm(t, h, ws, Participants{Host: true})
	if err := h.c.AdoptHost(context.Background(), ws); err == nil {
		t.Fatal("precondition: the first adoption succeeded")
	}

	// THE LATCH IS PROVED BY A LATER CALLER RUNNING IT, not read at one
	// instant: the daemon's own retry may hold it again in between (the
	// read raced that retry in a loaded full run, 2026-11-15).
	h.fleet.mu.Lock()
	delete(h.fleet.adoptErr, ws)
	h.fleet.mu.Unlock()

	// Act.
	err := h.c.AdoptHost(context.Background(), ws)

	// Assert.
	if err != nil {
		t.Fatalf("a later caller could not run the adoption again after a failure: %v", err)
	}
}

// TestACallerBehindARerunAdoptionWaitsForTheRerunNotTheEarlierFailure pins the
// 2026-10-11 adopt storm: after a failed adoption, a later caller re-ran it,
// and every caller after THAT one waited on the FIRST run's completion channel,
// already closed, so each was answered the first run's failure at once instead
// of waiting for the run in flight -- and Emacs re-walked its adopt on every
// such answer.
func TestACallerBehindARerunAdoptionWaitsForTheRerunNotTheEarlierFailure(t *testing.T) {
	// Arrange: the first adoption fails; the re-run is parked mid-adoption.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.fleet.adoptErr[ws] = errFake
	arm(t, h, ws, Participants{Host: true})
	if err := h.c.AdoptHost(context.Background(), ws); err == nil {
		t.Fatal("precondition: the first adoption succeeded")
	}
	h.fleet.mu.Lock()
	delete(h.fleet.adoptErr, ws)
	h.fleet.mu.Unlock()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	h.fleet.onAdopt = func(ids.WorkspaceID) {
		entered <- struct{}{}
		<-release
	}
	rerun := make(chan error, 1)
	go func() { rerun <- h.c.AdoptHost(context.Background(), ws) }()
	<-entered

	// Act: a caller arrives while the re-run is in flight, then the re-run lands.
	behind := make(chan error, 1)
	go func() { behind <- h.c.AdoptHost(context.Background(), ws) }()
	awaitRecord(t, h, opAdoptHost, "a participant called; it waits for the daemon's adoption of the workspace")
	close(release)

	// Assert: both share the re-run's success.
	if err := <-rerun; err != nil {
		t.Fatalf("the re-run AdoptHost = %v, want success", err)
	}
	if err := <-behind; err != nil {
		t.Fatalf("the AdoptHost behind the re-run = %v, want the re-run's success, not the earlier failure", err)
	}
}

// TestAWaiterOnAFailedRunKeepsItsFailureThoughARerunBegins pins the 2026-11-12
// merge-gate race: a failed run's waiter woke, and before it read the outcome a
// retry began a re-run that cleared the entry's failure, so the waiter
// reported the failed run as a success. The waiter reads the run it waited on.
func TestAWaiterOnAFailedRunKeepsItsFailureThoughARerunBegins(t *testing.T) {
	// Arrange: a run fails, and a re-run begins before its waiter reads it.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHandoverManifest(t, h, ws, Participants{Host: true})
	if err := h.c.armFromManifest(); err != nil {
		t.Fatalf("armFromManifest: %v", err)
	}
	h.c.mu.Lock()
	e := h.c.rendezvous[ws]
	e.beginAdoption()
	failedRun := e.run
	e.settle(errFake)
	e.beginAdoption()
	h.c.unlock()

	// Act
	err := h.c.awaitRendezvous(context.Background(), e, failedRun, opAdoptHost, dlog.Context{dlog.KeyWorkspaceID: string(ws)})

	// Assert
	if !errors.Is(err, errFake) {
		t.Fatalf("awaitRendezvous = %v, want the failed run's own failure", err)
	}
}

// TestAParticipantIsAnsweredByWhetherTheFailedAttemptIsRetried pins what a
// participant hears of an adoption attempt that failed. The daemon retries an
// ordinary failure, so the caller is told not_yet_adopted (2026-12-23 13:54:02:
// two pages answered the bare failure closed their streams for good, half a
// second before the retry adopted both workspaces). A refused mid-work
// adoption and a workspace the incumbent took back keep their own answer.
func TestAParticipantIsAnsweredByWhetherTheFailedAttemptIsRetried(t *testing.T) {
	const told = "the adoption attempt this caller waited on failed; the daemon retries it, and the caller is told to ask again"
	tests := []struct {
		name        string
		failed      error
		wantRetried bool
	}{
		{name: "an ordinary failure", failed: errFake, wantRetried: true},
		{name: "a refused mid-work adoption", failed: fmt.Errorf("adopt: %w", ErrMidWorkRefused)},
		{name: "a workspace the incumbent took back", failed: fmt.Errorf("adopt: %w", ErrReclaimed)},
		{name: "an adoption the daemon's exit cut short", failed: fmt.Errorf("adopt: %w", errAdoptionCutShort)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			run := newAdoptionRun()
			e := &entry{run: run}
			e.settle(tt.failed)

			// Act
			err := h.c.awaitRendezvous(context.Background(), e, run, opAdoptWeb, dlog.Context{dlog.KeyWorkspaceID: "w1"})

			// Assert
			if !errors.Is(err, tt.failed) {
				t.Fatalf("awaitRendezvous = %v, want it to carry %v", err, tt.failed)
			}
			var attempt *AttemptFailedError
			if got := errors.As(err, &attempt); got != tt.wantRetried {
				t.Fatalf("answered as a retried attempt = %v, want %v (%v)", got, tt.wantRetried, err)
			}
			if tt.wantRetried && !errors.Is(err, ErrNotYetAdopted) {
				t.Fatalf("awaitRendezvous = %v, want not_yet_adopted", err)
			}
			rec, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opAdoptWeb, Message: told})
			if found != tt.wantRetried {
				t.Fatalf("the retried attempt recorded = %v, want %v", found, tt.wantRetried)
			}
			if found && (rec.Context[dlog.KeyWorkspaceID] != "w1" || rec.Context["cause"] == nil) {
				t.Fatalf("record = %+v, want the workspace and the cause", rec)
			}
		})
	}
}

// adoptionEndedWithDaemon is the one record of an adoption the daemon's exit
// cut short.
const adoptionEndedWithDaemon = "this daemon's lifetime ended before it adopted the workspace; the adoption is not retried here"

// assertCutShortQuietly fails unless WS's adoption ended with the daemon: one
// INFO record, nothing above it, and a claim released.
func assertCutShortQuietly(t *testing.T, h *harness, ws ids.WorkspaceID) {
	t.Helper()
	ended := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opJoin, Message: adoptionEndedWithDaemon})
	if len(ended) != 1 || ended[0].Context[dlog.KeyWorkspaceID] != string(ws) || ended[0].Context["cause"] == nil {
		t.Fatalf("records of the cut adoption = %+v, want one naming the workspace and the cause", ended)
	}
	for _, operation := range []string{opAdopt, opJoin} {
		for _, level := range []string{dlog.LevelWarn, dlog.LevelError} {
			if got := levelRecords(records(h.log, operation), level); len(got) != 0 {
				t.Fatalf("%s records at %s = %+v, want none for a daemon that exits", operation, level, got)
			}
		}
	}
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if e := h.c.rendezvous[ws]; e.adoptionClaimed || e.retrying {
		t.Fatalf("claimed = %v, retrying = %v; want neither", e.adoptionClaimed, e.retrying)
	}
}

// waitingAdoption arms a workspace another daemon serves, unclaimed, so the
// test drives its one adoption itself.
func waitingAdoption(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws := claimedBy(t, h, previousInstance)
	h.c.armSessions(previousInstance, instant, []ManifestSession{{Workspace: ws}})
	if !h.c.reclaimArmed(ws) {
		t.Fatalf("reclaimArmed = false, want the claim")
	}
	return ws
}

const awaitingRelease = "waiting for the incumbent to release serving ownership at freeness"

func TestAnAdoptionStillWaitingWhenTheDaemonExitsIsNoFailure(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := waitingAdoption(t, h)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.adoptOne(h.c.lifetime(context.Background()), ws)
	}()
	awaitRecord(t, h, opAdopt, awaitingRelease)

	// Act
	h.endLifetime()
	<-done

	// Assert
	assertCutShortQuietly(t, h, ws)
}

func TestARetriedAdoptionStillWaitingWhenTheDaemonExitsIsNoFailure(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := waitingAdoption(t, h)
	h.c.releaseAdoption(ws)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.retryAdoption(h.c.lifetime(context.Background()), ws)
	}()
	h.clock.AwaitArmed(adoptRetryInitial)
	h.clock.Advance(adoptRetryInitial)
	awaitRecord(t, h, opAdopt, awaitingRelease)

	// Act
	h.endLifetime()
	<-done

	// Assert
	assertCutShortQuietly(t, h, ws)
}

func TestAnAdoptionWhoseWatchFailsIsAnErrorAndRetried(t *testing.T) {
	// Arrange
	h, _ := newServingWatchHarness(t, errFake)
	ws := waitingAdoption(t, h)

	// Act
	h.c.adoptOne(h.c.lifetime(context.Background()), ws)

	// Assert
	if !loggedErrorWith(h.log, opAdopt, "could not watch the state database for the incumbent's release", errFake.Error()) {
		t.Fatalf("no ERROR names the failed watch: %+v", records(h.log, opAdopt))
	}
	if !loggedError(h.log, opJoin, "a workspace could not be adopted; retrying") {
		t.Fatalf("no ERROR names the retried adoption: %+v", records(h.log, opJoin))
	}
	h.clock.AwaitArmed(adoptRetryInitial)
}

// TestAClaimAfterAFailedRunBeginsAFreshCompletion pins that claiming a
// workspace and beginning its run are one step: a participant that finds the
// workspace claimed must wait on THAT run, never on the earlier failed run's
// closed completion, whose error the new run clears under it.
func TestAClaimAfterAFailedRunBeginsAFreshCompletion(t *testing.T) {
	// Arrange: an armed workspace whose earlier run failed and freed its
	// claim, with no Join running to claim it meanwhile.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHandoverManifest(t, h, ws, Participants{Host: true})
	if err := h.c.armFromManifest(); err != nil {
		t.Fatalf("armFromManifest: %v", err)
	}
	h.c.mu.Lock()
	e := h.c.rendezvous[ws]
	e.beginAdoption()
	e.settle(errFake)
	e.adopting, e.adoptionClaimed = false, false
	h.c.unlock()

	// Act
	claimed := h.c.claimArmed()

	// Assert
	h.c.mu.Lock()
	done, failed := e.run.done, e.run.failed
	h.c.unlock()
	if len(claimed) != 1 || claimed[0] != ws {
		t.Fatalf("claimed = %v, want %q", claimed, ws)
	}
	select {
	case <-done:
		t.Fatalf("the claimed run's completion is already closed: a participant would read the earlier failure")
	default:
	}
	if failed != nil {
		t.Fatalf("failed = %v right after the claim, want no outcome yet", failed)
	}
}

func TestClaimArmedLeavesAWorkspaceItsRetryOwns(t *testing.T) {
	// Arrange: an armed workspace whose failed adoption a retry owns.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHandoverManifest(t, h, ws, Participants{Host: true})
	if err := h.c.armFromManifest(); err != nil {
		t.Fatalf("armFromManifest: %v", err)
	}
	h.c.setRetrying(ws, true)

	// Act
	claimed := h.c.claimArmed()
	h.c.setRetrying(ws, false)
	after := h.c.claimArmed()

	// Assert
	if len(claimed) != 0 {
		t.Fatalf("claimed = %v while the retry owns the workspace, want none", claimed)
	}
	if len(after) != 1 || after[0] != ws {
		t.Fatalf("claimed = %v once the retry let go, want %q", after, ws)
	}
}

// TestAJoiningDaemonRetiresTheManifestItArmedFrom pins the successor's half of
// consuming a manifest: once it has armed from it and recorded what it names,
// no later boot of the same state root reads it again.
func TestAJoiningDaemonRetiresTheManifestItArmedFrom(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{Host: true})

	// Assert
	if manifestExists(t, h) {
		t.Fatalf("the intent manifest is still on disk after the joining daemon armed from it")
	}
}

func TestAJoiningDaemonKeepsTheRendezvousItArmedAfterRetiringTheManifest(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{Host: true})

	// Assert
	if got := h.c.rendezvousSize(); got != 1 {
		t.Fatalf("armed workspaces = %d, want the one the retired manifest named", got)
	}
}

func TestAHandoverAdoptionClaimsOnTheJoiningReadOnlyHandle(t *testing.T) {
	// Arrange: the incumbent has released the transferred workspace, and this
	// successor still holds the read-only handle it joined with.
	h := newFileHarness(t)
	// THE INCUMBENT SERVES THE WORKSPACE UNTIL ITS RELEASE, as in a handover:
	// every adoption then waits on that release before it claims. Served by
	// this daemon instead, an adoption the joined rendezvous started read
	// "already owns" before the release, claimed nothing, and the release
	// left the workspace served by no daemon (2026-11-20 merge gate).
	first, _ := joinedWithOneOfTwoServedBy(t, h, previousInstance)
	// THE HANDLE IS SWAPPED BEFORE THE RELEASE: the joined rendezvous waits on
	// the release, so an adoption may start the instant it lands, and a swap
	// after it raced that adoption's promote and claim onto two handles.
	h.joiningHandle(t)
	if err := h.db.ReleaseServing(context.Background(), first, previousInstance); err != nil {
		t.Fatalf("ReleaseServing: %v", err)
	}

	// Act
	if err := h.c.AdoptHost(context.Background(), first); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}

	// Assert
	owner, err := h.db.Serving(context.Background(), first)
	if err != nil {
		t.Fatalf("Serving: %v", err)
	}
	if owner == nil || *owner != selfInstance {
		t.Fatalf("serving owner = %q, want this daemon once the adoption promoted its handle\nadoption records: %+v\njoin records: %+v",
			ids.Optional(owner), records(h.log, opAdopt), records(h.log, opJoin))
	}
}

// A DIALED ADOPTION IS A HEALTHY ATTACH (health/lifetime.go), so the faults
// whose lifetime ends there close, and the others stand.
func TestADialedAdoptionClosesTheHealthyAttachsFaults(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		closes bool
	}{
		{"an undetermined bounce", health.KindBounceUnknown, true},
		{"an expired adoption window", health.KindAdoptionWindowExpired, true},
		{"a refused resume waits for a started session", health.KindResumeFailed, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			ws, _ := h.workspace(t)
			if _, err := h.db.OpenFault(context.Background(), viewstate.Fault{Workspace: &ws, Kind: tt.kind}); err != nil {
				t.Fatalf("OpenFault: %v", err)
			}

			// Act
			arm(t, h, ws, Participants{})
			open, err := h.db.OpenFaults(context.Background(), viewstate.FaultScope{Workspace: &ws, Kind: tt.kind})

			// Assert
			if err != nil {
				t.Fatalf("OpenFaults: %v", err)
			}
			if closed := len(open) == 0; closed != tt.closes {
				t.Fatalf("%s closed = %v, want %v", tt.kind, closed, tt.closes)
			}
		})
	}
}

// freeLockAdoption arranges a handed-over workspace whose lock reads free: the
// outgoing daemon's shim had died, or was never spawned.
func freeLockAdoption(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws, dir := h.workspace(t)
	return freeLockAdoptionOf(t, h, ws, dir)
}

// freeLockAdoptionLinked is freeLockAdoption on a LINKED worktree, which a
// test may close: a repository's lead is never backlogged or closed.
func freeLockAdoptionLinked(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws, dir := h.linkedWorkspace(t)
	return freeLockAdoptionOf(t, h, ws, dir)
}

// freeLockAdoptionOf leaves ws, at dir, as freeLockAdoption describes.
func freeLockAdoptionOf(t *testing.T, h *harness, ws ids.WorkspaceID, dir string) ids.WorkspaceID {
	t.Helper()
	h.setLock(dir, sessionlock.StateFree)
	h.fleet.mu.Lock()
	delete(h.fleet.live, ws)
	h.fleet.mu.Unlock()
	return ws
}

// gatedFreeLockAdoption is freeLockAdoption for a workspace standing at a
// recorded cold gate: the one session-less workspace a handover starts (owner
// ruling, 2026-11-23), whose start raises the gate from its record.
func gatedFreeLockAdoption(t *testing.T, h *harness) ids.WorkspaceID {
	t.Helper()
	ws := freeLockAdoption(t, h)
	h.c.deps.DB = coldGatedDB{State: h.db, gated: []ids.WorkspaceID{ws}}
	return ws
}

// TestAnAdoptionOfAFreeLockWhoseRecordReadsRunningStartsNoSession pins the
// owner's ruling of 2026-11-23, which replaced the 2026-10-02 one: a free
// lock is no session running, so a record that still reads running is a
// stale one. The adoption records its end and starts nothing.
func TestAnAdoptionOfAFreeLockWhoseRecordReadsRunningStartsNoSession(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := freeLockAdoption(t, h)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none: nothing was running behind the free lock", got)
	}
	session, _, err := h.db.Session(context.Background(), ws)
	if err != nil {
		t.Fatalf("Session: %v", err)
	}
	if session.Terminal == nil || session.Terminal.Kind != sessionstate.TerminalParked || session.Terminal.Detail != staleDetail {
		t.Fatalf("terminal = %+v, want the stale record's end recorded as a park", session.Terminal)
	}
}

func TestAnAdoptionOfAFreeLockAtAColdGateStartsTheWorkspacesSession(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := gatedFreeLockAdoption(t, h)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.Started(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("started = %v, want the adopted workspace at its cold gate started", got)
	}
}

func TestAnAdoptionOfAGatedFreeLockPublishesThenStartsWithNoMarker(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := gatedFreeLockAdoption(t, h)

	// Act
	arm(t, h, ws, Participants{})
	h.Started()

	// Assert
	taken := h.order.Taken()
	published := slices.Index(taken, "publish_views")
	started := slices.Index(taken, "start_session")
	if slices.Contains(taken, "bringing_up:true") || published < 0 || started < 0 || published > started {
		t.Fatalf("steps = %v, want the views published, then the session started, and no marker raised: the start only raises the gate", taken)
	}
}

func TestAnAdoptionOfAGatedFreeLockOnlyLowersTheMarker(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := gatedFreeLockAdoption(t, h)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	want := []markerEdge{{ws: ws, up: false}}
	if got := h.Marker(); !slices.Equal(got, want) {
		t.Fatalf("marker edges = %v, want only the start's lowering", got)
	}
}

func TestAnAdoptionOfAHeldLockStartsNoSession(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none: the adopted shim is the session", got)
	}
}

func TestAnAdoptionOfAClosedFreeLockStartsNoSession(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := freeLockAdoptionLinked(t, h)
	if err := h.db.MarkFinished(context.Background(), ws, workspacestate.Finish{At: time.Now(), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none for a closed workspace", got)
	}
}

func TestAnAdoptionOfAParkedFreeLockStartsNoSession(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws := freeLockAdoption(t, h)
	h.park(t, ws)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none for a workspace whose shim was not up", got)
	}
	if got := h.Marker(); len(got) != 0 {
		t.Fatalf("marker edges = %v, want none for a workspace whose shim was not up", got)
	}
}

func TestAnAdoptionWhoseViewsFailLowersTheMarkerAndStartsNothing(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.PublishViews = func(context.Context, ids.WorkspaceID) error { return errFake }
	})
	ws := gatedFreeLockAdoption(t, h)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if got := h.Started(); len(got) != 0 {
		t.Fatalf("started = %v, want none for an adoption that failed", got)
	}
	want := []markerEdge{{ws: ws, up: false}}
	if got := h.Marker(); !slices.Equal(got, want) {
		t.Fatalf("marker edges = %v, want only the failed adoption's lowering", got)
	}
}

func TestAnAdoptionTakesTheWorkspacesMerges(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	// THE TAKEOVER THAT FOLLOWS also reviews the queues; only the adoptions
	// are this test's.
	var adoptions []string
	for _, call := range h.merges.called() {
		if strings.HasPrefix(call, "adopt ") {
			adoptions = append(adoptions, call)
		}
	}
	if !slices.Equal(adoptions, []string{"adopt " + string(ws)}) {
		t.Fatalf("merge adoptions = %v, want the adopted workspace's merges taken", adoptions)
	}
	taken := h.order.Taken()
	if drain, merges := indexOf(taken, "drain_intake"), indexOf(taken, "adopt_merges"); drain < 0 || merges < drain {
		t.Fatalf("steps = %v, want the merges taken once the workspace is this daemon's", taken)
	}
}

func TestAnAdoptionWhoseMergesCannotBeTakenSaysSo(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.merges.adoptErr = errors.New("the queue would not read")

	// Act
	arm(t, h, ws, Participants{})

	// Assert
	if !loggedError(h.log, opAdopt, "could not take the adopted workspace's merges") {
		t.Fatalf("records = %+v, want the failure surfaced at ERROR", h.log.Records())
	}
}

// DAEMON.ADDR WAITS FOR EVERY ADOPTION PAST ITS SERVING CLAIM: the claim is
// what lets the incumbent exit, and the exit is what writes the address, so a
// client dialing it must find the workspace owned, never not_yet_adopted.

// claimAdoption counts one adoption past its serving claim, as adopt does.
func claimAdoption(h *harness) {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	h.c.beginClaimedLocked()
}

// ownClaimedAdoption retires one claimed adoption, as adopt does once owned.
func ownClaimedAdoption(h *harness) {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	h.c.endClaimedLocked()
}

func TestDaemonAddrWaitsForAClaimedAdoptionToBeOwned(t *testing.T) {
	// Arrange: an adoption has claimed its row, and the incumbent exits.
	h := newHarness(t)
	claimAdoption(h)
	h.incumbentExits()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.takeOverOnClaim(context.Background(), nil, nil)
	}()
	awaitRecord(t, h, opAdopt, "the incumbent exited while adoptions were still finishing; daemon.addr waits for them to be owned")
	written := h.addrWritesSoFar()

	// Act
	ownClaimedAdoption(h)

	// Assert
	<-done
	if written != 0 || h.addrWritesSoFar() != 1 {
		t.Fatalf("daemon.addr writes = %d before the adoption was owned and %d after, want 0 then 1", written, h.addrWritesSoFar())
	}
}

func TestDaemonAddrIsWrittenAtOnceWithNoClaimedAdoption(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.incumbentExits()

	// Act
	h.c.takeOverOnClaim(context.Background(), nil, nil)

	// Assert
	if h.addrWritesSoFar() != 1 {
		t.Fatalf("daemon.addr writes = %d, want 1", h.addrWritesSoFar())
	}
}

func TestDaemonAddrIsNotWrittenWhenTheLifetimeEndsBeforeTheAdoptionIsOwned(t *testing.T) {
	// Arrange
	h := newHarness(t)
	claimAdoption(h)
	h.incumbentExits()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	h.c.takeOverOnClaim(ctx, nil, nil)

	// Assert
	if h.addrWritesSoFar() != 0 {
		t.Fatalf("daemon.addr writes = %d, want none", h.addrWritesSoFar())
	}
	if !recordWithMessage(h, opAdopt, "debug", "the daemon's lifetime ended before the adoptions in flight were owned; daemon.addr is not written") {
		t.Fatalf("records = %+v, want the ended wait at DEBUG", records(h.log, opAdopt))
	}
}

func TestAClaimedAdoptionEndedWithNoneCountedPanics(t *testing.T) {
	// Arrange
	h := newHarness(t)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("endClaimedLocked with none counted did not panic")
		}
	}()

	// Act
	ownClaimedAdoption(h)
}

func TestAClaimedAdoptionThatFailsStopsHoldingDaemonAddr(t *testing.T) {
	// Arrange: the adoption claims its row and then fails publishing views.
	h := newHarness(t, func(d *Deps) {
		d.PublishViews = func(context.Context, ids.WorkspaceID) error { return errFake }
	})
	ws := freeLockAdoption(t, h)
	arm(t, h, ws, Participants{})

	// Act
	h.c.mu.Lock()
	claimed := h.c.claimedAdoptions
	h.c.mu.Unlock()

	// Assert
	if claimed != 0 {
		t.Fatalf("claimed adoptions = %d after the adoption failed, want 0", claimed)
	}
}

func TestAnOwnedAdoptionStopsHoldingDaemonAddr(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{})

	// Act
	h.c.mu.Lock()
	claimed := h.c.claimedAdoptions
	h.c.mu.Unlock()

	// Assert
	if claimed != 0 {
		t.Fatalf("claimed adoptions = %d after the adoption was owned, want 0", claimed)
	}
}

func TestTookOverClosesOnlyAtTheTakeover(t *testing.T) {
	// Arrange: a successor that has joined but not yet taken over.
	h := newHarness(t)
	joinedWithOneOfTwo(t, h)
	tookOver := h.c.TookOver()
	select {
	case <-tookOver:
		t.Fatal("TookOver closed before the takeover")
	default:
	}

	// Act
	h.c.becomeIncumbent(nil)

	// Assert
	select {
	case <-tookOver:
	default:
		t.Fatal("TookOver still open after the takeover")
	}
	h.registry.wait()
}

// tookOverClosed reports whether the takeover signal has closed.
func tookOverClosed(h *harness) bool {
	select {
	case <-h.c.TookOver():
		return true
	default:
		return false
	}
}

func TestBecomeIncumbentHasOneOwner(t *testing.T) {
	tests := []struct {
		name string
		// arrange puts the controller in the state the call meets.
		arrange func(t *testing.T, h *harness)
		// wantClosed is whether TookOver has closed once the call returns.
		wantClosed bool
		// wantOwned is the takeover_owned field of the no-takeover record.
		wantOwned bool
	}{
		{
			name:       "a daemon that never joined closes the signal at once",
			arrange:    func(*testing.T, *harness) {},
			wantClosed: true,
			wantOwned:  false,
		},
		{
			name: "a second caller during the owner's takeover leaves the signal to the owner",
			arrange: func(t *testing.T, h *harness) {
				joinedWithOneOfTwo(t, h)
				h.c.mu.Lock()
				h.c.joiningMode = false
				h.c.takeoverOwned = true
				h.c.mu.Unlock()
			},
			wantClosed: false,
			wantOwned:  true,
		},
		{
			name: "a second caller after the owner's takeover changes nothing",
			arrange: func(t *testing.T, h *harness) {
				joinedWithOneOfTwo(t, h)
				h.c.becomeIncumbent(nil)
				h.registry.wait()
			},
			wantClosed: true,
			wantOwned:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(t, h)

			// Act
			h.c.becomeIncumbent(nil)

			// Assert
			if got := tookOverClosed(h); got != tt.wantClosed {
				t.Fatalf("TookOver closed = %v, want %v", got, tt.wantClosed)
			}
			rec, ok := dlog.FindRecord(records(h.log, opAdopt), dlog.RecordQuery{Level: "debug", Message: "this daemon is already the incumbent; there is no takeover to run"})
			if !ok {
				t.Fatalf("records = %+v, want the no-takeover record", h.log.Records())
			}
			if got := rec.Context["takeover_owned"]; got != tt.wantOwned {
				t.Fatalf("takeover_owned = %v, want %v", got, tt.wantOwned)
			}
		})
	}
}

func TestConcurrentBootClaimWaitersTakeOverOnce(t *testing.T) {
	// Arrange: a joined successor, and two callers released together, as the
	// two boot-claim waiters are when the incumbent yields.
	h := newHarness(t)
	joinedWithOneOfTwo(t, h)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			h.c.becomeIncumbent(nil)
		}()
	}

	// Act
	close(start)
	wg.Wait()
	h.registry.wait()

	// Assert: the signal closed, and the takeover ran exactly once.
	if !tookOverClosed(h) {
		t.Fatal("TookOver still open after both callers returned")
	}
	ran := 0
	for _, r := range records(h.log, opAdopt) {
		if r.Message == "the outgoing daemon yielded; this daemon now serves every workspace it was not handed and no older daemon still serves" {
			ran++
		}
	}
	if ran != 1 {
		t.Fatalf("takeovers run = %d, want 1", ran)
	}
}

func TestTheTakeoverReviewsTheMergeQueues(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	takeOver(h)

	// Assert
	if calls := h.merges.called(); !slices.Contains(calls, "review") {
		t.Fatalf("merge calls = %v, want the queues reviewed at the takeover", calls)
	}
}

func TestATakeoverWhoseQueueReviewFailsSaysSoAndGoesOn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.merges.mu.Lock()
	h.merges.reviewErr = errors.New("database is locked")
	h.merges.mu.Unlock()

	// Act
	takeOver(h)

	// Assert
	if _, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opAdopt,
		Message: "the merge queues could not be read again at the takeover; a queue change the outgoing daemon made waits for its queue's next change"}); !found {
		t.Fatalf("the failed review was not recorded at ERROR: %+v", h.log.Records())
	}
	if paid := h.reports.payments(); len(paid) != 1 {
		t.Fatalf("payments = %+v, want the takeover to go on past the failed review", paid)
	}
}

// heldMergeHandoff is a joining harness whose manifest names WS, adopted
// once its host calls; the adoption has made WS owned and is held in its
// tail, inside AdoptWorkspace, until the test sends on h.merges.release.
func heldMergeHandoff(t *testing.T) (*harness, ids.WorkspaceID) {
	t.Helper()
	h := newHarness(t, func(d *Deps) { d.AdoptAwaitsParticipants = true })
	ws, _ := h.workspace(t)
	h.merges.adopting = make(chan ids.WorkspaceID, 1)
	h.merges.release = make(chan struct{})
	t.Cleanup(func() { close(h.merges.release) })
	arm(t, h, ws, Participants{Host: true})
	answered := make(chan error, 1)
	go func() { answered <- h.c.AdoptHost(context.Background(), ws) }()
	<-h.merges.adopting
	if err := <-answered; err != nil {
		t.Fatalf("AdoptHost = %v, want the owned workspace answered adopted", err)
	}
	return h, ws
}

func TestTakeoverReviewLeavesMergesToAdoptionsStillRunning(t *testing.T) {
	tests := []struct {
		name      string
		workspace func(handed ids.WorkspaceID) ids.WorkspaceID
		want      bool
	}{
		{name: "a joining workspace whose adoption has not handed its merges", workspace: func(handed ids.WorkspaceID) ids.WorkspaceID { return handed }, want: true},
		{name: "a workspace the manifest did not name", workspace: func(ids.WorkspaceID) ids.WorkspaceID { return "ws-not-handed" }, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h, ws := heldMergeHandoff(t)

			// Act
			takeOver(h)

			// Assert
			handedLater, reviewed := h.merges.handedLater()
			if !reviewed {
				t.Fatal("the takeover reviewed no merge queue")
			}
			if got := handedLater(tt.workspace(ws)); got != tt.want {
				t.Fatalf("handedLater = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAdoptionHandsMergesOnceAdoptWorkspaceReturns(t *testing.T) {
	// Arrange: the adoption is held inside AdoptWorkspace.
	h, ws := heldMergeHandoff(t)
	if !h.c.adoptionHandsMerges(ws) {
		t.Fatal("adoptionHandsMerges = false while AdoptWorkspace has not returned, want true")
	}

	// Act
	h.merges.release <- struct{}{}
	h.awaitAdoptionEnded(t, ws)

	// Assert
	if h.c.adoptionHandsMerges(ws) {
		t.Fatal("adoptionHandsMerges = true once AdoptWorkspace returned, want false")
	}
}

// TestAFailedAdoptWorkspaceStillHandsTheMerges: the merge queue keeps a take
// that failed as its own and repeats it.
func TestAFailedAdoptWorkspaceStillHandsTheMerges(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	h.merges.mu.Lock()
	h.merges.adoptErr = errors.New("database is locked")
	h.merges.mu.Unlock()

	// Act
	arm(t, h, ws, Participants{})
	h.awaitAdoptionEnded(t, ws)

	// Assert
	if h.c.adoptionHandsMerges(ws) {
		t.Fatal("adoptionHandsMerges = true after AdoptWorkspace failed, want the merges handed to the queue that owes the take")
	}
	if standing := h.c.Standing(ws); standing != StandingOwned {
		t.Fatalf("Standing = %v, want the adoption landed", standing)
	}
}

func TestAdoptionHandsMerges(t *testing.T) {
	const ws = ids.WorkspaceID("ws-probed")
	tests := []struct {
		name         string
		joining      map[ids.WorkspaceID]bool
		mergesHanded map[ids.WorkspaceID]bool
		want         bool
	}{
		{name: "joining and not handed", joining: map[ids.WorkspaceID]bool{ws: true}, want: true},
		{name: "joining and handed", joining: map[ids.WorkspaceID]bool{ws: true}, mergesHanded: map[ids.WorkspaceID]bool{ws: true}, want: false},
		{name: "not joining", joining: map[ids.WorkspaceID]bool{"ws-other": true}, want: false},
		{name: "nil maps", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.c.mu.Lock()
			h.c.joining = tt.joining
			h.c.mergesHanded = tt.mergesHanded
			h.c.mu.Unlock()

			// Act
			got := h.c.adoptionHandsMerges(ws)

			// Assert
			if got != tt.want {
				t.Fatalf("adoptionHandsMerges = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTheTakeoverTakesUpTheHeldCreates(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	takeOver(h)

	// Assert
	if got := h.queuedCreates.count(); got != 1 {
		t.Fatalf("held creates taken up %d times, want once at the takeover", got)
	}
}

func TestATakeoverWhoseHeldCreatesCannotBeReadSaysSoAndGoesOn(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.queuedCreates.mu.Lock()
	h.queuedCreates.err = errors.New("database is locked")
	h.queuedCreates.mu.Unlock()

	// Act
	takeOver(h)

	// Assert
	if _, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opAdopt,
		Message: "the creates the outgoing daemon held for the network could not be taken up; they wait until the next daemon takes them up"}); !found {
		t.Fatalf("the failed take-up was not recorded at ERROR: %+v", h.log.Records())
	}
	if paid := h.reports.payments(); len(paid) != 1 {
		t.Fatalf("payments = %+v, want the takeover to go on past the failed take-up", paid)
	}
}

// THE DAEMON ADOPTS; NO PARTICIPANT DOES. On 2026-10-30 a workspace whose page
// never called the successor (it kept calling the outgoing daemon) held the
// whole handover for 25 minutes: the successor waited on its web slot, every
// adoption window expired, and the incumbent took it back six times. These
// pin that a workspace's adoption depends on the serving release alone.
func TestTheDaemonAdoptsAWorkspaceWhoseParticipantsNeverCall(t *testing.T) {
	tests := []struct {
		name     string
		expected Participants
		lock     sessionlock.State
	}{
		{name: "host and web expected, neither calls", expected: Participants{Host: true, Web: true}, lock: sessionlock.StateHeld},
		{name: "web expected and never calls", expected: Participants{Web: true}, lock: sessionlock.StateHeld},
		{name: "a start_failed workspace: participants expected, no shim behind it", expected: Participants{Host: true, Web: true}, lock: sessionlock.StateFree},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			adopted := make(chan ids.WorkspaceID, 4)
			h := harnessSignallingAdoptions(t, adopted)
			ws, dir := h.workspace(t)
			h.setLock(dir, tt.lock)

			// Act: the successor joins, and nobody calls in.
			arm(t, h, ws, tt.expected)

			// Assert
			select {
			case got := <-adopted:
				if got != ws {
					t.Fatalf("adopted %q, want %q", got, ws)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the workspace was never adopted without its participants calling")
			}
		})
	}
}

// A STALE PARTICIPANT CALLING LATE is answered by the adoption the daemon
// already made, at once, and runs no second adoption.
func TestAStaleParticipantIsAnsweredByTheDaemonsAdoption(t *testing.T) {
	// Arrange
	adopted := make(chan ids.WorkspaceID, 4)
	h := harnessSignallingAdoptions(t, adopted)
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true, Web: true})
	select {
	case <-adopted:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon never adopted the workspace")
	}

	// Act
	hostErr := h.c.AdoptHost(context.Background(), ws)
	webErr := h.c.AdoptWeb(context.Background(), ws)

	// Assert
	if hostErr != nil || webErr != nil {
		t.Fatalf("AdoptHost = %v, AdoptWeb = %v, want both answered by the adoption already made", hostErr, webErr)
	}
	if got := h.fleet.Adoptions(); len(got) != 1 {
		t.Fatalf("adoptions = %v, want exactly the daemon's one", got)
	}
}

// THE TEST-RUN SEAM holds the daemon's own adoption until the workspace's
// participants call, and lets it go once they have.
func TestTheParticipantSeamHoldsTheDaemonsAdoptionUntilEveryParticipantCalls(t *testing.T) {
	// Arrange
	adopted := make(chan ids.WorkspaceID, 4)
	h := newHarness(t, func(d *Deps) {
		d.AdoptAwaitsParticipants = true
		inner := d.PublishViews
		d.PublishViews = func(ctx context.Context, published ids.WorkspaceID) error {
			err := inner(ctx, published)
			adopted <- published
			return err
		}
	})
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true})
	awaitRecord(t, h, opJoin, "the test-run seam holds the daemon's adoption until the workspace's participants call")
	select {
	case got := <-adopted:
		t.Fatalf("adopted %q before its participant called", got)
	default:
	}

	// Act
	err := h.c.AdoptHost(context.Background(), ws)

	// Assert
	if err != nil {
		t.Fatalf("AdoptHost = %v, want the held adoption to complete", err)
	}
	select {
	case got := <-adopted:
		if got != ws {
			t.Fatalf("adopted %q, want %q", got, ws)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held adoption never ran after its participant called")
	}
}

func TestAParticipantIsAnsweredOnceTheWorkspaceIsOwnedNotOnceTheAdoptionsTailEnds(t *testing.T) {
	// Arrange: the daemon's adoption waits for the participant's call (the
	// test seam), so the call is waiting before the workspace is owned; the
	// adoption's tail (the workspace's merges) is then held.
	h := newHarness(t, func(d *Deps) { d.AdoptAwaitsParticipants = true })
	ws, _ := h.workspace(t)
	h.merges.adopting = make(chan ids.WorkspaceID, 1)
	h.merges.release = make(chan struct{})
	t.Cleanup(func() { close(h.merges.release) })
	arm(t, h, ws, Participants{Host: true})
	answered := make(chan error, 1)

	// Act
	go func() { answered <- h.c.AdoptHost(context.Background(), ws) }()
	<-h.merges.adopting

	// Assert: answered while the tail is still held.
	if err := <-answered; err != nil {
		t.Fatalf("AdoptHost = %v, want the owned workspace answered adopted", err)
	}
}

// joiningMirror is a joining harness whose manifest names WS with a host
// participant, adopted only when the host calls, and the roster stream its
// mirror opened on the incumbent.
//
// THE PARTICIPANT SEAM HOLDS THE NOT-YET-ADOPTED GAP OPEN. Without it the
// daemon adopts WS itself the moment Join claims it (adoptClaimed), racing
// the test's first roster frame: an adoption that wins leaves WS owned before
// the mirror takes the frame, so its thinking arm is never published. Merge
// gate 2026-11-14 17:41, TestAJoiningDaemonsRowNotYetAdoptedFollowsTheIncumbentUntilItIsAdopted:
// "the mirror never installed the incumbent's thinking arm" after 5s.
func joiningMirror(t *testing.T) (*harness, ids.WorkspaceID, *rostermirrortest.Stream) {
	t.Helper()
	h := newHarness(t, func(d *Deps) {
		d.IncumbentAddress = "127.0.0.1:7788"
		d.AdoptAwaitsParticipants = true
	})
	ws, _ := h.workspace(t)
	arm(t, h, ws, Participants{Host: true})
	select {
	case stream := <-h.rosterDials:
		return h, ws, stream
	case <-time.After(5 * time.Second):
		t.Fatal("the joining daemon never subscribed to its incumbent's roster")
	}
	return nil, "", nil
}

// incumbentRoster is a whole roster push, the first frame of a subscription,
// carrying WS's row drawing `thinking` in its closed stream.
func incumbentRoster(ws ids.WorkspaceID) *zettelv1.WatchWorkspaceRosterResponse {
	return &zettelv1.WatchWorkspaceRosterResponse{Push: &zettelv1.WatchWorkspaceRosterResponse_Streams{
		Streams: &frontendv1.RosterPush{
			Revision:       1,
			Basis:          &frontendv1.RosterPush_Whole{Whole: &frontendv1.RosterPushWhole{}},
			Workspaces:     &frontendv1.WorkspaceRoster{},
			RecentlyMerged: &frontendv1.RosterMergedSection{},
			Finished: &frontendv1.RosterFinishedRows{Rows: []*frontendv1.RosterFinishedRow{{
				Row: &frontendv1.RosterRow{
					Workspace: &frontendv1.RosterRowWorkspace{Workspace: &workspacev1.WorkspaceRef{Id: string(ws)}},
					Status:    &frontendv1.RosterRow_Thinking{Thinking: &frontendv1.RosterRowStatusThinking{}},
				},
			}}},
		},
	}}
}

// awaitIncumbentArms waits for the mirror to install arms satisfying OK.
func awaitIncumbentArms(t *testing.T, h *harness, what string, ok func(map[ids.WorkspaceID]ladder.RowArms) bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case arms := <-h.incumbentArms:
			if ok(arms) {
				return
			}
		case <-deadline:
			t.Fatalf("the mirror never installed %s", what)
		}
	}
}

func TestAJoiningDaemonsRowNotYetAdoptedFollowsTheIncumbentUntilItIsAdopted(t *testing.T) {
	// Arrange
	h, ws, stream := joiningMirror(t)
	stream.Frames <- incumbentRoster(ws)
	awaitIncumbentArms(t, h, "the incumbent's thinking arm", func(arms map[ids.WorkspaceID]ladder.RowArms) bool {
		return arms[ws].Status == "thinking"
	})

	// Act
	if err := h.c.AdoptHost(context.Background(), ws); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}

	// Assert
	awaitIncumbentArms(t, h, "no arm for the adopted workspace", func(arms map[ids.WorkspaceID]ladder.RowArms) bool {
		_, mirrored := arms[ws]
		return !mirrored
	})
}

func TestTheTakeoverStopsTheRosterMirror(t *testing.T) {
	// Arrange
	h, ws, stream := joiningMirror(t)
	stream.Frames <- incumbentRoster(ws)
	awaitIncumbentArms(t, h, "the incumbent's thinking arm", func(arms map[ids.WorkspaceID]ladder.RowArms) bool {
		return arms[ws].Status == "thinking"
	})

	// Act
	h.c.becomeIncumbent(nil)

	// Assert
	awaitIncumbentArms(t, h, "an empty mirror", func(arms map[ids.WorkspaceID]ladder.RowArms) bool { return len(arms) == 0 })
	rec, err := h.log.Await(context.Background(), dlog.RecordQuery{Level: "info", Operation: rostermirror.Op,
		Message: "the mirror stopped; every row is this daemon's own"})
	if err != nil || rec.Context["stopped_because"] != "no older daemon serves anything; this daemon took over" {
		t.Fatalf("stop record = %v (%v), want the takeover named", rec, err)
	}
	select {
	case <-stream.Ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the incumbent's roster stream was left open after the takeover")
	}
	h.registry.wait()
}

func TestADaemonBootedAsTheIncumbentOpensNoRosterMirror(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)

	// Act
	arm(t, h, ws, Participants{Host: true})

	// Assert
	h.c.mu.Lock()
	mirror := h.c.mirror
	h.c.mu.Unlock()
	if mirror != nil {
		t.Fatal("a daemon given no incumbent opened a roster mirror")
	}
}

// awaitServingSettled waits, bounded, for one ServingSettled call.
func awaitServingSettled(t *testing.T, h *harness) {
	t.Helper()
	select {
	case <-h.servingSettled:
	case <-time.After(5 * time.Second):
		t.Fatal("ServingSettled was never called")
	}
}

func TestAFreshBootsSettleTellsServingSettled(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.workspace(t)

	// Act
	h.c.SettleBoot(context.Background())

	// Assert
	awaitServingSettled(t, h)
}

func TestASettledTakeoverTellsServingSettledAfterItsLatch(t *testing.T) {
	// Arrange
	h := newHarness(t)
	first, _ := joinedWithOneOfTwo(t, h)
	if err := h.c.AdoptHost(context.Background(), first); err != nil {
		t.Fatalf("AdoptHost: %v", err)
	}
	h.awaitAdoptionEnded(t, first)

	// Act
	h.c.becomeIncumbent(nil)

	// Assert: told once the takeover-settled latch closed.
	awaitServingSettled(t, h)
	if err := h.c.awaitTakeoverSettled(context.Background(), nil); err != nil {
		t.Fatalf("awaitTakeoverSettled: %v", err)
	}
}

// contractsDB records each ApplyContracts and RecordAlone the takeover asks,
// failing them with err and aloneErr when set.
type contractsDB struct {
	State
	mu       sync.Mutex
	applied  int
	err      error
	alone    int
	aloneErr error
}

func (d *contractsDB) RecordAlone(_ context.Context, last lastdaemon.Last) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !last.Proven() {
		return lastdaemon.ErrUnproven
	}
	d.alone++
	return d.aloneErr
}

// statedAlone answers how often the takeover stated that it is alone.
func (d *contractsDB) statedAlone() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.alone
}

func (d *contractsDB) ApplyContracts(_ context.Context, last lastdaemon.Last) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !last.Proven() {
		return lastdaemon.ErrUnproven
	}
	d.applied++
	return d.err
}

func TestTheTakeoverAppliesTheContractStepsTheJoinLeft(t *testing.T) {
	// Arrange
	var db *contractsDB
	h := newHarness(t, func(d *Deps) {
		db = &contractsDB{State: d.DB}
		d.DB = db
	})

	// Act
	takeOver(h)

	// Assert
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.applied != 1 {
		t.Fatalf("ApplyContracts was asked %d times, want once at the takeover", db.applied)
	}
}

func TestATakeoverWhoseContractStepsFailSaysSoAndGoesOn(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.DB = &contractsDB{State: d.DB, err: errors.New("a contract step was rolled back")}
	})

	// Act
	takeOver(h)

	// Assert
	if _, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opAdopt,
		Message: "the contract steps the join left could not be applied; they are applied at the next boot"}); !found {
		t.Fatalf("the failed contract steps were not recorded at ERROR: %+v", h.log.Records())
	}
	if calls := h.merges.called(); !slices.Contains(calls, "review") {
		t.Fatalf("merge calls = %v, want the takeover to go on past the failed contracts", calls)
	}
}

// withElder wires one older daemon, "elder", still running at the takeover,
// which ends when RELEASE closes.
func withElder(t *testing.T, release <-chan struct{}) func(d *Deps) {
	t.Helper()
	return withElderNamed(t, elderInstance, release)
}

// withElderNamed is withElder for the older daemon ELDER.
func withElderNamed(t *testing.T, elder ids.InstanceID, release <-chan struct{}) func(d *Deps) {
	t.Helper()
	return withLocks(t, lastdaemontest.Locks{
		LivingFunc: func() ([]string, error) { return []string{string(elder)}, nil },
		AwaitFunc: func(ctx context.Context, elders []string) error {
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
}

// withLocks wires the prover over LOCKS.
func withLocks(t *testing.T, locks lastdaemontest.Locks) func(d *Deps) {
	t.Helper()
	return func(d *Deps) { d.LastDaemon = lastdaemontest.Prover(t, string(selfInstance), locks) }
}

// unreadableLocks are life locks no look can read, whose own questions answer
// RUNNING.
func unreadableLocks(running func(string) (bool, error)) lastdaemontest.Locks {
	return lastdaemontest.Locks{
		LivingFunc:  func() ([]string, error) { return nil, errors.New("the life locks' directory is unreadable") },
		RunningFunc: running,
	}
}

// foundBesideElder is a look that found one older daemon, whose end WAITED
// answers.
func foundBesideElder(t *testing.T, waited error) lastdaemon.Found {
	t.Helper()
	return lastdaemontest.Prover(t, string(selfInstance), lastdaemontest.Locks{
		LivingFunc: func() ([]string, error) { return []string{string(elderInstance)}, nil },
		AwaitFunc:  func(context.Context, []string) error { return waited },
	}).Look(context.Background(), lastdaemontest.StampedFile{})
}

func TestATakeoverWithAnElderRunningDefersWhatOnlyTheLastDaemonMayDo(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	var db *contractsDB
	h := newHarness(t, withElder(t, release), func(d *Deps) {
		db = &contractsDB{State: d.DB}
		d.DB = db
	})

	// Act: the takeover, with the elder still running.
	takeOver(h)

	// Assert: nothing only the last daemon may do has run.
	db.mu.Lock()
	applied := db.applied
	db.mu.Unlock()
	if applied != 0 || h.queuedCreates.count() != 0 {
		t.Fatalf("contracts applied %d, held creates taken %d; want neither while the elder runs", applied, h.queuedCreates.count())
	}

	// Act: the elder ends.
	close(release)
	<-h.c.eldersGoneSignal()

	// Assert: both run once.
	db.mu.Lock()
	applied = db.applied
	db.mu.Unlock()
	if applied != 1 || h.queuedCreates.count() != 1 {
		t.Fatalf("contracts applied %d, held creates taken %d; want each once after the elder ended", applied, h.queuedCreates.count())
	}
	if !hasRecord(h, opAdopt, "info", "every older daemon has ended; this daemon now does what only the last daemon may") {
		t.Fatal("the elders' end was not recorded")
	}
}

func TestATakeoverWithAnElderRunningLeavesItsHoldoutsTheElders(t *testing.T) {
	// Arrange: FIRST was handed here and not adopted; the elder still runs
	// and still serves it, so this daemon's adoption of it waits for the
	// elder's release.
	release := make(chan struct{})
	h := newHarness(t, withElderNamed(t, previousInstance, release))
	first, _ := joinedWithOneOfTwoServedBy(t, h, previousInstance)

	// Act
	h.incumbentExits()
	<-h.c.tookOverSignal()
	h.c.stragglerAdoptions.Wait()

	// Assert: it stays the elder's until it moves here.
	if standing := h.c.Standing(first); standing != StandingNotYetAdopted {
		t.Fatalf("standing = %v, want not_yet_adopted while the elder serves it", standing)
	}
	if h.c.ServesWorkspace(first) {
		t.Fatal("ServesWorkspace = true for a workspace the elder still serves")
	}
	h.c.mu.Lock()
	running := h.c.eldersRunning
	h.c.mu.Unlock()
	if !running {
		t.Fatal("the takeover did not record the elder as running")
	}
	// THE ELDER RELEASES WHAT IT SERVED BEFORE IT ENDS, as an elder moves
	// every workspace it held: the takeover watches FIRST's adoption, in
	// flight on the elder's release, to its end before the elders read gone.
	if err := h.db.ReleaseServing(context.Background(), first, previousInstance); err != nil {
		t.Fatalf("ReleaseServing: %v", err)
	}
	close(release)
	<-h.c.eldersGoneSignal()
	if standing := h.c.Standing(first); standing != StandingOwned {
		t.Fatalf("standing = %v after the elder ended, want owned", standing)
	}
}

// A LOOK THAT FAILS IS NO PROOF. The takeover once read it as "none runs", and
// removed what an older build still read.
func TestATakeoverWhoseEldersCannotBeReadLeavesTheLastDaemonsWork(t *testing.T) {
	// Arrange: one row names a daemon that ended, one a daemon that runs, and one
	// a daemon whose own lock cannot be read either.
	running := func(instance string) (bool, error) {
		switch ids.InstanceID(instance) {
		case elderInstance:
			return true, nil
		case anotherElder:
			return false, errors.New("the life lock is unreadable")
		}
		return false, nil
	}
	locks := unreadableLocks(running)
	locks.AwaitFunc = func(ctx context.Context, _ []string) error { <-ctx.Done(); return ctx.Err() }
	lifetime, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	db := &contractsDB{}
	h := newHarness(t, withLocks(t, locks), func(d *Deps) {
		db.State = d.DB
		d.DB = db
		d.Lifetime = lifetime
	})
	ended, live, unread := servedBy(t, h, "a-dead-instance"), servedBy(t, h, elderInstance), servedBy(t, h, anotherElder)

	// Act
	takeOver(h)

	// Assert
	db.mu.Lock()
	applied := db.applied
	db.mu.Unlock()
	if applied != 0 || db.statedAlone() != 0 || h.queuedCreates.count() != 0 {
		t.Fatalf("contracts applied %d, alone stated %d, held creates taken %d; want none without a proof", applied, db.statedAlone(), h.queuedCreates.count())
	}
	if !hasRecord(h, opAdopt, "error", "could not read which older daemons still run; the contract steps, orphan recovery and held creates wait for the next daemon") {
		t.Fatal("the unreadable elders were not recorded at ERROR")
	}
	wantServing(t, h, ended, selfInstance)
	wantServing(t, h, live, elderInstance)
	wantServing(t, h, unread, anotherElder)
	if got := h.c.Standing(live); got != StandingNotYetAdopted {
		t.Fatalf("standing = %v, want the running daemon's workspace left to it", got)
	}
}

func TestALookAHostShortageRefusedIsTakenAgain(t *testing.T) {
	// Arrange
	looks := 0
	h := newHarness(t, withLocks(t, lastdaemontest.Locks{LivingFunc: func() ([]string, error) {
		if looks++; looks == 1 {
			return nil, fmt.Errorf("open the life lock: %w", syscall.EMFILE)
		}
		return nil, nil
	}}))
	done := make(chan lastdaemon.Found, 1)

	// Act
	go func() { done <- h.c.lookForElders(nil) }()
	h.clock.AwaitArmed(hostshortage.Backoff(1))
	h.clock.Advance(hostshortage.Backoff(1))
	found := <-done

	// Assert
	if looks != 2 || !found.Last().Proven() {
		t.Fatalf("%d looks, proven %v; want the second look's proof", looks, found.Last().Proven())
	}
}

func TestATakeoverStatesItIsAloneOnlyOnceTheOlderDaemonsAreKnownToHaveEnded(t *testing.T) {
	tests := []struct {
		name        string
		elder       func(d *Deps)
		contractErr error
		want        int
	}{
		{name: "no older daemon runs", elder: func(d *Deps) {}, want: 1},
		{name: "a contract step fails", elder: func(d *Deps) {}, contractErr: errors.New("rolled back"), want: 1},
		{name: "whether one runs cannot be read", elder: withLocks(t, unreadableLocks(nil))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			db := &contractsDB{err: tt.contractErr}
			h := newHarness(t, tt.elder, func(d *Deps) {
				db.State = d.DB
				d.DB = db
			})

			// Act
			takeOver(h)

			// Assert
			if got := db.statedAlone(); got != tt.want {
				t.Fatalf("the takeover stated %d times that it is alone, want %d", got, tt.want)
			}
		})
	}
}

func TestATakeoverBesideARunningElderDoesNotStateItIsAlone(t *testing.T) {
	// Arrange
	release := make(chan struct{})
	db := &contractsDB{}
	h := newHarness(t, withElder(t, release), func(d *Deps) {
		db.State = d.DB
		d.DB = db
	})

	// Act
	takeOver(h)
	beside := db.statedAlone()
	close(release)
	<-h.c.eldersGoneSignal()

	// Assert
	if after := db.statedAlone(); beside != 0 || after != 1 {
		t.Fatalf("stated %d times beside the elder and %d after it ended, want 0 and 1", beside, after)
	}
}

func TestAFailedWaitForTheOlderDaemonsDoesNotStateItIsAlone(t *testing.T) {
	// Arrange
	db := &contractsDB{}
	h := newHarness(t, func(d *Deps) {
		db.State = d.DB
		d.DB = db
	})

	// Act
	h.c.afterElders(foundBesideElder(t, errors.New("the life lock cannot be watched")), true, nil)

	// Assert
	if got := db.statedAlone(); got != 0 {
		t.Fatalf("stated %d times that it is alone, want none: an older build may still be reading", got)
	}
}

func TestATakeoverThatCannotStateItIsAloneSaysSoAndGoesOn(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) {
		d.DB = &contractsDB{State: d.DB, aloneErr: errors.New("database is locked")}
	})

	// Act
	takeOver(h)

	// Assert
	record, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opAdopt,
		Message: "could not state that this daemon is the only one on the state database; stored data keeps the forms older builds read until a later daemon states it"})
	if !found || record.Context["cause"] != "database is locked" {
		t.Fatalf("records = %+v, want the failure at ERROR with its cause", h.log.Records())
	}
	if calls := h.merges.called(); !slices.Contains(calls, "review") {
		t.Fatalf("merge calls = %v, want the takeover to go on", calls)
	}
}

func TestADaemonEndingAsItsEldersDoRecordsNoFailure(t *testing.T) {
	tests := []struct {
		name string
		end  func(h *harness, cancel context.CancelFunc)
		want string
	}{
		{
			name: "its lifetime ends before the last elder does",
			end: func(h *harness, cancel context.CancelFunc) {
				cancel()
				h.c.afterElders(foundBesideElder(t, nil), true, nil)
			},
			want: "every older daemon has ended, and so has this daemon's lifetime; the next daemon does what only the last may",
		},
		{
			name: "its lifetime ends under the contract steps",
			end: func(h *harness, cancel context.CancelFunc) {
				cancel()
				h.c.lastDaemonsDuties(lastdaemontest.Last(t, string(selfInstance)), true, &sync.WaitGroup{}, nil)
			},
			want: "the daemon's lifetime ended before it stated that it is the only one on the state database; the next daemon states it",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			lifetime, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := newHarness(t, func(d *Deps) {
				d.Lifetime = lifetime
				d.DB = &contractsDB{State: d.DB, err: context.Canceled, aloneErr: context.Canceled}
			})

			// Act
			tt.end(h, cancel)

			// Assert
			for _, r := range h.log.Records() {
				if r.Level == dlog.LevelError && r.Operation == opAdopt && r.Context["cause"] == context.Canceled.Error() {
					t.Fatalf("recorded %q at ERROR for the daemon's own end", r.Message)
				}
			}
			if !hasRecord(h, opAdopt, "debug", tt.want) && !hasRecord(h, opAdopt, "info", tt.want) {
				t.Fatalf("records = %+v, want %q", h.log.Records(), tt.want)
			}
		})
	}
}

func TestATakeoverThatDidNotPromoteItsHandleDoesNotStateItIsAlone(t *testing.T) {
	// Arrange
	db := &contractsDB{}
	h := newHarness(t, func(d *Deps) {
		db.State = d.DB
		d.DB = db
	})

	// Act
	h.c.lastDaemonsDuties(lastdaemontest.Last(t, string(selfInstance)), false, &sync.WaitGroup{}, nil)

	// Assert
	if got := db.statedAlone(); got != 0 {
		t.Fatalf("stated %d times on a handle that cannot write, want none", got)
	}
}

// A DAEMON BESIDE AN OLDER ONE JOINS WITHOUT WAITING FOR IT: a manifest left by
// that daemon names headless workspaces it may not let go for hours.
func TestAJoinBesideAnOlderDaemonWaitsForNoneOfItsWorkspaces(t *testing.T) {
	// Arrange
	lifetime, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	h := newHarness(t, func(d *Deps) { d.Beside, d.Lifetime = true, lifetime })
	ws, _ := h.workspace(t)
	if err := h.db.ClaimServing(context.Background(), ws, previousInstance); err != nil {
		t.Fatalf("ClaimServing: %v", err)
	}
	writeHandoverManifest(t, h, ws, Participants{})

	// Act: the join answers while the older daemon still serves the workspace.
	err := h.c.Join(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	awaitRecord(t, h, opAdopt, "waiting for the incumbent to release serving ownership at freeness")
	wantServing(t, h, ws, previousInstance)
	if err := h.db.ReleaseServing(context.Background(), ws, previousInstance); err != nil {
		t.Fatalf("ReleaseServing: %v", err)
	}
	awaitStanding(t, h, ws, StandingOwned)
}

// THE LEFT MANIFEST IS READ ONCE AND NEVER WATCHED FOR: no older daemon writes
// one for a daemon it did not spawn, and the next would be this daemon's own.
func TestAJoinBesideAnOlderDaemonReadsTheLeftManifestOnce(t *testing.T) {
	tests := []struct {
		name      string
		arrange   func(t *testing.T, h *harness, ws ids.WorkspaceID)
		wantArmed int
		// ended is the record that ends the one read.
		ended     string
		wantError bool
	}{
		{name: "none was left", arrange: func(*testing.T, *harness, ids.WorkspaceID) {}, ended: "looked for the intent manifest an older daemon may have left"},
		{name: "one was left", arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
			writeHandoverManifest(t, h, ws, Participants{Host: true})
		}, wantArmed: 1, ended: "looked for the intent manifest an older daemon may have left"},
		{name: "it cannot be read", arrange: func(_ *testing.T, h *harness, _ ids.WorkspaceID) {
			h.c.readManifest = func(string) (Manifest, bool, error) { return Manifest{}, false, errFake }
		}, ended: "could not read the intent manifest", wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) { d.Beside = true })
			ws, _ := h.workspace(t)
			tt.arrange(t, h, ws)

			// Act: the read ends, so nothing waits for a manifest to land.
			err := h.c.Join(context.Background())

			// Assert
			if err != nil {
				t.Fatalf("Join: %v", err)
			}
			awaitRecord(t, h, opJoin, tt.ended)
			if got := h.c.rendezvousSize(); got != tt.wantArmed {
				t.Fatalf("workspaces armed = %d, want %d", got, tt.wantArmed)
			}
			if got := loggedErrorWith(h.log, opJoin, "could not read the intent manifest", errFake.Error()); got != tt.wantError {
				t.Fatalf("recorded the failed read = %v, want %v", got, tt.wantError)
			}
		})
	}
}

func TestTheLeftManifestsReadOutlivesAShortage(t *testing.T) {
	// Arrange: the read is refused once, then answers the manifest left.
	h := newHarness(t, func(d *Deps) { d.Beside = true })
	ws, _ := h.workspace(t)
	writeHandoverManifest(t, h, ws, Participants{Host: true})
	refused := false
	h.c.readManifest = func(path string) (Manifest, bool, error) {
		if !refused {
			refused = true
			return Manifest{}, false, &os.PathError{Op: "open", Path: path, Err: syscall.ENFILE}
		}
		return ReadManifest(path)
	}
	done := make(chan struct{})

	// Act
	go func() { defer close(done); h.c.joinFromLeftManifest(context.Background()) }()
	h.clock.AwaitArmed(hostshortage.Backoff(1))
	h.clock.Advance(hostshortage.Backoff(1))
	<-done

	// Assert
	if got := h.c.rendezvousSize(); got != 1 {
		t.Fatalf("workspaces armed = %d, want the manifest's one", got)
	}
}

// A daemon's own manifest arms nothing: one that found none at its join still
// watches for one when it hands over itself.
func TestADaemonJoinsNothingFromItsOwnManifest(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	if err := h.c.writeManifest(context.Background(), Manifest{Daemon: selfInstance, WrittenAt: instant,
		Sessions: []ManifestSession{{Workspace: ws, Intent: IntentPreserve}}}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}

	// Act
	found, err := h.c.joinFromManifest(context.Background())

	// Assert
	if err != nil || !found {
		t.Fatalf("joinFromManifest = %v, %v; want the manifest found, which ends the wait for one", found, err)
	}
	if got := h.c.rendezvousSize(); got != 0 {
		t.Fatalf("%d workspaces armed, want none from this daemon's own manifest", got)
	}
}

func TestTheTakeoverArmsTheManifestsWorkspaces(t *testing.T) {
	// Arrange: a manifest names a handed workspace its watch has not read.
	h := newHarness(t)
	ws, _ := h.workspace(t)
	writeHandoverManifest(t, h, ws, Participants{Host: true})

	// Act
	h.c.armFromManifestBeforeTakeover(nil)

	// Assert: the workspace is joining, so standing waits for its adoption.
	h.c.mu.Lock()
	joining := h.c.joining[ws]
	h.c.unlock()
	if !joining {
		t.Fatal("the handed workspace is not joining, want it armed")
	}
	if !recordWith(h.log, opAdopt, "armed the manifest's workspaces before ending joining mode, so none reads as owned before its adoption") {
		t.Fatalf("records = %+v, want the arming recorded", h.log.Records())
	}
}

func TestATakeoverWithNoManifestArmsNothing(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	h.c.armFromManifestBeforeTakeover(nil)

	// Assert
	if got := h.c.rendezvousSize(); got != 0 {
		t.Fatalf("rendezvous = %d, want nothing armed", got)
	}
}

func TestAnUnreadableManifestAtTheTakeoverIsRecordedAtError(t *testing.T) {
	// Arrange: the manifest's path is a directory, so it cannot be read.
	h := newHarness(t)
	h.c.deps.IntentManifest = t.TempDir()

	// Act
	h.c.armFromManifestBeforeTakeover(nil)

	// Assert
	if !recordWith(h.log, opAdopt, "the intent manifest could not be read at the takeover; its workspaces are armed only when its watcher reads it") {
		t.Fatalf("records = %+v, want the unreadable manifest at ERROR", h.log.Records())
	}
}

// recordWith reports whether LOG holds a record of OPERATION with MESSAGE.
func recordWith(log interface{ Records() []dlog.Record }, operation, message string) bool {
	_, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: operation, Message: message})
	return ok
}

// promoteProbeDB answers what PROBE reads at the takeover's promotion of the
// state handle: the first step after joining mode ends.
type promoteProbeDB struct {
	State
	probe func()
}

func (d *promoteProbeDB) Promote(ctx context.Context) error {
	d.probe()
	return d.State.Promote(ctx)
}

func TestTheIncumbentIsNamedAtEveryMomentOfATakeoverAnElderOutlives(t *testing.T) {
	tests := []struct {
		name   string
		elders func(d *Deps)
		want   string
	}{
		{name: "an elder still runs", elders: withElder(t, make(chan struct{})), want: "127.0.0.1:7788"},
		{name: "no elder runs", elders: func(*Deps) {}, want: ""},
		{name: "whether one runs cannot be read", elders: withLocks(t, unreadableLocks(nil)), want: "127.0.0.1:7788"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the address is read the moment joining mode has ended.
			var h *harness
			var atPromotion string
			h = newHarness(t, tc.elders, func(d *Deps) {
				d.IncumbentAddress = "127.0.0.1:7788"
				d.DB = &promoteProbeDB{State: d.DB, probe: func() { atPromotion = h.c.IncumbentAddress() }}
			})

			// Act
			takeOver(h)

			// Assert
			if atPromotion != tc.want {
				t.Fatalf("IncumbentAddress at the takeover's promotion = %q, want %q", atPromotion, tc.want)
			}
		})
	}
}

// TestJoinAdoptsTheViewedWorkspaceBeforeTheRest pins the order through the
// successor's whole join: the idle workspace's adoption, released at the
// same moment, waits until the viewed one owns its workspace, and each
// adoption's record names its rank and place.
func TestJoinAdoptsTheViewedWorkspaceBeforeTheRest(t *testing.T) {
	// Arrange: the viewed workspace's dial is held until the test lets it go.
	h := newHarness(t)
	viewed, viewedDir := h.workspace(t)
	idle, idleDir := h.workspace(t)
	letViewedGo := make(chan struct{})
	h.fleet.onAdopt = func(ws ids.WorkspaceID) {
		if ws == viewed {
			<-letViewedGo
		}
	}
	session := func(ws ids.WorkspaceID, dir string, isViewed bool) ManifestSession {
		return ManifestSession{Workspace: ws, Dir: dir, ShimPID: 4242, VendorSessionID: "vendor-" + string(ws), Intent: IntentPreserve, Viewed: isViewed}
	}
	if err := h.c.writeManifest(context.Background(), Manifest{
		Daemon: previousInstance, Successor: "127.0.0.1:7788", WrittenAt: instant,
		Sessions: []ManifestSession{session(idle, idleDir, false), session(viewed, viewedDir, true)},
	}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}

	// Act
	joined := make(chan error, 1)
	go func() { joined <- h.c.Join(context.Background()) }()
	awaitState(t, h.c.order, idle, orderReleased)
	adoptedWhileHeld := h.fleet.Adoptions()
	close(letViewedGo)
	if err := <-joined; err != nil {
		t.Fatalf("Join: %v", err)
	}

	// Assert
	if len(adoptedWhileHeld) != 0 {
		t.Fatalf("adoptions while the viewed one was held = %v, want none: the idle one waits its turn", adoptedWhileHeld)
	}
	if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{viewed, idle}) {
		t.Fatalf("adoptions = %v, want the viewed workspace first", got)
	}
	for ws, want := range map[ids.WorkspaceID][2]any{viewed: {"viewed", 1}, idle: {"rest", 2}} {
		rec, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Operation: opAdopt, Message: "adopted the workspace",
			Match: func(r dlog.Record) bool { return r.Context[dlog.KeyWorkspaceID] == string(ws) }})
		if !found || rec.Context["adoption_rank"] != want[0] || rec.Context["adopted_nth"] != want[1] {
			t.Fatalf("%s's adopted record = %+v (found %v), want rank %v, place %v", ws, rec.Context, found, want[0], want[1])
		}
	}
}

func TestTheTakeoverTellsTheMergeQueueOfWhatItMadeOwnedOnceItIsOwned(t *testing.T) {
	tests := []struct {
		name string
		// elder, when set, runs an older daemon through the takeover, which
		// ends when the test closes its release.
		elder bool
		// want is each ServingWidened told: the standings of FIRST, handed
		// here and never adopted, and SECOND, in no manifest, as it is told.
		want [][2]Standing
	}{
		{name: "with no elder, once joining mode ended and the stragglers are owned",
			want: [][2]Standing{{StandingOwned, StandingOwned}}},
		{name: "with an elder, at the takeover and again once the stragglers are owned after it ended", elder: true,
			want: [][2]Standing{{StandingNotYetAdopted, StandingOwned}, {StandingOwned, StandingOwned}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			release := make(chan struct{})
			var opts []func(*Deps)
			if tt.elder {
				opts = append(opts, withElder(t, release))
			}
			h := newHarness(t, opts...)
			first, second := joinedWithOneOfTwo(t, h)
			if tt.elder {
				// FIRST IS NEVER ADOPTED WHILE THE ELDER RUNS. The carry
				// follower keeps looking until the elders end, and the
				// takeover's own writes wake it to adopt FIRST headless, so
				// whether that adoption finished before the takeover's tell
				// was the scheduler's call. Its adoption is refused until
				// the elder ends, which makes the not_yet_adopted the
				// takeover tells the arrangement's, not the race's. A hold
				// inside the adoption would be waited on by the takeover
				// itself whenever the adoption was claimed first, and the
				// takeover this test waits for would never come.
				setAdoptErr(h.fleet, first, fmt.Errorf("rollout: adopt %q: %w", first, ErrMidWorkRefused))
			}
			var mu sync.Mutex
			var told [][2]Standing
			h.merges.widened = func() {
				mu.Lock()
				defer mu.Unlock()
				told = append(told, [2]Standing{h.c.Standing(first), h.c.Standing(second)})
			}

			// Act
			h.incumbentExits()
			<-h.c.tookOverSignal()
			if tt.elder {
				setAdoptErr(h.fleet, first, nil)
				close(release)
				<-h.c.eldersGoneSignal()
			}
			h.c.stragglerAdoptions.Wait()

			// Assert
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(told, tt.want) {
				t.Fatalf("ServingWidened told at standings %v, want %v", told, tt.want)
			}
		})
	}
}

// TestAMidWorkRefusalIsRecordedAtInfoNotAsAFailure pins that the successor's
// own adoption reaching a mid-work refusal (ErrMidWorkRefused, the designed
// hand-back to a transfer at freeness) writes no ERROR or WARN, on the first
// attempt and on its retry alike, while it is still retried.
func TestAMidWorkRefusalIsRecordedAtInfoNotAsAFailure(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	setAdoptErr(h.fleet, ws, fmt.Errorf("rollout: adopt %q: %w", ws, ErrMidWorkRefused))
	writeHeadlessManifest(t, h, ws)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Act: the join's attempt, then one retry.
	if err := h.c.Join(ctx); err != nil {
		t.Fatalf("Join: %v", err)
	}
	h.clock.AwaitAsked(adoptRetryInitial)
	h.clock.Advance(adoptRetryInitial)
	h.clock.AwaitAsked(2 * adoptRetryInitial)

	// Assert
	for _, level := range []string{dlog.LevelError, dlog.LevelWarn} {
		if rec, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: level, Operation: opJoin}); found {
			t.Fatalf("record = %+v, want no %s for a mid-work refusal", rec, level)
		}
	}
	for _, message := range []string{
		"the mid-work adoption was refused; the incumbent transfers the workspace again at freeness, and the adoption is retried",
		"the mid-work adoption was refused again; the incumbent transfers the workspace at freeness, and the adoption is retried",
	} {
		if _, found := dlog.FindRecord(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opJoin, Message: message}); !found {
			t.Fatalf("records = %+v, want %q at info", h.log.Records(), message)
		}
	}
}

// writeDaemonAddrOnce writes daemon.addr once: a call after a success writes
// nothing, and a failed write records nothing, so the next call writes.
func TestDaemonAddrIsWrittenOnce(t *testing.T) {
	errFull := errors.New("disk full")
	cases := []struct {
		name       string
		answers    []error
		wantWrote  []bool
		wantErrs   []error
		wantWrites int
	}{
		{name: "the first write writes", answers: []error{nil}, wantWrote: []bool{true}, wantErrs: []error{nil}, wantWrites: 1},
		{name: "a write after a success writes nothing", answers: []error{nil, nil}, wantWrote: []bool{true, false}, wantErrs: []error{nil, nil}, wantWrites: 1},
		{name: "a failed write leaves the next one to write", answers: []error{errFull, nil}, wantWrote: []bool{false, true}, wantErrs: []error{errFull, nil}, wantWrites: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			writes := 0
			h := newHarness(t, func(d *Deps) {
				d.WriteDaemonAddr = func(context.Context) error {
					err := tc.answers[writes]
					writes++
					return err
				}
			})

			// Act
			var wrote []bool
			var errs []error
			for range tc.answers {
				w, err := h.c.writeDaemonAddrOnce(context.Background(), nil)
				wrote, errs = append(wrote, w), append(errs, err)
			}

			// Assert
			if !slices.Equal(wrote, tc.wantWrote) || writes != tc.wantWrites {
				t.Fatalf("wrote %v in %d writes, want %v in %d", wrote, writes, tc.wantWrote, tc.wantWrites)
			}
			for i, err := range errs {
				if !errors.Is(err, tc.wantErrs[i]) {
					t.Fatalf("call %d answered %v, want %v", i, err, tc.wantErrs[i])
				}
			}
		})
	}
}

// A DAEMON NEVER ADOPTS FROM ITS OWN MANIFEST (2026-11-24, a workspace whose
// adoption was refused for late facts): an incumbent that took a
// refused workspace back still has the manifest it wrote on disk, and a
// participant calling it re-read that manifest, armed the workspace as if this
// daemon were its own successor, and retried a self-adoption that found the
// real successor serving.
func TestADaemonArmsNothingFromTheManifestItWrote(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	record, err := h.db.Workspace(context.Background(), ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if err := h.c.writeManifest(context.Background(), Manifest{
		Daemon: h.c.deps.Instance, Successor: "127.0.0.1:7788", WrittenAt: instant,
		Sessions: []ManifestSession{{Workspace: ws, Dir: record.Dir, ShimPID: 4242, VendorSessionID: "vendor-1", Intent: IntentPreserve, ExpectedHost: true}},
	}); err != nil {
		t.Fatalf("writeManifest: %v", err)
	}

	// Act
	armErr := h.c.armFromManifest()
	adoptErr := h.c.AdoptHost(context.Background(), ws)

	// Assert
	if armErr != nil || h.c.rendezvousSize() != 0 {
		t.Fatalf("armFromManifest = %v, %d armed; want nothing armed from this daemon's own manifest", armErr, h.c.rendezvousSize())
	}
	if !errors.Is(adoptErr, ErrNoTransferAnnounced) {
		t.Fatalf("AdoptHost answered %v, want no_transfer_announced: this daemon serves the workspace", adoptErr)
	}
}

func TestAFailedStragglerAdoptionStillHandsTheWorkspacesMerges(t *testing.T) {
	// Arrange: FIRST was being handed over and nobody adopted it: its
	// join-time adoption failed and ended before the takeover, and its
	// straggler adoption fails before it reaches the merges (its views
	// cannot be published).
	h := newHarness(t)
	first, _ := joinedWithOneOfTwoArranged(t, h, func(first, _ ids.WorkspaceID) {
		h.publishErr[first] = errors.New("views refused")
	})
	h.awaitAdoptionEnded(t, first)

	// Act: the incumbent exits, and the stragglers are adopted.
	h.incumbentExits()
	<-h.c.tookOverSignal()
	h.c.stragglerAdoptions.Wait()

	// Assert: the failure is recorded, the merges were taken all the same,
	// and the takeover's review no longer leaves them to an adoption.
	if calls := h.merges.called(); !slices.Contains(calls, "adopt "+string(first)) {
		t.Fatalf("merge calls = %v, want the straggler's merges taken", calls)
	}
	if h.c.adoptionHandsMerges(first) {
		t.Fatal("adoptionHandsMerges = true after the failed straggler adoption handed the merges, want false")
	}
	var failed bool
	for _, rec := range levelRecords(records(h.log, opAdopt), "error") {
		if rec.Message == "a workspace whose handover never finished could not have its session adopted; it is served without one" {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("adopt ERROR records = %+v, want the failed straggler adoption recorded", levelRecords(records(h.log, opAdopt), "error"))
	}
}

// park parks WS as the ordinary lifecycle does.
func (h *harness) park(t *testing.T, ws ids.WorkspaceID) {
	t.Helper()
	if err := h.db.ParkSession(context.Background(), ws, "", time.Unix(1_700_000_000, 0)); err != nil {
		t.Fatalf("ParkSession: %v", err)
	}
}

// failingServingDB fails every serving read once told to.
type failingServingDB struct {
	State
	fail atomic.Bool
}

func (d *failingServingDB) Serving(ctx context.Context, ws ids.WorkspaceID) (*ids.InstanceID, error) {
	if d.fail.Load() {
		return nil, errors.New("disk gone")
	}
	return d.State.Serving(ctx, ws)
}

// TestACallAfterADeferredTransferIsAnsweredByWhoServes covers a participant's
// call that lost the race with the transfer's refusal: parked behind the
// daemon's own retry it waited out its caller's whole timeout.
func TestACallAfterADeferredTransferIsAnsweredByWhoServes(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, h *harness, db *failingServingDB, ws ids.WorkspaceID)
		want    error
		adopted bool
	}{
		{name: "the incumbent serves it again", want: ErrMidWorkRefused, arrange: func(t *testing.T, h *harness, _ *failingServingDB, ws ids.WorkspaceID) {
			if err := h.db.ClaimServing(context.Background(), ws, "daemon-outgoing-previous"); err != nil {
				t.Fatalf("ClaimServing: %v", err)
			}
		}},
		{name: "the refusal stands and nobody serves it yet", want: ErrMidWorkRefused, arrange: refusedByTest},
		{name: "the incumbent released it again", adopted: true, arrange: func(*testing.T, *harness, *failingServingDB, ids.WorkspaceID) {}},
		{name: "who serves it cannot be read", arrange: func(_ *testing.T, _ *harness, db *failingServingDB, _ ids.WorkspaceID) { db.fail.Store(true) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the daemon's own adoption was refused mid-work.
			db := &failingServingDB{}
			h := newHarness(t, func(d *Deps) { db.State = d.DB; d.DB = db })
			ws, _ := h.workspace(t)
			setAdoptErr(h.fleet, ws, fmt.Errorf("rollout: adopt %q: %w", ws, ErrMidWorkRefused))
			writeHeadlessManifest(t, h, ws)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if err := h.c.Join(ctx); err != nil {
				t.Fatalf("Join: %v", err)
			}
			h.clock.AwaitAsked(adoptRetryInitial)
			setAdoptErr(h.fleet, ws, nil)
			h.c.mu.Lock()
			h.c.rendezvous[ws].expected = Participants{Host: true}
			h.c.unlock()
			tt.arrange(t, h, db, ws)
			before := len(h.fleet.Adoptions())

			// Act: a call that parks is answered by the daemon's own retry.
			answer := make(chan error, 1)
			go func() { answer <- h.c.AdoptHost(ctx, ws) }()
			if tt.adopted {
				awaitRecord(t, h, opAdoptHost, "a participant called; it waits for the daemon's adoption of the workspace")
				h.clock.Advance(adoptRetryInitial)
			}
			err := <-answer

			// Assert
			if tt.adopted {
				if err != nil {
					t.Fatalf("AdoptHost = %v, want the released workspace adopted", err)
				}
				return
			}
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("AdoptHost = %v, want %v", err, tt.want)
			}
			if got := len(h.fleet.Adoptions()); got != before {
				t.Fatalf("adoptions went from %d to %d, want none begun by the call", before, got)
			}
			failed := hasRecord(h, opAdoptHost, "error", "could not read who serves a workspace whose transfer was deferred")
			if failed != (tt.want == nil) {
				t.Fatalf("failed read on record = %v, want %v; records %+v", failed, tt.want == nil, h.log.Records())
			}
		})
	}
}

// refusedByTest leaves the refusal marker standing with the serving row
// released.
func refusedByTest(t *testing.T, h *harness, _ *failingServingDB, ws ids.WorkspaceID) {
	refusedBySuccessor(t, h, ws)
}

// A shortage at the manifest's read costs the joining daemon a backoff, never
// its wait for the manifest.
func TestAwaitManifestOutlivesAShortageAtTheManifestsRead(t *testing.T) {
	// Arrange: the read is refused once, then answers no manifest.
	h := newHarness(t)
	reads := make(chan struct{}, 8)
	refused := false
	h.c.readManifest = func(path string) (Manifest, bool, error) {
		defer func() { reads <- struct{}{} }()
		if !refused {
			refused = true
			return Manifest{}, false, &os.PathError{Op: "open", Path: path, Err: syscall.ENFILE}
		}
		return ReadManifest(path)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); h.c.awaitManifest(ctx) }()

	// Act
	<-reads
	h.clock.AwaitArmed(hostshortage.Backoff(1))
	h.clock.Advance(hostshortage.Backoff(1))
	<-reads

	// Assert: the wait still stands after the second read, and ends with its context.
	select {
	case <-done:
		t.Fatal("the wait for the manifest ended on a shortage")
	default:
	}
	cancel()
	<-done
}

// refusedOnce answers a call that a shortage refuses the first time.
func refusedOnce(then func(context.Context) error) func(context.Context) error {
	var refused atomic.Bool
	return func(ctx context.Context) error {
		if refused.CompareAndSwap(false, true) {
			return syscall.ENFILE
		}
		return then(ctx)
	}
}

// A shortage on the way to the takeover costs it a backoff: ended there, the
// joining daemon served with no daemon.addr naming it.
func TestTheTakeoverOutlivesAShortage(t *testing.T) {
	tests := []struct {
		name   string
		refuse func(*Deps)
	}{
		{name: "at the boot claim's wait", refuse: func(d *Deps) { d.AwaitBootClaim = refusedOnce(d.AwaitBootClaim) }},
		{name: "at the write of daemon.addr", refuse: func(d *Deps) { d.WriteDaemonAddr = refusedOnce(d.WriteDaemonAddr) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the incumbent has exited.
			h := newHarness(t, tt.refuse)
			close(h.claimFree)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})

			// Act
			go func() { defer close(done); h.c.awaitIncumbentExit(ctx) }()
			h.clock.AwaitArmed(hostshortage.Backoff(1))
			h.clock.Advance(hostshortage.Backoff(1))
			<-done

			// Assert
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.addrWrites != 1 {
				t.Fatalf("daemon.addr writes = %d, want the one after the shortage", h.addrWrites)
			}
		})
	}
}

// A shutdown during the shortage's wait is no failed write: the retry already
// recorded the refusal, and an adoption's own context never ends.
func TestAShutdownDuringTheAddressWritesShortageIsNoSecondError(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) { d.WriteDaemonAddr = refusedOnce(d.WriteDaemonAddr) })
	done := make(chan struct{})

	// Act
	go func() { defer close(done); h.c.advertise(context.Background(), nil) }()
	h.clock.AwaitArmed(hostshortage.Backoff(1))
	h.endLifetime()
	<-done

	// Assert
	errs := 0
	for _, r := range h.log.Records() {
		if r.Level == dlog.LevelError {
			errs++
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if errs != 1 || h.addrWrites != 0 {
		t.Fatalf("%d ERRORs and %d writes, want the refusal's one record and no write", errs, h.addrWrites)
	}
}

func TestJoinOutlivesAShortageAtTheManifestsFirstRead(t *testing.T) {
	// Arrange: a manifest naming a headless workspace, its first read refused.
	adopted := make(chan ids.WorkspaceID, 4)
	h := harnessSignallingAdoptions(t, adopted)
	ws, _ := h.workspace(t)
	writeHeadlessManifest(t, h, ws)
	var refused atomic.Bool
	h.c.readManifest = func(path string) (Manifest, bool, error) {
		if refused.CompareAndSwap(false, true) {
			return Manifest{}, false, &os.PathError{Op: "open", Path: path, Err: syscall.ENFILE}
		}
		return ReadManifest(path)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Act
	err := h.c.Join(ctx)

	// Assert
	if err != nil {
		t.Fatalf("Join = %v, want it to outlive the shortage", err)
	}
	select {
	case got := <-adopted:
		if got != ws {
			t.Fatalf("adopted %q, want the headless workspace %q", got, ws)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the headless workspace was never adopted")
	}
}

// TestAnEmacsTheAnnouncementDidNotCountWaitsForTheAdoption pins an Emacs that
// opened a workspace's stream just after the announcement: it joins the
// adoption like any other, rather than being refused (four workspaces,
// 2026-12-25), and fills no slot of its own.
func TestAnEmacsTheAnnouncementDidNotCountWaitsForTheAdoption(t *testing.T) {
	// Arrange
	h := newHarness(t)
	ws, _ := h.workspace(t)
	adopting := make(chan struct{})
	release := make(chan struct{})
	h.fleet.onAdopt = func(ids.WorkspaceID) { close(adopting); <-release }
	arm(t, h, ws, Participants{Web: true})
	<-adopting

	// Act
	answered := make(chan error, 1)
	go func() { answered <- h.c.AdoptHost(context.Background(), ws) }()
	select {
	case err := <-answered:
		t.Fatalf("AdoptHost answered %v while the adoption was still running", err)
	default:
	}
	close(release)

	// Assert
	if err := <-answered; err != nil {
		t.Fatalf("AdoptHost = %v, want the adoption's success", err)
	}
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if e := h.c.rendezvous[ws]; e != nil && e.hostCalled {
		t.Fatal("an uncounted Emacs filled the host's slot")
	}
}

// finishAsALandingDoes finishes WS, which frees its serving row before anything
// else of it is torn down.
func finishAsALandingDoes(t *testing.T, h *harness, ws ids.WorkspaceID) {
	t.Helper()
	if err := h.db.MarkFinished(context.Background(), ws, workspacestate.Finish{At: instant, By: workspacestate.FinishByAgent, Outcome: workspacestate.OutcomeLanded}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}
}

// TestAFinishedWorkspaceIsTakenUpOnItsRecordAlone: its finish freed the row in
// the middle of its teardown, so nothing is claimed and no shim is dialed, and
// what was handed over with it is taken up all the same.
func TestAFinishedWorkspaceIsTakenUpOnItsRecordAlone(t *testing.T) {
	tests := []struct {
		name string
		// arrange makes WS finish: before its adoption, or under its dial.
		arrange    func(*testing.T, *harness, ids.WorkspaceID)
		wantDialed bool
	}{
		{name: "finished before it was claimed", arrange: finishAsALandingDoes},
		{name: "finished between the claim and the dial", wantDialed: true, arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
			h.fleet.adoptErr[ws] = fmt.Errorf("claim serving: %w", workspacestate.ErrFinished)
			h.fleet.onAdopt = func(ids.WorkspaceID) { finishAsALandingDoes(t, h, ws) }
		}},
		{name: "finished under the dial, its shim stopped by the finish", wantDialed: true, arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
			h.fleet.adoptErr[ws] = errFake
			h.fleet.onAdopt = func(ids.WorkspaceID) { finishAsALandingDoes(t, h, ws) }
		}},
		{name: "finished as the dial ended", wantDialed: true, arrange: func(t *testing.T, h *harness, ws ids.WorkspaceID) {
			h.fleet.onAdopt = func(ids.WorkspaceID) { finishAsALandingDoes(t, h, ws) }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			// The last daemon stops every leftover shim too, so an older one lives.
			h := newHarness(t, withBootClaimHeld)
			ws, _ := h.linkedWorkspace(t)
			hold := ids.LeaseID("abe49b83e6aa4b00")
			carryFor(t, h, ws, Carry{Hold: &hold, ReadsFinished: true})
			h.fleet.leftover = map[ids.WorkspaceID]bool{ws: true}
			tt.arrange(t, h, ws)

			// Act
			arm(t, h, ws, Participants{})

			// Assert: a shim dialed here is stopped here, as the finish may have
			// looked for one before it was held.
			if stopped := !h.fleet.leftover[ws]; stopped != tt.wantDialed {
				t.Fatalf("the shim was stopped %v, want %v", stopped, tt.wantDialed)
			}
			if dialed := countOf(h.order.Taken(), "adopt") > 0; dialed != tt.wantDialed {
				t.Fatalf("steps = %v, want a dial %v", h.order.Taken(), tt.wantDialed)
			}
			if owner, err := h.db.Serving(context.Background(), ws); err != nil || owner != nil {
				t.Fatalf("serving = %v (%v), want nobody serving a finished workspace", owner, err)
			}
			if holds := h.DrainedHolds(); len(holds) != 1 || holds[0] == nil || *holds[0] != hold {
				t.Fatalf("drained holds = %v, want the carried one", holds)
			}
			if exists(t, h.c.carryPath(ws)) {
				t.Fatal("the carry is still on disk, want it consumed")
			}
			if standing := h.c.Standing(ws); standing != StandingOwned {
				t.Fatalf("Standing = %v, want the finished workspace answered for here", standing)
			}
			if errs := levelRecords(records(h.log, opAdopt), "error"); len(errs) != 0 {
				t.Fatalf("records = %+v, want no ERROR", errs)
			}
		})
	}
}

// TestAnAdoptionWhoseDrainFails covers the three ends of the carried hold's
// release: the carry is kept exactly when the hold it names still stands.
func TestAnAdoptionWhoseDrainFails(t *testing.T) {
	tests := []struct {
		name      string
		finished  bool
		err       error
		wantCarry bool
		wantOwned bool
		wantError string
	}{
		{name: "the hold still stands, so the carry that names it is kept", err: errFake, wantCarry: true,
			wantError: "could not drain the held intake; the carry that names its hold is kept for the retry"},
		{name: "the hold of an open workspace is gone, so its carry goes too", err: state.ErrNotFound,
			wantError: "the hold the carry names was already released"},
		{name: "the incumbent released the finished workspace's hold first", finished: true, err: state.ErrNotFound, wantOwned: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, func(d *Deps) {
				// The armed adoption waits for its host, so the test's own is
				// the only one that runs.
				d.AdoptAwaitsParticipants = true
				d.DrainIntake = func(context.Context, ids.WorkspaceID, *ids.LeaseID) error {
					return fmt.Errorf("release the hold: %w", tt.err)
				}
			})
			ws, _ := h.linkedWorkspace(t)
			hold := ids.LeaseID("abe49b83e6aa4b00")
			carryFor(t, h, ws, Carry{Hold: &hold, ReadsFinished: true})
			arm(t, h, ws, Participants{Host: true})
			if tt.finished {
				finishAsALandingDoes(t, h, ws)
			}

			// Act
			err := h.c.adopt(context.Background(), ws, "test")

			// Assert
			if (err == nil) != tt.wantOwned {
				t.Fatalf("adopt = %v, want adopted %v", err, tt.wantOwned)
			}
			if got := exists(t, h.c.carryPath(ws)); got != tt.wantCarry {
				t.Fatalf("the carry is on disk %v, want %v", got, tt.wantCarry)
			}
			if tt.wantError != "" && !hasRecord(h, opAdopt, "error", tt.wantError) {
				t.Fatalf("records = %+v, want %q at ERROR", records(h.log, opAdopt), tt.wantError)
			}
		})
	}
}

// TestAFinishedWorkspaceOfAnOlderIncumbentHasItsRowClaimedUntilItIsGone: an
// incumbent of a build that knows no other sign reads the serving row alone,
// and waited its whole window on a row nobody claimed.
func TestAFinishedWorkspaceOfAnOlderIncumbentHasItsRowClaimedUntilItIsGone(t *testing.T) {
	// Arrange
	h := newHarness(t, withBootClaimHeld)
	ws, _ := h.linkedWorkspace(t)
	hold := ids.LeaseID("abe49b83e6aa4b00")
	carryFor(t, h, ws, Carry{Hold: &hold})
	finishAsALandingDoes(t, h, ws)

	// Act
	arm(t, h, ws, Participants{})
	claimed, claimedErr := h.db.Serving(context.Background(), ws)
	takeOver(h)
	released, releasedErr := h.db.Serving(context.Background(), ws)

	// Assert
	if claimedErr != nil || claimed == nil || *claimed != selfInstance {
		t.Fatalf("serving once adopted = %v (%v), want the row claimed for the older incumbent to read", claimed, claimedErr)
	}
	if dialed := h.fleet.Adoptions(); len(dialed) != 0 {
		t.Fatalf("adoptions = %v, want no dial of a finished workspace's shim", dialed)
	}
	if releasedErr != nil || released != nil {
		t.Fatalf("serving after the takeover = %v (%v), want nobody serving a finished workspace", released, releasedErr)
	}
	if !hasRecord(h, opReleaseGone, "info", "the takeover released the serving rows of finished workspaces, claimed for an older build's daemon to read") {
		t.Fatalf("records = %+v, want the release at INFO", records(h.log, opReleaseGone))
	}
}

// TestAFinishedWorkspaceTakenUpByTheLastDaemonIsSettledAtOnce: the takeover's
// release and its look for leftover shims are over, so the adoption makes both.
func TestAFinishedWorkspaceTakenUpByTheLastDaemonIsSettledAtOnce(t *testing.T) {
	tests := []struct {
		name          string
		noElders      bool
		readsFinished bool
		wantClaimed   bool
		wantStopped   bool
	}{
		{name: "the last daemon, for an older incumbent's carry", noElders: true, wantStopped: true},
		{name: "the last daemon, for this build's carry", noElders: true, readsFinished: true, wantStopped: true},
		{name: "a daemon beside an older one leaves both to the takeover", wantClaimed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the armed adoption waits for its host, so the test's own is
			// the only one that runs.
			h := newHarness(t, withBootClaimHeld, func(d *Deps) { d.AdoptAwaitsParticipants = true })
			ws, _ := h.linkedWorkspace(t)
			hold := ids.LeaseID("abe49b83e6aa4b00")
			carryFor(t, h, ws, Carry{Hold: &hold, ReadsFinished: tt.readsFinished})
			arm(t, h, ws, Participants{Host: true})
			finishAsALandingDoes(t, h, ws)
			h.fleet.leftover = map[ids.WorkspaceID]bool{ws: true}
			h.c.noElders = tt.noElders

			// Act
			err := h.c.adopt(context.Background(), ws, "test")

			// Assert
			if err != nil {
				t.Fatalf("adopt: %v", err)
			}
			if owner, err := h.db.Serving(context.Background(), ws); err != nil || (owner != nil) != tt.wantClaimed {
				t.Fatalf("serving = %v (%v), want the row claimed %v", owner, err, tt.wantClaimed)
			}
			if stopped := !h.fleet.leftover[ws]; stopped != tt.wantStopped {
				t.Fatalf("the leftover shim was stopped %v, want %v", stopped, tt.wantStopped)
			}
		})
	}
}

// releaseSeenDB runs SEEN as the finished workspaces' rows are released.
type releaseSeenDB struct {
	State
	seen func()
}

func (d releaseSeenDB) ReleaseFinishedServing(ctx context.Context, instance ids.InstanceID) ([]sessionstate.ServingRelease, error) {
	d.seen()
	return d.State.ReleaseFinishedServing(ctx, instance)
}

// TestTheLastDaemonIsMarkedAloneBeforeItReleasesFinishedRows: an adoption that
// claims a row after the release is told by the mark to give the row up itself.
func TestTheLastDaemonIsMarkedAloneBeforeItReleasesFinishedRows(t *testing.T) {
	// Arrange
	h := newHarness(t)
	var marked []bool
	h.c.deps.DB = releaseSeenDB{State: h.c.deps.DB, seen: func() {
		h.c.mu.Lock()
		defer h.c.mu.Unlock()
		marked = append(marked, h.c.noElders)
	}}

	// Act
	takeOver(h)

	// Assert
	if !slices.Equal(marked, []bool{true}) {
		t.Fatalf("marked alone at each release = %v, want one release after the mark", marked)
	}
}

// failingFinishedReleaseDB fails the release of the finished workspaces' rows.
type failingFinishedReleaseDB struct{ State }

func (failingFinishedReleaseDB) ReleaseFinishedServing(context.Context, ids.InstanceID) ([]sessionstate.ServingRelease, error) {
	return nil, errFake
}

func TestAFailedReleaseOfFinishedServingRowsIsRecorded(t *testing.T) {
	// Arrange
	h := newHarness(t, func(d *Deps) { d.DB = failingFinishedReleaseDB{State: d.DB} })
	ws := orphan(t, h)

	// Act
	takeOver(h)

	// Assert
	if !hasRecord(h, opReleaseGone, "error", "could not release the finished workspaces' serving rows; the takeover goes on") {
		t.Fatalf("records = %+v, want the failed release at ERROR", records(h.log, opReleaseGone))
	}
	if got := h.fleet.Adoptions(); !slices.Equal(got, []ids.WorkspaceID{ws}) {
		t.Fatalf("adoptions = %v, want the takeover to go on", got)
	}
}
