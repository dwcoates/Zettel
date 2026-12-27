//go:build integration

package integration

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	shimv1 "zettel/proto/shim/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/userenv"
	"zettel/shared/stateroot"

	"connectrpc.com/connect"
)

// ---- UpdateShutdownSchedule ----

// TestUpdateShutdownScheduleNowLeavesNoShimBehindEvenAtAPermissionGate is the
// process-tree half of the host's stop, and the defect it pins was MEASURED:
// over one 24-scenario Emacs e2e run the reaper found 17 leaked `zettel`
// processes, 24 leaked shims and 48 leaked `shim-lock` holders, and the
// container's memory climbed from 0.5 GiB to 3.1 GiB across a full run.
//
// ONE STOP MEETS A SHIM IN EACH STATE THAT ONCE OUTLIVED IT OR SLOWED IT:
//   - gated: a turn is in flight and a permission ask stands unanswered, so the
//     workspace never falls free on its own. A stop that waited for freeness
//     would wait forever; `now` waits for none.
//   - finished: a turn ran and concluded, the session's watches still standing.
//     Its stop must ride no bound.
//   - starting: a shim spawned and still coming up is in no session map, so a
//     walk over the workspaces steps past it. One such shim outlived its daemon
//     by more than 10 seconds, holding the workspace lock.
//
// THE STAND-DOWN IS THIS DAEMON'S OWN ACT, so the gated and the finished
// workspaces write no WARN or ERROR: the supervisor's latch goes up before any
// shim is ended, and every exit the walk causes reads as one this daemon
// ordered. The sweep StartDaemon armed asserts that with no operation declared
// for either; the starting one's abandoned spawn declares its own.
func TestUpdateShutdownScheduleNowLeavesNoShimBehindEvenAtAPermissionGate(t *testing.T) {
	t.Parallel()
	// Arrange: a live session parked at a permission gate.
	gated := newOpened(t, harness.Opts{})
	d := gated.d
	gated.shim.ExpectStartSession()
	feed := gated.watchRootFeed()
	gated.submit("do the thing", "k-stop-at-a-gate", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT)
	gated.shim.PushAgentFrame(mainAgent, updateFrame(mainAgent, &conversationv1.AgentUpdate{
		Update: &conversationv1.AgentUpdate_Permission{Permission: openPermission("perm-stop", "act-stop")},
	}))
	awaitRow(t, gated, feed, "the standing permission card", func(r *frontendv1.FeedRow) bool {
		return r.GetPermission() != nil
	})
	// Arrange: a session whose one turn has ended.
	finished := drainOpenWorkspace(t, d)
	finished.shim.ExpectStartSession()
	concludeFirstTurn(t, finished)
	// Arrange: a shim that withholds its opening diagnostics, which is the
	// window a real spawn spends dialing its shim, so the start blocks inside
	// its bring-up.
	repo := harness.NewRepo(t)
	starting := &fixture{d: d, repo: repo, ws: harness.Register(t, d, worktreeOf(t, repo, "ws")), t: t}
	d.ExpectWarningsFor(starting.ws,
		"daemon.shimclient.standdown", "daemon.shimclient.spawn",
		"daemon.shimclient.exit", "daemon.shimclient.redial",
		"daemon.workspace.bring_up", "daemon.workspace.restart",
		"daemon.health.session", "daemon.health.open_fault",
	)
	d.WriteShimProfile(starting.ws.GetDir(), harness.ShimProfile{DelayDiagnostics: true})
	// AN OPEN STARTS NO SHIM (owner ruling, 2026-10-28): the start under test
	// is the restart's.
	if opened, err := d.Client().OpenWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.OpenWorkspaceRequest{Workspace: starting.ws})); err != nil || opened.Msg.GetSuccess() == nil {
		t.Fatalf("OpenWorkspace = (%v, %v), want a success", opened, err)
	}
	type answer struct {
		resp *connect.Response[zettelv1.RestartWorkspaceResponse]
		err  error
	}
	started := make(chan answer, 1)
	go func() {
		resp, err := d.Client().RestartWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.RestartWorkspaceRequest{Workspace: starting.ws}))
		started <- answer{resp, err}
	}()
	// The fake binds its control listener at startup, so this returns as soon
	// as the PROCESS is up, long before any diagnostics it is withholding.
	startingPID := d.Shim(starting.ws).Info().PID
	if startingPID == 0 {
		t.Fatal("the fake shim reported no pid; this test has no process to observe")
	}
	if before := d.StrayPIDs(); len(before) == 0 {
		t.Fatal("no process names this run's state directory before the stop, so this test could pass without reclaiming anything")
	}

	// Act: exactly what Emacs sends.
	resp, err := d.Client().UpdateShutdownSchedule(d.Ctx(), connect.NewRequest(&zettelv1.UpdateShutdownScheduleRequest{
		Action: &zettelv1.UpdateShutdownScheduleRequest_Now{Now: &zettelv1.UpdateShutdownScheduleNow{
			Reason: drainReasonOperator("emacs"),
		}},
	}))

	// Assert: the proto's `now` has exactly one outcome arm, success, and the
	// daemon and its whole tree go with it.
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("UpdateShutdownSchedule{now} = (%v, %v), want a success", resp, err)
	}
	d.AwaitProcessExit(startingPID)
	d.AwaitExit()
	t.Run("no process outlives the daemon", func(t *testing.T) {
		// The stand-down SIGKILLs each shim's whole process group and waits for
		// the reap before it returns, so nothing is left the moment the daemon
		// has gone: ONE READ, NO POLL. The listing skips a process that has
		// exited.
		requireNoStrays(t, d, "the host's stop left them alive — a shim outliving its daemon holds the workspace lock that refuses the next session")
	})
	// IT READS THE BOUNDS FROM THE LOG, NOT THE CLOCK. Every bound the exit can
	// ride reports itself at WARN or worse, which the sweep fails on; the one
	// that reports at INFO is asserted absent here.
	t.Run("the stop after a finished turn rides no bound", func(t *testing.T) {
		for _, r := range harness.ReadCumulativeWorkspaceLog(t, finished.ws.GetDir(), "daemon") {
			if r.Message == killDidNotAnswer {
				t.Errorf("the stop after a completed turn rode the session kill's bound: %+v", r)
			}
		}
	})
	t.Run("the start cut short is refused by the daemon, not by its exit", func(t *testing.T) {
		// The caller is TOLD, through the verb's own refusal arm. A transport
		// error would be the answer cut off by the exit, and the caller would
		// have no idea whether a session came up.
		got := <-started
		if got.err != nil {
			t.Fatalf("the start during the stand-down = transport error %v, want the daemon's own refusal", got.err)
		}
		if got.resp.Msg.GetError().GetRelaunchFailed() == nil {
			t.Fatalf("the start after its shim was stood down mid-bring-up = %v, want RestartWorkspaceError.relaunch_failed", got.resp.Msg)
		}
	})
}

