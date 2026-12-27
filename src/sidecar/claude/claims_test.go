package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

// shellClaim is the claim the shim wrote for task b1: run call-1, whose
// launching call is on record in `owner`'s book ("" when it is not yet).
func shellClaim(owner string) *storev1.ShellRunClaimed {
	claimed := &storev1.ShellRunClaimed{Claim: &storev1.ShellRunClaim{
		VendorTaskId: "b1",
		Run:          &conversationv1.AgentActivityId{Value: "call-1"},
	}}
	if owner != "" {
		claimed.Owner = &conversationv1.AgentId{Value: owner}
	}
	return claimed
}

// claimsHarness is a live session "sess-1" whose transcript is watched, and a
// held shell spool b1 no transcript line claimed, after one cycle.
func claimsHarness(t *testing.T, store *fakeStore) (*harness, string) {
	t.Helper()
	h := newHarness(t, store)
	h.transcript(t, "sess-1", promptLine)
	spool := h.spoolFile(t, "b1", "hello\n")
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("the spool was read before any claim named it")
	}
	return h, spool
}

func TestAHeldShellSpoolIsReadOnceTheShimsClaimNamesItsRun(t *testing.T) {
	// Arrange: the shim claimed b1 for a call booked in the session's own book.
	h, spool := claimsHarness(t, &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("sess-1")}})

	// Act.
	h.sc.rescan()

	// Assert: claimed as that run's spawn, with the book's attribution.
	watched, ok := h.sc.watchers[spool]
	if !ok {
		t.Fatal("the claimed spool was not read")
	}
	if watched.target.WorkspaceDir != h.workspace || watched.target.ClaudeSessionID != "sess-1" {
		t.Fatalf("spool attribution = %+v, want the owning book's workspace and session", watched.target)
	}
	if got := h.sc.owners.activityFor("b1"); got != "call-1" {
		t.Fatalf("owner run = %q, want call-1", got)
	}
	// The spawn's own record names the claim it was learned of from, and the
	// spool's claim that it ends the hold: neither fact has a second record.
	if got := ctxString(t, h.requireOnce(t, "record-spawn", ""), "reason"); got != spawnFromShimClaim {
		t.Fatalf("record-spawn reason = %q, want %q", got, spawnFromShimClaim)
	}
	if got := ctxString(t, h.requireOnce(t, "spool-claim", ""), "reason"); got != reasonSpoolReleased {
		t.Fatalf("spool-claim reason = %q, want %q", got, reasonSpoolReleased)
	}
	h.requireNone(t, "shell-run-claim", "")
}

// A RESTARTED SIDECAR REBUILDS ITS SHELL TRACKING FROM THE STORE. The launch
// that claimed a spool lies before the restarted reader's rewind point, so no
// transcript line claims it again, and the spool is startup backlog; the
// shim's durable claim is what brings it back under a tailer, whose terminal
// or LOST conclusion then closes the run. On 2026-09-30 a spool orphaned this
// way kept its run open in the store and held a daemon restart for minutes.
func TestARestartedSidecarReadsABacklogShellSpoolTheStoreClaims(t *testing.T) {
	// Arrange: the spool was last written well before this process started.
	h := newHarness(t, &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("sess-1")}})
	h.transcript(t, "sess-1", promptLine)
	spool := h.spoolFile(t, "b1", "[killed]\n")
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(spool, past, past); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	// Act.
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("the backlog spool the store claims was not read")
	}
	if got := h.sc.owners.activityFor("b1"); got != "call-1" {
		t.Fatalf("owner run = %q, want call-1", got)
	}
}

func TestAShellClaimWhoseCallIsNotOnRecordLeavesTheSpoolHeld(t *testing.T) {
	// Arrange.
	h, spool := claimsHarness(t, &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("")}})

	// Act.
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("a spool whose claim names no book was read")
	}
	if _, pending := h.sc.unclaimedShells["b1"]; !pending {
		t.Fatal("the spool is no longer asked about; it must stay held and be asked again")
	}
}

