//go:build integration

package integration

import (
	"testing"

	"connectrpc.com/connect"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	shimv1 "zettel/proto/shim/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
)

func TestTheEffortSelectorStartsAtTheConfigRootsLevelAndMovesOnTheShimsConfirmation(t *testing.T) {
	t.Parallel()
	// Arrange: the default root persists medium; the fake catalog's opus
	// accepts low, medium and high.
	f := newOpened(t, harness.Opts{DefaultSettings: `{"effortLevel":"medium"}`})
	topbar := f.d.WatchTopbar(f.ws)
	awaitTopbar(t, f, topbar, "the selector at the root's medium", func(v *frontendv1.TopbarView) bool {
		return v.GetEffortSelector().GetSupported().GetCurrent().GetLevel() == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_MEDIUM
	})

	// Act.
	resp, err := f.d.Client().SetEffort(f.d.Ctx(), connect.NewRequest(&zettelv1.SetEffortRequest{
		Workspace: f.ws,
		Effort:    conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH,
	}))

	// Assert.
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("SetEffort(high) = (%v, %v), want a success", resp, err)
	}
	if got := f.shim.ExpectSetSessionEffort().GetEffort(); got != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH {
		t.Fatalf("SetSessionEffort asked %v, want high", got)
	}
	awaitTopbar(t, f, topbar, "the selector at the confirmed high", func(v *frontendv1.TopbarView) bool {
		return v.GetEffortSelector().GetSupported().GetCurrent().GetLevel() == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH
	})
}

// TestAPickedEffortIsStatedToTheNextDaemonsSession proves the seam between a
// pick on one daemon and the start on the next: the pick reaches the successor
// through the state file alone, and the start itself states it.
func TestAPickedEffortIsStatedToTheNextDaemonsSession(t *testing.T) {
	t.Parallel()
	// Arrange: high picked on the first daemon, which then shuts down.
	f := newOpened(t, harness.Opts{DurableState: true})
	if first := f.shim.ExpectStartSession(); first.Effort != nil {
		t.Fatalf("the first start states effort %v, want none before any pick", first.GetEffort())
	}
	resp, err := f.d.Client().SetEffort(f.d.Ctx(), connect.NewRequest(&zettelv1.SetEffortRequest{
		Workspace: f.ws,
		Effort:    conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH,
	}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("SetEffort(high) = (%v, %v), want a success", resp, err)
	}
	expectSessionKillRecords(f.d)
	shutdownNow(t, f.d)
	// THE START IS NEVER ANSWERED, so its shim cannot be stood down before the
	// harness reads what the start stated: a session that came up idle is parked
	// as soon as it is up, and its shim was gone first on a loaded host.
	f.d.WriteShimProfile(f.ws.GetDir(), harness.ShimProfile{HangStartSession: true})

	// Act: the successor's boot starts the workspace's session.
	next := harness.StartDaemon(t, f.d.SuccessorOpts())

	// Assert.
	if got := next.Shim(f.ws).ExpectStartSession(); got.GetEffort() != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH {
		t.Fatalf("the successor's start states effort %v, want the picked high", got.Effort)
	}
}

// effortCreate asks for a workspace in REPOSITORY on MODEL at LEVEL, opening
// with PROMPT when it is not empty.
func effortCreate(repository *workspacev1.RepositoryRef, model, prompt string, level conversationv1.AgentEffortLevel) *zettelv1.CreateWorkspaceRequest {
	form := &zettelv1.CreateWorkspaceStandard{Relationship: harness.Peer()}
	if prompt != "" {
		form.InitialPrompt = said(prompt)
	}
	return &zettelv1.CreateWorkspaceRequest{
		Originator: &zettelv1.WorkspaceOriginator{Originator: &zettelv1.WorkspaceOriginator_UserOrWorkspace{UserOrWorkspace: &zettelv1.WorkspaceOriginatorUserOrWorkspace{}}},
		Repository: repository, Requester: harness.User(), ContextOrigin: harness.Fresh(),
		Model: &model, Effort: &level,
		Form: &zettelv1.CreateWorkspaceRequest_Standard{Standard: form},
	}
}

// effortRepository is a repository on a daemon whose login has served a model
// catalog: an opened workspace's session served it.
func effortRepository(t *testing.T) (*harness.Daemon, *workspacev1.RepositoryRef) {
	t.Helper()
	return effortRepositoryOn(t, newCanonical(t))
}

// effortRepositoryOn is effortRepository on F's daemon.
func effortRepositoryOn(t *testing.T, f *fixture) (*harness.Daemon, *workspacev1.RepositoryRef) {
	t.Helper()
	// THE RECORDED CATALOG, not the one drawn: the strip is published before
	// the login's catalog is written, and a create reads the written one.
	f.d.AwaitUnscopedRunLogRecord("the login's catalog recorded", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.wsm.put_account_model_catalog"
	})
	return f.d, createRepositoryRef(t, f.d, harness.NewRepo(t))
}