// killDidNotAnswer is the INFO record of a session kill the shim did not
// answer inside a stand-down this daemon ordered: the one bound the exit can
// ride without a WARN.
const killDidNotAnswer = "the session kill did not answer; stopping the process anyway"

// ---- Drain intake and exit ----

// TestTheDaemonExitsAfterTheInFlightTurnEndsDuringADrainAndNeverInterruptsTheVendor
// is the SCHEDULED drain's bargain, stated by the proto:
// UpdateShutdownScheduleSchedule is "drain then exit at/after this instant:
// finish in-flight turns, hold new prompts, exit when quiet". Waiting the turn
// out is what "finish in-flight turns" means, and the wait is the whole
// mechanism — the drain never interrupts the vendor to get there.
//
// IT DRIVES A SCHEDULE, NOT `now`. It used to send
// UpdateShutdownSchedule{now} and then assert these same schedule properties,
// which contradicts that arm's own proto sentence ("Exit now: stop accepting
// work, flush in-flight writes, go") and the drain controller's own
// ShutdownNow ("takes no lease and waits for no freeness"). It passed only
// because harness.Daemon.Exited() read the daemon's unreaped ZOMBIE as still
// running: the daemon it asserted was "still up" had already exited. `now`'s
// contract is covered by the test above it.
func TestTheDaemonExitsAfterTheInFlightTurnEndsDuringADrainAndNeverInterruptsTheVendor(t *testing.T) {
	t.Parallel()
	// Arrange: a turn in flight when the drain's deadline passes.
	f := newOpened(t, harness.Opts{})
	turn := f.submit("do the thing", "k-drain-now", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT).GetSuccess().GetTurn().GetTurn().GetValue()
	if turn == "" {
		t.Fatal("SubmitPrompt minted no TurnId")
	}
	f.shim.ExpectStartTurn()

	// Act
	if _, err := f.d.Client().UpdateShutdownSchedule(f.d.Ctx(), connect.NewRequest(&zettelv1.UpdateShutdownScheduleRequest{
		Action: &zettelv1.UpdateShutdownScheduleRequest_Schedule{Schedule: &zettelv1.UpdateShutdownScheduleSchedule{
			AtMs:   time.Now().UnixMilli(),
			Reason: drainReasonOperator("draining now"),
		}},
	})); err != nil {
		t.Fatalf("UpdateShutdownSchedule{schedule} = error %v, want a success", err)
	}

	// Assert: the drain found the running turn, and waits for it.
	f.d.AwaitLogRecord(f.d.RunLogPath(), "the drain waiting for the running turn's workspace", func(r harness.LogRecord) bool {
		return r.Operation == opDrainFire && r.WorkspaceID == f.ws.GetId() &&
			r.Message == "waiting for a workspace to fall free; nothing is interrupted"
	})

	// Act: let the turn conclude.
	f.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))

	// Assert: the daemon exits once quiet.
	if code := f.d.AwaitExit(); code != 0 {
		t.Fatalf("the daemon's exit code after a drained shutdown = %d, want an orderly 0", code)
	}
	// Assert: neither the drain's end nor the exit came before the turn's end.
	// It is read off what the daemon wrote, once it has gone: an exit that
	// went without waiting wrote its records before the turn's.
	ended := firstRecord(t, harness.ReadLog(t, harness.WorkspaceLogPath(f.ws.GetDir(), "daemon")), "the turn's end", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.sessionwatcher.turn_ended" && r.Context["turn_id"] == turn
	})
	runLog := f.d.RunLog()
	for _, after := range []struct {
		what string
		pred func(harness.LogRecord) bool
	}{
		{"the drain finding every workspace quiet", func(r harness.LogRecord) bool {
			return r.Operation == opDrainFire && r.Message == "every workspace is quiet; announced the scheduled shutdown"
		}},
		{"the exit's first record", func(r harness.LogRecord) bool { return r.Operation == "daemon.cmd.exit" }},
	} {
		if r := firstRecord(t, runLog, after.what, after.pred); recordedAt(t, r).Before(recordedAt(t, ended)) {
			t.Errorf("%s is recorded at %s, before the turn's end at %s; the drain waits the turn out", after.what, r.Timestamp, ended.Timestamp)
		}
	}
	// Assert: over the shim's whole life, the exit included, the vendor was
	// never interrupted. The shim's log outlives both.
	asked := harness.ShimVerbOrder(t, f.ws.GetDir())
	if !slices.Contains(asked, harness.RPCStartTurn) || slices.Contains(asked, harness.RPCKillTurn) {
		t.Fatalf("the shim was asked %v, want the turn started and never killed: a drain interrupts nothing", asked)
	}
	// Assert: the schedule went with it, or the next daemon would shut down
	// for it again.
	f.d.AwaitRunLogRecordFromAnyProcess("the exit clearing the schedule it was for", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.drain.spent" && r.Message == "cleared the schedule this daemon is exiting for"
	})
	// No further submission is made once the drain fires (the turn's own
	// terminal frame is pushed, never submitted), so NoteRefusal is never
	// called and the orderly exit itself logs nothing above DEBUG.
}

// opDrainFire is the operation a due schedule's drain is recorded under
// (internal/drain).
const opDrainFire = "daemon.drain.fire"

// firstRecord answers the first of RECORDS that PRED accepts.
func firstRecord(t *testing.T, records []harness.LogRecord, what string, pred func(harness.LogRecord) bool) harness.LogRecord {
	t.Helper()
	at := slices.IndexFunc(records, pred)
	if at < 0 {
		t.Fatalf("no record says %s", what)
	}
	return records[at]
}

// recordedAt is the instant R was written.
func recordedAt(t *testing.T, r harness.LogRecord) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, r.Timestamp)
	if err != nil {
		t.Fatalf("the timestamp of record %+v does not parse: %v", r, err)
	}
	return at
}

// ---- Handover ----