func TestAShellClaimWhoseBookIsNotAttributedLeavesTheSpoolHeld(t *testing.T) {
	// Arrange: the claim names a book whose transcript this reader never watched.
	h, spool := claimsHarness(t, &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("agent-elsewhere")}})

	// Act.
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("a spool whose owning book is not attributed was read")
	}
}

func TestNoHeldShellSpoolAsksTheStoreNothing(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h := newHarness(t, store)
	h.transcript(t, "sess-1", promptLine)
	if err := h.sc.beginCycle(); err != nil {
		t.Fatalf("beginCycle: %v", err)
	}

	// Act.
	h.sc.rescan()

	// Assert.
	if len(store.claimsAsked) != 0 {
		t.Fatalf("claims asked = %v, want none with no held shell spool", store.claimsAsked)
	}
}

func TestAHeldShellSpoolIsAskedForByItsTaskID(t *testing.T) {
	// Arrange.
	store := &fakeStore{}
	h, _ := claimsHarness(t, store)

	// Act.
	h.sc.rescan()

	// Assert.
	if len(store.claimsAsked) != 1 || len(store.claimsAsked[0]) != 1 || store.claimsAsked[0][0] != "b1" {
		t.Fatalf("claims asked = %v, want [[b1]]", store.claimsAsked)
	}
}

func TestASpoolALaunchClaimedIsNotAskedAbout(t *testing.T) {
	// Arrange: the transcript's own launch claims b1.
	store := &fakeStore{}
	h, _ := claimsHarness(t, store)
	h.sc.TaskSpawned("b1", "call-1", "sess-1", "", false, h.workspace, "workspace-id", "sess-1", noLaunch)
	h.sc.rescan()

	// Act.
	h.sc.rescan()

	// Assert: only the first pass, before the launch resolved it, asked.
	if len(store.claimsAsked) != 1 {
		t.Fatalf("claims asked %d time(s), want 1", len(store.claimsAsked))
	}
}

func TestAStoreThatCannotAnswerClaimsIsReportedAndClaimsNothing(t *testing.T) {
	// Arrange.
	store := &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("sess-1")}, claimsFail: "disk I/O error"}
	h, spool := claimsHarness(t, store)

	// Act.
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[spool]; watched {
		t.Fatal("a spool was claimed from a store that refused to answer")
	}
	h.requireOnce(t, "storeclient-shell-run-claims", "error")
}

// A CLAIM'S WAIT IS STATED ONCE, AT INFO, WHEN IT BEGINS OR ITS REASON
// CHANGES (2026-11-23): six shells of the work account's sessions waited for
// hours on books no watched transcript attributed, and every pass said so
// only verbosely, so nothing in the logs showed why their runs stayed live.
func TestAShellClaimsWaitIsStatedAtInfoOnlyWhenItBeginsOrChanges(t *testing.T) {
	tests := []struct {
		name       string
		owners     []string
		wantInfos  []string
		wantDebugs int
	}{
		{name: "a wait on an unattributed book, asked twice", owners: []string{"agent-elsewhere", "agent-elsewhere"},
			wantInfos: []string{claimWaitUnattributed}, wantDebugs: 1},
		{name: "a wait on an unrecorded launch, asked twice", owners: []string{"", ""},
			wantInfos: []string{claimWaitUnrecorded}, wantDebugs: 1},
		{name: "a wait whose reason changes is stated again", owners: []string{"", "agent-elsewhere"},
			wantInfos: []string{claimWaitUnrecorded, claimWaitUnattributed}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			store := &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim(tt.owners[0])}}
			h, _ := claimsHarness(t, store)

			// Act.
			for _, owner := range tt.owners {
				store.claims = []*storev1.ShellRunClaimed{shellClaim(owner)}
				h.sc.rescan()
			}

			// Assert.
			var infos []string
			debugs := 0
			for _, rec := range h.records(t) {
				if rec.Operation != "shell-run-claim" {
					continue
				}
				switch rec.Level {
				case "info":
					reason, _ := rec.Context["reason"].(string)
					infos = append(infos, reason)
				case "debug":
					debugs++
				}
			}
			if len(infos) != len(tt.wantInfos) || debugs != tt.wantDebugs {
				t.Fatalf("info reasons %v and %d debug records, want %v and %d", infos, debugs, tt.wantInfos, tt.wantDebugs)
			}
			for i := range infos {
				if infos[i] != tt.wantInfos[i] {
					t.Fatalf("info reasons = %v, want %v", infos, tt.wantInfos)
				}
			}
		})
	}
}