func TestACreateNamingAnEffortRunsItsFirstTurnAtIt(t *testing.T) {
	t.Parallel()
	// Arrange.
	d, repository := effortRepository(t)
	const high = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH

	// Act.
	resp, err := d.Client().CreateWorkspace(d.Ctx(), connect.NewRequest(effortCreate(repository, "opus", "fix the flaky reconnect test", high)))

	// Assert: the start the first turn runs on states the level.
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("CreateWorkspace(-effort high) = (%v, %v), want a success", resp, err)
	}
	ws := resp.Msg.GetSuccess().GetWorkspace()
	d.AwaitLogRecord(harness.WorkspaceLogPath(ws.GetDir(), "daemon"), "the first prompt delivered", func(r harness.LogRecord) bool {
		return r.Message == "delivered the prompt to the shim"
	})
	start := &shimv1.StartSessionRequest{}
	if !harness.ShimLoggedRequest(t, ws.GetDir(), harness.RPCStartSession, start) || start.GetEffort() != high {
		t.Fatalf("the first turn's session start states effort %v, want high", start.Effort)
	}
	expectModelAndEffort(t, d, ws, "opus", high)
}

func TestACreateNamingAnEffortItsModelDoesNotTakeIsRefused(t *testing.T) {
	t.Parallel()
	// Arrange.
	d, repository := effortRepository(t)
	const high = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH

	// Act: the fake's haiku takes no level.
	resp, err := d.Client().CreateWorkspace(d.Ctx(), connect.NewRequest(effortCreate(repository, "haiku", "", high)))

	// Assert.
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	refused := resp.Msg.GetError().GetEffortNotSupported()
	if refused.GetModel() != "haiku" || refused.GetEffort() != high || len(refused.GetAccepted()) != 0 {
		t.Fatalf("result = %v, want effort_not_supported naming haiku and high", resp.Msg.GetResult())
	}
}

func TestSetEffortOnAWorkspaceCreatedWithoutAPromptIsTaken(t *testing.T) {
	t.Parallel()
	// Arrange: the workspace has had no turn (the 2026-12-23 refusal).
	d, repository := effortRepository(t)
	created, err := d.Client().CreateWorkspace(d.Ctx(), connect.NewRequest(effortCreate(repository, "opus", "", conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_LOW)))
	if err != nil || created.Msg.GetSuccess() == nil {
		t.Fatalf("CreateWorkspace = (%v, %v), want a success", created, err)
	}
	ws := created.Msg.GetSuccess().GetWorkspace()
	const high = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH

	// Act.
	resp, err := d.Client().SetEffort(d.Ctx(), connect.NewRequest(&zettelv1.SetEffortRequest{Workspace: ws, Effort: high}))

	// Assert.
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("SetEffort(high) = (%v, %v), want a success", resp, err)
	}
	awaitStartStating(d, ws, high)
	expectModelAndEffort(t, d, ws, "opus", high)
}

func TestACreatesEffortOutlivesADaemonRestartBeforeItsFirstTurn(t *testing.T) {
	t.Parallel()
	// Arrange: created with no prompt, so no session has started at the level.
	const high = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH
	d, repository := effortRepositoryOn(t, newOpened(t, harness.Opts{DurableState: true}))
	created, err := d.Client().CreateWorkspace(d.Ctx(), connect.NewRequest(effortCreate(repository, "opus", "", high)))
	if err != nil || created.Msg.GetSuccess() == nil {
		t.Fatalf("CreateWorkspace = (%v, %v), want a success", created, err)
	}
	ws := created.Msg.GetSuccess().GetWorkspace()
	d.Stop()
	if start := (&shimv1.StartSessionRequest{}); harness.ShimLoggedRequest(t, ws.GetDir(), harness.RPCStartSession, start) {
		t.Fatalf("the first daemon started the session with %v, want no start before the restart", start)
	}

	// Act.
	next := harness.StartDaemon(t, harness.Opts{StateDir: d.StateDir})
	expectModelAndEffort(t, next, ws, "opus", high)
	harness.StartSession(t, next, ws)

	// Assert.
	awaitStartStating(next, ws, high)
}

// awaitStartStating waits for a start of WS's session that states LEVEL.
//
// THE SHIM'S LOG, never the shim itself: a shim no turn follows is stood down
// as soon as it is up, often before the harness can dial it, and its log
// outlives it.
func awaitStartStating(d *harness.Daemon, ws *workspacev1.WorkspaceRef, level conversationv1.AgentEffortLevel) {
	start := &shimv1.StartSessionRequest{}
	d.AwaitShimLoggedRequestMatching(ws.GetDir(), harness.RPCStartSession, "a session start stating "+level.String(), start,
		func() bool { return start.GetEffort() == level })
}

// expectModelAndEffort fails the test unless WS's status answers MODEL and LEVEL.
func expectModelAndEffort(t *testing.T, d *harness.Daemon, ws *workspacev1.WorkspaceRef, model string, level conversationv1.AgentEffortLevel) {
	t.Helper()
	resp, err := d.Client().GetWorkspaceStatus(d.Ctx(), connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ws}))
	if err != nil {
		t.Fatalf("GetWorkspaceStatus: %v", err)
	}
	status := resp.Msg.GetSuccess().GetStatus()
	if status.GetModel().GetName() != model || status.GetEffort() != level {
		t.Fatalf("status answers model %v and effort %v, want %s and %v", status.GetModel(), status.Effort, model, level)
	}
}