// TestHandoverTransfersAFreeWorkspaceThroughTheAdoptionRendezvous is a rolling
// deploy between two real daemons: the incumbent hands a free workspace and one
// mid-turn to its successor, every client adopts through the one address the
// socket holder keeps (docs/investigations/
// 2026-11-18-stable-sockets-design.md), and the incumbent leaves. Each thing a
// client observes on the way is a case of its own.
//
// THE DEPLOY INSTALLS A NEWER SHIM BUILD TOO, as an ordinary one does, so each
// shim the successor adopts is judged old and replaced: the free workspace's at
// once, and the busy one's in the middle of its turn, whose held prompts then
// drain on the newer shim. Nothing on the way is a warning, on either daemon.
//
// A PROMPT IS LEFT IN THE HELD-PROMPT INGRESS between the transfer and the busy
// workspace's adoption ($ZETTEL_STATE_DIR/held-prompts, internal/heldingress):
// neither daemon may take it until the successor owns every workspace, and then
// the successor takes it once.
//
// THE SUCCESSOR'S ADOPTION IS HELD FOR THE PARTICIPANTS
// (adoptAwaitsParticipantsEnv): the cases before the adoptions read the
// transferred-but-not-adopted gap, which a live successor closes on its own
// within milliseconds of the manifest. Without the seam those reads raced it
// and lost under load (2026-10-31: two queue merges' gates failed here).
func TestHandoverTransfersAFreeWorkspaceThroughTheAdoptionRendezvous(t *testing.T) {
	t.Parallel()
	// Arrange: a free workspace whose one turn has ended, and one with a turn and
	// a background shell running and two prompts held behind them. Both have
	// their host and web streams open at the announcement, so each is a
	// two-party rendezvous, and the editor's roster stream stands on the
	// incumbent with the busy one selected.
	selfRepo, d := drainSelfRepoDaemon(t, adoptAwaitsParticipantsEnv, userenv.EmacsStated+"=ZETTEL_STATE_DIR,MULTI_REPO_ROOT")
	recordEmacsEnvFile(t, d)
	free, busy := drainOpenWorkspace(t, d), drainOpenWorkspace(t, d)
	for _, f := range []*fixture{free, busy} {
		f.shim.ExpectStartSession()
		f.shim.ExpectWatchSession()
		f.host, f.web = d.WatchHost(f.ws), d.WatchWeb(f.ws)
		harness.AwaitHostView(t, d.Ctx(), f.host, "the fresh host push")
	}
	incumbentRoster := d.WatchRoster()
	// THE FREE WORKSPACE HAS RUN A TURN, which holds its idle session up
	// (sessionstate.ShimIdleHold), so the successor does not park the newer shim before
	// the test can ask it anything.
	if ran := free.submit("the free workspace's turn", "k-handover-0", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT); ran.GetSuccess() == nil {
		t.Fatalf("SubmitPrompt(free) = %v, want the turn accepted", ran)
	}
	free.shim.ExpectStartTurn()
	free.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
	awaitRoster(t, d, incumbentRoster, "the free workspace's turn ended", func(r *frontendv1.RosterPush) bool {
		return rosterRow(r, free.ws.GetId()).GetDone() != nil
	})
	if first := busy.submit("first", "k-handover-1", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT); first.GetSuccess() == nil {
		t.Fatalf("SubmitPrompt(first) = %v, want the turn accepted", first)
	}
	busy.shim.ExpectStartTurn()
	pushDetachedShell(busy.shim, "work-handover-1", "sleep 100")
	busy.shim.SetLiveWork(detachedShell("work-handover-1", "sleep 100"))
	busy.shim.ExpectWatchBash()
	for _, p := range []struct{ said, key string }{{"second", "k-handover-2"}, {"third", "k-handover-3"}} {
		if got := busy.submit(p.said, p.key, conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT); got.GetSuccess() == nil {
			t.Fatalf("SubmitPrompt(%s) = %v, want it held for the turn's end", p.said, got)
		}
	}
	busy.selectWorkspace()
	busyFooter := d.WatchFooter(busy.ws)
	adoptedShim := free.shim.Info().PID
	harness.AwaitView(t, d.Ctx(), incumbentRoster, "the incumbent's roster naming the busy workspace", rosterNames(busy))
	daemonStream := d.WatchDaemonStream()

	// THE INCUMBENT HAS JUDGED ITS OWN SHIMS before the newer bundle is
	// installed: a judgement landing after the install reads them as old, and
	// the incumbent replaces them before the successor can adopt them.
	awaitShimsJudged(t, d, free, busy)

	// Act: land a commit on the daemon's own checkout, which fires the
	// self-merge rollout.
	drainTriggerDeploy(t, d, selfRepo, harness.DeployStaleDaemonAndShim)
	announced := harness.AwaitView(t, d.Ctx(), daemonStream, "shutdown_announced", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetShutdownAnnounced() != nil
	}).GetShutdownAnnounced()
	addr := announced.GetAddress()
	shared, successor := drainDial(d.Holder.Address), drainDial(successorOwnAddress(t, d))

	t.Run("the announcement states the rollout, its outage and the shared address", func(t *testing.T) {
		if announced.GetCause().GetSelfMergeRollout() == nil {
			t.Errorf("shutdown_announced.cause = %v, want self_merge_rollout", announced.GetCause())
		}
		// A handover states the ONE bounded outage the codebase knows exactly
		// (rollout.DefaultExpectedOutage), which a drain never sets.
		if got, want := announced.GetExpectedOutageMs(), int64(rollout.DefaultExpectedOutage/time.Millisecond); got != want {
			t.Errorf("shutdown_announced.expected_outage_ms for a handover = %d, want the stated %d", got, want)
		}
		if announced.GetMintedAtMs() <= 0 {
			t.Errorf("shutdown_announced.minted_at_ms = %d, want a positive mint instant", announced.GetMintedAtMs())
		}
		if addr != d.Holder.Address {
			t.Errorf("the stand-down named %q, want the shared address %q, never the successor's own", addr, d.Holder.Address)
		}
	})
	t.Run("the busy workspace's footer counts the work its move waits on", func(t *testing.T) {
		waiting := awaitViewWithin(t, d, busyFooter, "the waiting line", func(v *frontendv1.FooterView) bool {
			return v.GetStrip().GetDeploy().GetWaiting() != nil
		}).GetStrip().GetDeploy().GetWaiting()
		if waiting.GetTurns() != 1 || waiting.GetBackground() != 1 {
			t.Errorf("waiting = %v, want the one turn and the one shell in flight", waiting)
		}
	})
	// 0.425.14 read a spawned daemon's environment from a path that did not
	// exist: it deployed, and the deploy after it could not roll out at all,
	// because no test daemon had ever been given an env file.
	t.Run("the successor starts on the env file's settings", func(t *testing.T) {
		taken := awaitRunLogWithin(t, d, "the incumbent's spawn taking the env file's setting", func(r harness.LogRecord) bool {
			return r.PID == d.PID() && r.Operation == "daemon.rollout.successor_env" && r.Context["name"] == emacsUserEnvSetting
		})
		if taken.Level != "info" || taken.Context["now_set"] != true {
			t.Errorf("record = %+v, want the env file's %s taken at INFO", taken, emacsUserEnvSetting)
		}
	})
	t.Run("the successor proves it can be deployed over in turn", func(t *testing.T) {
		proved := awaitRunLogWithin(t, d, "the successor's spawn preflight", func(r harness.LogRecord) bool {
			return r.PID != d.PID() && r.Operation == "daemon.rollout.spawn_preflight"
		})
		if proved.Level != "info" || proved.Context["joining"] != true {
			t.Errorf("record = %+v, want a joining daemon's passed preflight at INFO", proved)
		}
	})
	// EMACS MOVES WITH THE SHARED ADDRESS WHILE THE INCUMBENT STILL SERVES
	// (docs/investigations/2026-12-23-editor-across-a-handover.md): the two
	// daemons relay the editor to each other, each case below on its way over.
	t.Run("the successor knew Emacs before the handover was announced", func(t *testing.T) {
		stood := awaitRunLogWithin(t, d, "the successor standing the relayed editor", func(r harness.LogRecord) bool {
			return r.PID != d.PID() && r.Operation == "daemon.server.relay_editor" &&
				r.Message == "the editor stands here through the daemon holding its stream"
		})
		announcement := awaitRunLogWithin(t, d, "the incumbent's announcement", func(r harness.LogRecord) bool {
			return r.PID == d.PID() && r.Message == "announced the stand-down and snapshotted the expected participants"
		})
		if stood.Timestamp > announcement.Timestamp {
			t.Errorf("the successor stood the editor at %s, want it before the announcement at %s", stood.Timestamp, announcement.Timestamp)
		}
	})
	// A page's report may still stand on the incumbent, so the successor's page
	// views are compared with nothing while it runs.
	t.Run("the successor compares no held pages while the incumbent runs", func(t *testing.T) {
		awaitRunLogWithin(t, d, "the successor's held-page table reading that the incumbent runs", func(r harness.LogRecord) bool {
			return r.PID != d.PID() && r.Operation == "daemon.pageheld.views" &&
				r.Message == "another daemon of this state root runs; the page views and Emacs's report may stand on different daemons, so nothing is compared"
		})
	})
	t.Run("Emacs follows the shared address to the successor, and hears both daemons on its new stream", func(t *testing.T) {
		awaitViewWithin(t, d, daemonStream, "successor_accepting", func(r *zettelv1.WatchDaemonResponse) bool {
			return r.GetSuccessorAccepting() != nil
		})
		moved := d.WatchDaemonStreamOn(shared)
		awaitViewWithin(t, d, moved, "the successor's elisp verdict", func(r *zettelv1.WatchDaemonResponse) bool {
			return r.GetElispCurrent() != nil
		})
		// The incumbent, still serving, ends the first stream because the
		// successor stands the same Emacs there now, not because it exits.
		awaitRunLogWithin(t, d, "the incumbent's Emacs stream giving way to the successor's", func(r harness.LogRecord) bool {
			return r.PID == d.PID() && r.Operation == "daemon.server.relay_editor" &&
				r.Message == "an Emacs stream was superseded; it ends once it has written what it was owed"
		})
		awaitViewWithin(t, d, daemonStream, "the first stream's planned ending", func(r *zettelv1.WatchDaemonResponse) bool {
			return r.GetEnding() != nil
		})
		// On 2026-12-23 a successor refused 581 editor reports over 40 minutes
		// while the incumbent still ran.
		reported, err := shared.ReportEditorFocus(d.Ctx(), connect.NewRequest(&zettelv1.ReportEditorFocusRequest{
			Focus: &zettelv1.EditorFocus{Focus: &zettelv1.EditorFocus_Focused{Focused: &zettelv1.EditorFocusFocused{}}},
		}))
		if err != nil || reported.Msg.GetSuccess() == nil {
			t.Fatalf("ReportEditorFocus through the shared address = (%v, %v), want the successor to take it", reported, err)
		}
		// The call is marked forwarded, so the incumbent answers it itself, and
		// what it has for Emacs crosses to the stream the successor holds.
		request := connect.NewRequest(&zettelv1.RequestAddRepositoryRequest{})
		request.Header().Set(daemonpeers.ForwardedHeader, "1")
		asked, err := d.PrivateClient().RequestAddRepository(d.Ctx(), request)
		if err != nil || asked.Msg.GetSuccess() == nil {
			t.Fatalf("RequestAddRepository on the incumbent = (%v, %v), want it to have an Emacs to ask", asked, err)
		}
		awaitViewWithin(t, d, moved, "the incumbent's request to add a repository", func(r *zettelv1.WatchDaemonResponse) bool {
			return r.GetAddRepositoryRequested() != nil
		})
	})
	for _, f := range []*fixture{free, busy} {
		what := map[*fixture]string{free: "free", busy: "busy"}[f]
		t.Run("the "+what+" workspace's watchers are told it transferred", func(t *testing.T) {
			awaitViewWithin(t, d, f.host, "transferred", func(r *zettelv1.WatchHostWorkspaceResponse) bool {
				return r.GetTransferred() != nil
			})
			moved := awaitViewWithin(t, d, f.web, "transferred", func(r *zettelv1.WatchWebWorkspaceResponse) bool {
				return r.GetTransferred() != nil
			}).GetTransferred()
			if moved.GetAddress() != addr {
				t.Fatalf("WatchWebWorkspace transferred.address = %q, want the announced %q", moved.GetAddress(), addr)
			}
		})
	}
	// THE ROSTER IS READ AT THE SUCCESSOR'S OWN ADDRESS: the shared one is
	// answered by whichever daemon is accepting, and read there the roster was
	// at times the departing incumbent's, which ended it (2026-12-23). On
	// 2026-11-13 a workspace not yet adopted stayed `idle_async` in the sidebar
	// while the incumbent published `thinking` six times.
	t.Run("the successor draws the busy workspace's row as the incumbent does", func(t *testing.T) {
		awaitViewWithin(t, d, d.WatchRosterOn(successor), "the busy workspace's row thinking on the successor", func(r *frontendv1.RosterPush) bool {
			_, thinking := rosterRow(r, busy.ws.GetId()).GetStatus().(*frontendv1.RosterRow_Thinking)
			return thinking
		})
	})
	for _, c := range []struct {
		name, key string
		client    zettelv1connect.ZettelClient
	}{
		{"the incumbent forwards a transferred workspace's prompt to the successor", "k-old", d.PrivateClient()},
		{"the successor answers a prompt before the adoption not_yet_adopted", "k-new-early", successor},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp, err := c.client.SubmitPrompt(d.Ctx(), connect.NewRequest(&zettelv1.SubmitPromptRequest{
				Workspace: free.ws, Said: said("hello"), IdempotencyKey: c.key, Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
			}))
			if err != nil {
				t.Fatalf("SubmitPrompt before the adoption = error %v, want a typed answer", err)
			}
			// It names no daemon: the one address the two share is the
			// answering daemon's own.
			if pending := resp.Msg.GetError().GetNotYetAdopted(); pending == nil || pending.Address != nil {
				t.Fatalf("SubmitPrompt before the adoption = %v, want the successor's error.not_yet_adopted naming no daemon", resp.Msg)
			}
		})
	}

	// AN ENTRY OF THE HELD-PROMPT INGRESS GOES PAST EVERY RPC'S REFUSAL, since
	// the ingress submits through the prompt handler directly: only the daemon
	// that serves may take one. The incumbent stops the moment its handover
	// begins, and the successor starts once it owns every workspace it was
	// handed, so one written in between waits on disk.
	d.AwaitLogRecord(d.RunLogPath(), "the incumbent leaving the intake", func(r harness.LogRecord) bool {
		return r.PID == d.PID() && r.Operation == "daemon.heldingress.gate" && r.Level == "info" &&
			strings.Contains(r.Message, "does not serve")
	})

	// Act: a client writes a prompt while neither daemon serves the busy
	// workspace.
	entry := heldWrite(t, d.StateDir, "held_20260928T120001.000000001_aaaaaaaa_k-handover-held.json", busy.ws.GetDir(), "k-handover-held", "written mid-handover")
	body, err := os.ReadFile(entry)
	if err != nil {
		t.Fatalf("read the entry: %v", err)
	}
	// The incumbent's barrier is the one asked: a successor holding an adoption
	// for its participants is never idle. That the successor took nothing early
	// is read off its ingest record, once it has written one.
	expectUntaken := func(t *testing.T) {
		t.Helper()
		harness.AwaitIdleAt(t, d.Ctx(), d.PrivateClient())
		if left, err := os.ReadFile(entry); err != nil || string(left) != string(body) {
			t.Fatalf("the entry reads (%q, %v), want it left as written, %q", left, err, body)
		}
	}

	t.Run("the incumbent leaves a prompt written between the transfer and the adoption", expectUntaken)

	// Act: the free workspace's participants adopt together, through the
	// shared address; whichever daemon answers there, the adoption is the
	// successor's.
	adopted := adoptBothParticipants(d, shared, free.ws)

	t.Run("the free workspace's participants adopt it through the shared address", func(t *testing.T) {
		requireAdopted(t, adopted)
	})
	t.Run("the free workspace's adopted shim is judged old and replaced by the deploy's build", func(t *testing.T) {
		awaitReplacementShim(t, d, free)
		// The successor adopted the running shim: it watched the session the
		// incumbent had started there, and started none of its own on it.
		asked := verbsAsked(t, free, adoptedShim)
		started := slices.Index(asked, harness.RPCStartSession)
		if started < 0 || slices.Contains(asked[started+1:], harness.RPCStartSession) {
			t.Fatalf("the adopted shim was asked %v, want exactly the incumbent's one StartSession", asked)
		}
		watches := 0
		for _, rpc := range asked[started:] {
			if rpc == harness.RPCWatchSession {
				watches++
			}
		}
		if watches < 2 {
			t.Errorf("the adopted shim was asked %v, want the session watched by the incumbent and then by the successor", asked)
		}
	})
	// THE 2026-10-11 TAB-BAR FREEZE: the busy workspace, not adopted yet,
	// keeps BOTH daemons serving a roster, and Emacs's stream is still the
	// incumbent's. A select lands on the successor, which owns the workspace,
	// and the incumbent's roster must follow it through the state file both
	// share, or the editor, which moves its frame only on its roster, never
	// switches.
	t.Run("a select on the successor reaches the incumbent's roster", func(t *testing.T) {
		resp, err := successor.SelectWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.SelectWorkspaceRequest{Workspace: free.ws}))
		if err != nil || resp.Msg.GetSuccess() == nil {
			t.Fatalf("SelectWorkspace(free) on the successor = (%v, %v), want a success", resp, err)
		}
		awaitViewWithin(t, d, incumbentRoster, "the incumbent's roster naming the free workspace", rosterNames(free))
	})
	t.Run("the written prompt still waits once the free workspace is adopted", expectUntaken)

	// Act: the busy workspace's participants adopt it mid-turn.
	lastAdoption := time.Now()
	adopted = adoptBothParticipants(d, shared, busy.ws)

	// The owner's rulings: a handover moves a workspace (2026-09-27) and a
	// newer build replaces its shim (2026-12-21) WITHOUT waiting for its work to
	// end and without interrupting it.
	var newer *harness.ShimControl
	t.Run("the busy workspace is adopted and its shim replaced mid-turn", func(t *testing.T) {
		requireAdopted(t, adopted)
		newer = awaitReplacementShim(t, d, busy)
		if shell := newer.ExpectWatchBash(); shell.GetWork().GetValue() != "work-handover-1" {
			t.Fatalf("the newer shim's shell watch = %v, want the running shell's", shell)
		}
		newer.AwaitAgentWatch()
	})
	t.Run("the successor alone takes the written prompt, once the last workspace is being adopted", func(t *testing.T) {
		ctx, cancel := d.WaitCtx()
		defer cancel()
		ingested := harness.AwaitLogRecordFor(t, ctx, harness.WorkspaceLogPath(busy.ws.GetDir(), "daemon"), "the successor's ingest", func(r harness.LogRecord) bool {
			return r.Operation == "daemon.heldingress.ingest" && r.Level == "info" && r.Context["idempotency_key"] == "k-handover-held"
		})
		if ingested.PID == d.PID() {
			t.Fatalf("the incumbent (pid %d) ingested the entry after its handover began; only the serving daemon may", d.PID())
		}
		if at := recordedAt(t, ingested); at.Before(lastAdoption) {
			t.Fatalf("the successor ingested the entry at %s, before the last workspace's adoption began at %s", at, lastAdoption)
		}
		assertIngressEmpty(t, d.StateDir)
	})
	t.Run("the held prompts and the written one wait for the carried turn's end, then go in order and once each", func(t *testing.T) {
		if newer == nil {
			t.Fatal("no newer shim took the busy workspace's turn over, so nothing can end it")
		}
		// The adopted turn is still running, so nothing held has gone. The
		// barrier is the successor's: the workspace is its now.
		successorIdle := func() map[string]uint64 { return harness.AwaitIdleAt(t, d.Ctx(), successor) }
		expectRPCCountAfter(t, successorIdle, newer, harness.RPCStartTurn, 0)
		// Each turn's end on the successor's watch sends the next held prompt,
		// exactly once.
		var last string
		for i, want := range []string{"second", "third", "written mid-handover"} {
			newer.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
			sent := newer.ExpectStartTurn()
			if got := text(sent.GetSaid()); got != want {
				t.Fatalf("held prompt %d drained as %q, want %q", i+1, got, want)
			}
			last = sent.GetTurn().GetValue()
			expectRPCCountAfter(t, successorIdle, newer, harness.RPCStartTurn, i+1)
		}
		// Nothing waits behind the last one: a prompt taken twice would be sent
		// again once its turn ends. The successor's own record is waited for,
		// because the barrier does not cover its reading of the frame, and the
		// record is written only when nothing was left to send.
		newer.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
		ctx, cancel := d.WaitCtx()
		defer cancel()
		harness.AwaitLogRecordFor(t, ctx, harness.WorkspaceLogPath(busy.ws.GetDir(), "daemon"), "the successor finding nothing held behind the last prompt", func(r harness.LogRecord) bool {
			return r.PID != d.PID() && r.Operation == harness.OpTurnEnded && r.Message == harness.TurnEndedNothingHeld && r.Context["turn"] == last
		})
		expectRPCCountAfter(t, successorIdle, newer, harness.RPCStartTurn, 3)
		// Read off the shims' log, which holds what the replaced shim was
		// asked too: the carried turn it started, and none of the prompts the
		// newer one was sent.
		asked := harness.ShimVerbOrder(t, busy.ws.GetDir())
		started := 0
		for _, rpc := range asked {
			if rpc == harness.RPCStartTurn {
				started++
			}
		}
		if want := 4; started != want {
			t.Errorf("the busy workspace's two shims were sent %d StartTurns, want %d, the carried turn's and one for each waiting prompt: %v", started, want, asked)
		}
		for _, rpc := range []string{harness.RPCKillTurn, harness.RPCStopBash} {
			if slices.Contains(asked, rpc) {
				t.Errorf("%s was called; a handover interrupts nothing: %v", rpc, asked)
			}
		}
	})

	// Act: the last transfer lets the incumbent go.
	code := d.AwaitExit()

	t.Run("the incumbent leaves in order and the shared address is the successor's", func(t *testing.T) {
		if code != 0 {
			t.Errorf("the incumbent's exit code = %d, want an orderly 0 after the last transfer", code)
		}
		if resp, err := shared.DaemonHealth(d.Ctx(), connect.NewRequest(&zettelv1.DaemonHealthRequest{})); err != nil || resp == nil {
			t.Errorf("DaemonHealth through the shared address after the handover = (%v, %v), want the successor's answer", resp, err)
		}
	})
	d.AwaitAddrMatching(addr, func(got string) bool { return got == addr })
	t.Run("the successor says the deploy is done, and warned of nothing on the way", func(t *testing.T) {
		done := awaitRunLogWithin(t, d, "the successor's updated line", func(r harness.LogRecord) bool {
			return r.PID != d.PID() && r.Operation == "daemon.footer.deploy_progress" && r.Context["phase"] == "updated"
		})
		// The incumbent's own sweep judges its records alone, so the
		// successor's are read here, once it has nothing left to do.
		harness.AwaitIdleAt(t, d.Ctx(), successor)
		for _, path := range append([]string{d.RunLogPath()}, d.WorkspaceLogTargets()...) {
			for _, r := range harness.ReadLog(t, path) {
				if r.PID == done.PID && (r.Level == "warn" || r.Level == "error") {
					t.Errorf("the successor recorded %s %s: %s %v", r.Level, r.Operation, r.Message, r.Context)
				}
			}
		}
	})
}