// claimOf is the shim's claim of task TASK for call RUN, booked by OWNER.
func claimOf(task, run, owner string) *storev1.ShellRunClaimed {
	claimed := shellClaim(owner)
	claimed.Claim.VendorTaskId, claimed.Claim.Run.Value = task, run
	return claimed
}

// THE WAITS ONE PASS BEGINS ARE ONE RECORD A REASON, naming every run
// (2026-12-26: each restart stated some 1,350 waiting claims a record each).
func TestTheWaitsOnePassBeginsAreOneRecordAReason(t *testing.T) {
	// Arrange: four spools are held. Three claims wait on books nobody
	// attributed, and one on its launch.
	store := &fakeStore{}
	h, spool := claimsHarness(t, store)
	for _, task := range []string{"b2", "b3", "b4"} {
		h.spoolFile(t, task, "hello\n")
	}
	h.sc.rescan()
	store.claims = []*storev1.ShellRunClaimed{
		claimOf("b1", "call-1", "agent-x"), claimOf("b2", "call-2", "agent-y"),
		claimOf("b3", "call-3", "agent-x"), claimOf("b4", "call-4", ""),
	}

	// Act: the second pass finds them waiting still.
	h.sc.rescan()
	h.sc.rescan()

	// Assert.
	infos := h.opsAt(t, opShellRunClaim, "info")
	if len(infos) != 2 {
		t.Fatalf("info records = %+v, want one a reason", infos)
	}
	want := map[string]any{
		"component": "sidecar-test", "reason": claimWaitUnattributed, "count": float64(3),
		"books": []any{
			map[string]any{"owner": "agent-x", "dir": filepath.Dir(spool), "runs": map[string]any{"b1": "call-1", "b3": "call-3"}},
			map[string]any{"owner": "agent-y", "dir": filepath.Dir(spool), "runs": map[string]any{"b2": "call-2"}},
		},
	}
	if !reflect.DeepEqual(infos[0].Context, want) {
		t.Fatalf("context = %v\nwant %v", infos[0].Context, want)
	}
	if got := ctxString(t, infos[1], "task_id"); got != "b4" {
		t.Fatalf("the lone wait's task = %q, want b4 in a record of its own", got)
	}
	if standing := h.opsAt(t, opShellRunClaim, "debug"); len(standing) != 4 {
		t.Fatalf("debug records = %d, want one for each wait that stood", len(standing))
	}
}

func TestWaitsByBookWritesWhatABooksRunsShareOnce(t *testing.T) {
	// Act.
	got := waitsByBook([]claimWait{
		{taskID: "b1", run: "call-1", owner: "agent-x", path: "/tasks/b1.output"},
		{taskID: "b2", run: "call-2", owner: "agent-x", path: "/tasks/b2.output"},
		{taskID: "b3", run: "call-3", owner: "agent-x", path: "/other/b3.output"},
	})

	// Assert.
	want := []bookWaits{
		{Owner: "agent-x", Dir: "/tasks", Runs: map[string]string{"b1": "call-1", "b2": "call-2"}},
		{Owner: "agent-x", Dir: "/other", Runs: map[string]string{"b3": "call-3"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("waitsByBook = %+v, want %+v", got, want)
	}
}

func TestAClaimedSpoolForgetsItsWait(t *testing.T) {
	// Arrange: the claim waits on an unattributed book, then names the
	// session's own.
	store := &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("agent-elsewhere")}}
	h, spool := claimsHarness(t, store)
	h.sc.rescan()
	store.claims = []*storev1.ShellRunClaimed{shellClaim("sess-1")}

	// Act.
	h.sc.rescan()

	// Assert.
	if _, watched := h.sc.watchers[spool]; !watched {
		t.Fatal("the claimed spool was not read")
	}
	if reason, waiting := h.sc.claimWaits["b1"]; waiting {
		t.Fatalf("claim wait = %q after the claim, want none", reason)
	}
}

// notifiedElsewhere is a live session, and the notification of shell b1, whose
// launch this process never read and whose spool is gone.
func notifiedElsewhere(t *testing.T, store *fakeStore) *harness {
	t.Helper()
	h := newHarness(t, store)
	h.transcript(t, "sess-1", promptLine)
	h.begin(t)
	h.sc.ShellConcluded("b1", "completed", 1700)
	if got := terminalsFor(store.writes, "call-1"); len(got) != 0 {
		t.Fatalf("terminals = %v before anything named the run, want none", got)
	}
	return h
}

func TestANotifiedShellNoLaunchNamesEndsOnTheStoresClaim(t *testing.T) {
	// Arrange.
	store := &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("sess-1")}}
	h := notifiedElsewhere(t, store)

	// Act.
	h.sc.rescan()

	// Assert.
	got := terminalsFor(store.writes, "call-1")
	if len(got) != 1 || got[0].GetCompleted().GetOutput().GetNotObserved() == nil {
		t.Fatalf("terminals = %v, want the notification's, its output not observed: %s", got, h.logText())
	}
}

func TestAStoppedShellNoLaunchNamesEndsOnTheStoresClaim(t *testing.T) {
	// Arrange.
	store := &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("sess-1")}}
	h := newHarness(t, store)
	h.transcript(t, "sess-1", promptLine)
	h.begin(t)
	h.sc.TaskStopped("b1")

	// Act.
	h.sc.rescan()

	// Assert.
	if cut := interruptedFor(store.writes, "call-1"); cut.GetByUser() == nil {
		t.Fatalf("no cancelled terminal was written: %s", h.logText())
	}
}

func TestAMissingClaimIsAskedForAgain(t *testing.T) {
	// Arrange: the shim writes the claim only after the first question, as when the
	// store has just come back.
	store := &fakeStore{}
	h := notifiedElsewhere(t, store)
	h.sc.rescan()
	if len(store.claimsAsked) != 1 {
		t.Fatalf("precondition: claims asked = %v, want one question", store.claimsAsked)
	}
	store.claims = []*storev1.ShellRunClaimed{shellClaim("sess-1")}

	// Act.
	h.sc.rescan()

	// Assert.
	if got := terminalsFor(store.writes, "call-1"); len(got) != 1 {
		t.Fatalf("terminals = %v, want the notification's: %s", got, h.logText())
	}
}

func TestAClaimTheStoreCouldNotReadIsAskedForAgain(t *testing.T) {
	// Arrange.
	store := &fakeStore{claims: []*storev1.ShellRunClaimed{shellClaim("sess-1")}, claimsFail: "disk I/O error"}
	h := notifiedElsewhere(t, store)
	h.sc.rescan()
	if h.sc.cursors != nil {
		t.Fatal("precondition: production goes on with a store that could not answer")
	}
	store.claimsFail = ""

	// Act.
	h.begin(t)
	h.sc.sweep()

	// Assert.
	if got := terminalsFor(store.writes, "call-1"); len(got) != 1 {
		t.Fatalf("terminals = %v, want the notification's: %s", got, h.logText())
	}
}

func TestNoClaimIsAskedForAnEndBeforeTheFirstScan(t *testing.T) {
	// Arrange: the launch may still be read out of the turn in progress.
	h := newHarness(t, &fakeStore{})
	h.sc.ShellConcluded("b1", "completed", 1700)

	// Act.
	got := h.sc.claimsOwed()

	// Assert.
	if len(got) != 0 {
		t.Fatalf("claims owed = %v, want none", got)
	}
}