// opStaleness is the operation a daemon's judgements of its shims' builds are
// recorded under (internal/rollout).
const opStaleness = "daemon.rollout.staleness"

// awaitShimsJudged waits until D has made every judgement of its shims' builds
// that it makes unasked: its boot's sweep, and the one of each shim of FS as
// that shim first reports. The sweep judges a shim that is already up too, so
// the first report's own judgement is the one waited for, by what it was made
// for. A newer bundle installed later is then judged only when something asks.
func awaitShimsJudged(t *testing.T, d *harness.Daemon, fs ...*fixture) {
	t.Helper()
	awaitRunLogWithin(t, d, "the daemon's boot sweep of its shims' builds", func(r harness.LogRecord) bool {
		return r.PID == d.PID() && r.Operation == opStaleness && r.Context["why"] == "fresh_boot"
	})
	for _, f := range fs {
		awaitRunLogWithin(t, d, "the daemon's judgement of a shim it started", func(r harness.LogRecord) bool {
			return r.PID == d.PID() && r.Operation == opStaleness && r.Context["judged_for"] == "shim_report" &&
				r.Message == "the shim runs the installed build" && r.WorkspaceID == f.ws.GetId()
		})
	}
}

// awaitReplacementShim waits until the successor of D has judged F's adopted
// shim old and stood it down by an order that forces nothing, and a newer one
// runs in its place, on the installed build and watched. It answers the newer
// one.
func awaitReplacementShim(t *testing.T, d *harness.Daemon, f *fixture) *harness.ShimControl {
	t.Helper()
	judged := awaitRunLogWithin(t, d, "the successor judging the adopted shim old", func(r harness.LogRecord) bool {
		return r.PID != d.PID() && r.Operation == opStaleness && r.WorkspaceID == f.ws.GetId() &&
			r.Message == "the shim runs an older build than the installed one; bouncing it"
	})
	// Awaited here, under T, because the dial below fails D's whole test.
	awaitRunLogWithin(t, d, "the newer shim in the adopted one's place", func(r harness.LogRecord) bool {
		return r.PID == judged.PID && r.Operation == "daemon.rollout.relaunch" && r.WorkspaceID == f.ws.GetId() &&
			r.Message == "relaunched the workspace's shim"
	})
	newer := d.ShimAt(prelaunchControlSocket(d, f.ws, 1))
	newer.ExpectStartSession()
	newer.ExpectWatchSession()
	if got := newer.Info().Env["SHIM_BUILD_SHA"]; got != judged.Context["installed_build"] {
		t.Fatalf("the replacement shim runs build %q, want the installed %v", got, judged.Context["installed_build"])
	}
	var stoodDown shimv1.KillSessionRequest
	if !harness.ShimLoggedRequest(t, f.ws.GetDir(), harness.RPCKillSession, &stoodDown) || stoodDown.GetForce() {
		t.Errorf("the adopted shim's stand-down = %v, want one that forces nothing", &stoodDown)
	}
	return newer
}

// verbsAsked answers, in order, what F's shim process PID was asked, off the
// log that outlives it.
func verbsAsked(t *testing.T, f *fixture, pid int) []string {
	t.Helper()
	var out []string
	for _, r := range harness.ReadLog(t, harness.WorkspaceLogPath(f.ws.GetDir(), "shim")) {
		if verb, ok := strings.CutPrefix(r.Operation, "shim.fake."); ok && r.PID == pid {
			out = append(out, verb)
		}
	}
	return out
}

// awaitViewWithin is harness.AwaitView under D's bound for ONE wait, where
// awaitView spends the whole run's budget: a case that waits in vain leaves
// the cases after it their time.
func awaitViewWithin[T any](t *testing.T, d *harness.Daemon, s *harness.Stream[T], what string, pred func(T) bool) T {
	t.Helper()
	ctx, cancel := d.WaitCtx()
	defer cancel()
	return harness.AwaitView(t, ctx, s, what, pred)
}

// awaitRunLogWithin waits, under a bound of its own, for a run-log record
// written by any process on D's state root, failing T alone.
func awaitRunLogWithin(t *testing.T, d *harness.Daemon, what string, pred func(harness.LogRecord) bool) harness.LogRecord {
	t.Helper()
	ctx, cancel := d.WaitCtx()
	defer cancel()
	return harness.AwaitLogRecordFor(t, ctx, d.RunLogPath(), what, pred)
}

// rosterNames accepts a roster whose current workspace is F's.
func rosterNames(f *fixture) func(*frontendv1.RosterPush) bool {
	return func(r *frontendv1.RosterPush) bool {
		return r.GetWorkspaces().GetCurrent().GetWorkspace().GetId() == f.ws.GetId()
	}
}

// requireAdopted fails T unless both participants' adoptions succeeded.
func requireAdopted(t *testing.T, o adoptOutcome) {
	t.Helper()
	if o.hostErr != nil || o.host.Msg.GetSuccess() == nil {
		t.Fatalf("AdoptHostWorkspace = (%v, %v), want a success", o.host, o.hostErr)
	}
	if o.webErr != nil || o.web.Msg.GetSuccess() == nil {
		t.Fatalf("AdoptWebWorkspace = (%v, %v), want a success", o.web, o.webErr)
	}
}

// adoptOutcome is one workspace's two adoption answers.
type adoptOutcome struct {
	host    *connect.Response[zettelv1.AdoptHostWorkspaceResponse]
	web     *connect.Response[zettelv1.AdoptWebWorkspaceResponse]
	hostErr error
	webErr  error
}

// adoptBothParticipants makes a workspace's host and web adopt calls on the
// successor together, as Emacs and the reloaded page do, and answers both.
func adoptBothParticipants(d *harness.Daemon, successor zettelv1connect.ZettelClient, ws *workspacev1.WorkspaceRef) adoptOutcome {
	var o adoptOutcome
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		o.host, o.hostErr = successor.AdoptHostWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.AdoptHostWorkspaceRequest{Workspace: ws}))
	}()
	go func() {
		defer wg.Done()
		o.web, o.webErr = successor.AdoptWebWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.AdoptWebWorkspaceRequest{Workspace: ws}))
	}()
	wg.Wait()
	return o
}

// ---- drain/rollout helpers (prefixed drain* so they cannot collide) ----

// drainReasonOperator builds an operator-supplied drain reason.
func drainReasonOperator(note string) *zettelv1.DrainReason {
	return &zettelv1.DrainReason{Kind: &zettelv1.DrainReason_Operator{Operator: &zettelv1.DrainReasonOperator{Note: note}}}
}

// drainOpenWorkspace registers and opens a fresh repository's workspace on an
// already-running daemon, mirroring newOpened without minting a new daemon.
// The workspace is on a linked worktree, never the main checkout: the main
// checkout is the repository's lead, which takes no tab and is visible only
// while it is the selection.
func drainOpenWorkspace(t *testing.T, d *harness.Daemon) *fixture {
	t.Helper()
	repo := harness.NewRepo(t)
	return drainOpen(t, d, repo, worktreeOf(t, repo, "ws"))
}

// drainOpen registers DIR of REPO on D and opens it.
func drainOpen(t *testing.T, d *harness.Daemon, repo *harness.Repo, dir string) *fixture {
	t.Helper()
	f := &fixture{d: d, repo: repo, ws: harness.Register(t, d, dir), t: t}
	f.open()
	return f
}

// drainSelfRepoDaemon starts a daemon whose OWN checkout is a fresh fake
// repository, with a PASSING test gate.
//
// The gate matters: the deploy runs only off a merge that LANDED, and a merge
// whose gate fails opens a fixing attempt instead. Without the override the gate
// runs the repository's own tools/test/test-all.sh, which a fake repository does not
// have, and every landing died at exit 127.
func drainSelfRepoDaemon(t *testing.T, extraEnv ...string) (*harness.Repo, *harness.Daemon) {
	t.Helper()
	selfRepo := harness.NewRepo(t)
	script := selfRepo.TestAllScript()
	script.SetExitCode(0)
	script.SetStdout("daemon: passed in 1s\n")
	selfRepo.DeploysAsZettel()
	d := harness.StartDaemon(t, harness.Opts{
		DurableState: true,
		ExtraEnv:     extraEnv,
		// Every caller of this fixture drives a real self-reload handover
		// (drainTriggerDeploy): a second real zettel boots and adopts
		// every workspace within THIS daemon's one context, never a fresh one
		// of its own, so it gets HandoverChainTimeout rather than the tighter
		// single-boot default.
		Timeout: harness.HandoverChainTimeout,
	})
	return selfRepo, d
}

// adoptAwaitsParticipantsEnv holds the successor's own adoption of each
// workspace until its participants call (rollout.EnvTestAdoptAwaitsParticipants),
// for a test that observes the transferred-but-not-adopted gap: in a live
// daemon that gap closes as soon as the incumbent releases the workspace, so
// only this seam holds it open long enough to look at.
var adoptAwaitsParticipantsEnv = rollout.EnvTestAdoptAwaitsParticipants + "=1"

// emacsUserEnvSetting is the per-user setting recordEmacsEnvFile's env file states
// and the daemon's own environment does not: a requirements-manifest `env`
// entry no daemon reads at boot in a way the harness depends on.
const emacsUserEnvSetting = "ZETTEL_GITHUB_OWNERS"

// recordEmacsEnvFile leaves in d's state root what Emacs records at every link
// (src/emacs/lisp/daemon.el zettel-workspace-daemon-record-env-file): the path of the env
// file `doom env` wrote, Doom's own header and all. The file states the harness's hotspot, so
// a refreshed successor keeps the world's, and one setting the harness does
// not, so the refresh is seen.
func recordEmacsEnvFile(t *testing.T, d *harness.Daemon) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "env")
	body := `;; -*- mode: lisp-interaction; coding: utf-8-unix; -*-
;; This file was auto-generated by ` + "`doom env'" + `. It contains a list of environment
;; variables scraped from your default shell (based on your settings for
;; ` + "`doom-env-allow' and `doom-env-deny'" + `).
;;
;; And load it with (doom-load-envvars-file "~/.doom.d/myenv").

("ZETTEL_PERSISTENT_WIFI_HOTSPOT=` + harness.FakeHotspot + `"
 "` + emacsUserEnvSetting + `=~/.claude-chain=chain-owner")
`
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatalf("write the env file: %v", err)
	}
	root, err := stateroot.Root(d.StateDir, "")
	if err != nil {
		t.Fatalf("resolve the state root: %v", err)
	}
	if err := os.WriteFile(root.EnvFileRecord(), []byte(file+"\n"), 0o644); err != nil {
		t.Fatalf("record the env file: %v", err)
	}
}

// drainTriggerDeploy stages a deploy build that changes one component, then
// lands one commit on the daemon's own checkout (selfRepo): the landing runs
// the daemon's ONE deploy for it, which finds that component out of date.
func drainTriggerDeploy(t *testing.T, d *harness.Daemon, selfRepo *harness.Repo, build harness.DeployBuild) {
	t.Helper()
	d.StageDeployBuild(build)
	path := "src/daemon/cmd/zettel/main.go"
	// The trigger workspace is CREATED, never merely registered: a merge runs
	// off the creation job's recorded geometry, and a registered worktree has
	// none, so a registered one is refused with no_layout_facts and no merge
	// ever lands to run the deploy.
	repoRef := mergeRepositoryRef(t, d, selfRepo)
	f := mergeCreateChild(t, d, repoRef, "trigger", "trigger work", nil)
	stampEveryWorkspacePrompted(t, d)
	sha := writeCommit(t, selfRepo, f.ws.GetDir(), path, "trigger\n")
	selfRepo.SetPaths(sha, path)
	if _, err := d.Client().FinishWorkspace(d.Ctx(), connect.NewRequest(harness.FinishRequest(f.ws))); err != nil {
		t.Fatalf("FinishWorkspace(trigger) = error %v, want the merge enqueued and landed", err)
	}
}

// stampEveryWorkspacePrompted records a user prompt just now to every
// registered workspace, so the deploy's fold sweep (internal/foldsweep) leaves
// every section standing: these tests model a user at work in their
// workspaces, and a swept fold would stand a session down mid-handover.
func stampEveryWorkspacePrompted(t *testing.T, d *harness.Daemon) {
	t.Helper()
	if _, err := rawStateDB(t, d).ExecContext(context.Background(),
		`INSERT OR REPLACE INTO user_attention (kind, target, at) SELECT 'prompt', id, ? FROM workspaces`,
		time.Now().UnixNano()); err != nil {
		t.Fatalf("stamp every workspace as prompted: %v", err)
	}
}

// successorOwnAddress answers the private address of the successor D is handing
// over to, from D's record of the stand-down. The announcement a client reads
// carries the SHARED address, which either daemon may answer while the
// handover runs, so a test of what the successor itself serves dials this one.
func successorOwnAddress(t *testing.T, d *harness.Daemon) string {
	t.Helper()
	r := d.AwaitRunLogRecordFromAnyProcess("the incumbent announcing its stand-down", func(r harness.LogRecord) bool {
		return r.PID == d.PID() && r.Operation == "daemon.rollout.handover" && r.Message == "announced the stand-down and snapshotted the expected participants"
	})
	address, ok := r.Context["successor"].(string)
	if !ok || address == "" {
		t.Fatalf("the stand-down's record names no successor: %v", r.Context)
	}
	return address
}

// drainDial builds a raw Connect client against an arbitrary address, for the
// tests that must reach a handover successor before it is discoverable any
// other way (its address rides the announcement, never a harness field).
//
// EVERY REQUEST DIALS ITS OWN CONNECTION. The announced address is the shared
// one, so the incumbent may accept a call, and it exits once its last
// workspace has transferred: a connection kept for the next call meets a
// closed peer on its next write (`broken pipe`) however the successor would
// have answered (2026-12-24). A connection carrying one request is served to
// its end by the incumbent's graceful stop.
func drainDial(addr string) zettelv1connect.ZettelClient {
	return zettelv1connect.NewZettelClient(&http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
	}, "http://"+addr)
}
