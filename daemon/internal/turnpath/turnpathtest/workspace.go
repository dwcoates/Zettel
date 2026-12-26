package turnpathtest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/integration/fakeshim/shimfacts"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/opentabs"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/resolve/topbar"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/turnpath"
)

// MainAgent is every shim's main agent.
const MainAgent = shimfacts.MainAgentID

// Workspace is one workspace of a driver: its session, and what its views
// show.
type Workspace struct {
	// ID is the workspace.
	ID ids.WorkspaceID

	d    *Driver
	shim *shim
	// activities counts the activities the main agent opened here, and frames
	// the frames served here that belong to no activity: each is an entry.
	activities, frames int

	mu      sync.Mutex
	current sessionwatcher.Watcher
}

// OpenWorkspace registers a workspace named NAME and brings its session up,
// free and waiting for a prompt.
func (d *Driver) OpenWorkspace(name string) *Workspace {
	d.t.Helper()
	w := d.RegisterWorkspace(name)
	w.StartSession()
	return w
}

// RegisterWorkspace registers a workspace named NAME with no session: its
// first prompt brings one up.
func (d *Driver) RegisterWorkspace(name string) *Workspace {
	d.t.Helper()
	return d.register(name, nil)
}

// RegisterChild registers a workspace named NAME, with no session, as a child
// of W.
func (w *Workspace) RegisterChild(name string) *Workspace {
	w.d.t.Helper()
	return w.d.register(name, &w.ID)
}

func (d *Driver) register(name string, parent *ids.WorkspaceID) *Workspace {
	d.t.Helper()
	w, repo := &Workspace{d: d}, d.t.TempDir()
	d.Do("register the workspace "+name, func(ctx context.Context) error {
		if _, _, err := d.DB.RegisterWorkspace(ctx, repo, workspacestate.RegisterFacts{
			Name: "main-of-" + name, Branch: "master", ParentBranch: "master", RepoDir: repo, DefaultBranch: "master",
		}); err != nil {
			return fmt.Errorf("register the repository's main checkout: %w", err)
		}
		dir := filepath.Join(repo, name)
		record, _, err := d.DB.RegisterWorkspace(ctx, dir, workspacestate.RegisterFacts{
			Name: name, Branch: name, ParentBranch: "master", Parent: parent, RepoDir: repo, DefaultBranch: "master",
		})
		if err != nil {
			return err
		}
		w.ID = record.ID
		w.shim = newShim(record.ID, d.Told, d.serves, func() int64 { return d.Clock.Now().UnixMilli() })
		w.shim.watcher = w.sessionWatcher
		d.dirs.set(record.ID, dir)
		d.mu.Lock()
		d.workspaces[record.ID] = w
		d.mu.Unlock()
		return w.bindViews(ctx, dir, name)
	})
	return w
}

// bindViews binds the four views to the workspace, as the workspace verbs do
// when they register one.
func (w *Workspace) bindViews(ctx context.Context, dir, name string) error {
	path := w.d.Path
	if err := path.Footer.SetWorkspaceDir(w.ID, dir); err != nil {
		return fmt.Errorf("bind the footer: %w", err)
	}
	if err := path.Topbar.SetWorkspaceDir(w.ID, dir); err != nil {
		return fmt.Errorf("bind the topbar: %w", err)
	}
	path.Topbar.SetNaming(w.ID, topbar.Naming{Name: name, ConfigDir: ConfigDir})
	path.Topbar.SetAccount(w.ID, topbar.Account{
		Email: accountEmail, ConfigDir: ConfigDir, DefaultModel: shimfacts.DefaultModel, Options: []topbar.AccountOption{{ConfigDir: ConfigDir, Email: accountEmail, Current: true}},
	})
	path.Feed.SetAccount(w.ID, accountEmail)
	path.Footer.SetAccount(w.ID, ConfigDir)
	return w.d.listRegistry(ctx, func(*sidebar.Registry) {})
}

// ListRegistry hands the roster its registry again, as one step: what the state
// holds, with CHANGE made to it.
func (d *Driver) ListRegistry(change func(*sidebar.Registry)) {
	d.t.Helper()
	d.Do("list the registry", func(ctx context.Context) error { return d.listRegistry(ctx, change) })
}

func (d *Driver) listRegistry(ctx context.Context, change func(*sidebar.Registry)) error {
	arrangement, err := d.DB.ReadArrangement(ctx)
	if err != nil {
		return fmt.Errorf("read the roster: %w", err)
	}
	registry := sidebar.Registry{
		Workspaces: arrangement.RosterWorkspaces(), Repositories: arrangement.Repositories,
		Subsections: arrangement.Subsections, RepositoryBlocks: arrangement.RepositoryBlocks,
		QueueMediators: arrangement.QueueMediators,
		View:           viewstate.DefaultSidebarView,
	}
	change(&registry)
	d.Path.Sidebar.SetRegistry(registry)
	return nil
}

// ConfigDir is the one account root the workspaces run under.
const ConfigDir = "/home/user/.claude"

// accountEmail is ConfigDir's account.
const accountEmail = "reader@example.com"

// StartSession brings the workspace's session up, as one step.
func (w *Workspace) StartSession() {
	w.d.t.Helper()
	w.d.Do("start the session of "+string(w.ID), func(ctx context.Context) error {
		return w.bringUp(ctx, w.d.Path.SessionWiring)
	})
}

// bringUp starts the session's watcher and tells the turn path the session
// came up, in the fleet's own order (internal/workspace/sessions.go).
func (w *Workspace) bringUp(ctx context.Context, wiring turnpath.SessionWiring) error {
	if _, up := w.sessionWatcher(); up {
		return nil
	}
	wiring.BringingUp(w.ID, true)
	defer wiring.BringingUp(w.ID, false)
	wiring.ShimLoading(w.ID, opentabs.Step{Kind: opentabs.StepStartingSession})
	if w.shim.fresh() {
		wiring.Feed.NoteFreshBook(w.ID)
	}
	if err := wiring.State.PutSession(w.d.ctx, sessionstate.Session{
		Workspace: w.ID, HostSessionID: "host-" + string(w.ID), VendorSessionID: w.shim.started.GetVendorSessionId(),
		ConfigDir: ConfigDir, Model: shimfacts.DefaultModel, PermissionMode: "auto", StartedAt: w.d.Clock.Now(),
	}); err != nil {
		return fmt.Errorf("record the session: %w", err)
	}
	watcher, err := sessionwatcher.Start(w.d.ctx, w.ID, w.shim,
		sessionapi.WatchStart{Started: w.shim.started, Opening: sessionapi.WorkspaceOpened()}, wiring.Sinks, w.d.Log)
	if err != nil {
		return fmt.Errorf("start the session watcher: %w", err)
	}
	w.mu.Lock()
	w.current = watcher
	w.mu.Unlock()
	// ONE ORDER, EVERY TIME, of the ones the fleet's own bring-up can take: the
	// session is up once both watches took their opening frames.
	if err := w.shim.awaitOpened(ctx); err != nil {
		return err
	}
	wiring.SessionUp(w.ID)
	wiring.ShimLoading(w.ID, opentabs.Step{Kind: opentabs.StepUp})
	return nil
}

// sessionWatcher answers the session's watcher, false with no session up.
func (w *Workspace) sessionWatcher() (sessionwatcher.Watcher, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.current, w.current != nil
}

// ---- prompts ----

// Submit sends TEXT as the reader's own prompt from the page and answers its
// turn. A prompt the queue refused fails the test.
func (w *Workspace) Submit(text string) ids.TurnID {
	w.d.t.Helper()
	turn, _ := w.SubmitAs(text, func(*promptapi.Submission) {})
	return turn
}

// SubmitAs is Submit with CHANGE made to the submission, answering what the
// queue did with it.
func (w *Workspace) SubmitAs(text string, change func(*promptapi.Submission)) (ids.TurnID, promptapi.Disposition) {
	w.d.t.Helper()
	sub := promptapi.Submission{
		WS: w.ID, Turn: ids.NewTurnID(), Said: Said(text), Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
	}
	change(&sub)
	var did promptapi.Disposition
	w.d.Do("submit the prompt "+strconv.Quote(text), func(ctx context.Context) error {
		var err error
		did, err = w.d.Path.Queue.Submit(ctx, sub)
		if err == nil && did.RefusedArm != "" {
			return fmt.Errorf("the queue refused the prompt: %s", did.RefusedArm)
		}
		return err
	})
	return sub.Turn, did
}

// Said is TEXT as a user's prompt.
func Said(text string) *conversationv1.UserSaid {
	return &conversationv1.UserSaid{Content: &conversationv1.UserContent{Blocks: []*conversationv1.UserContentBlock{
		{Block: &conversationv1.UserContentBlock_Text{Text: &conversationv1.TextBlock{Text: text}}},
	}}}
}

// RefusesNextStart has the shim refuse the next turn it is asked to start with
// CAUSE.
func (w *Workspace) RefusesNextStart(cause error) {
	w.shim.mu.Lock()
	defer w.shim.mu.Unlock()
	w.shim.refusal = cause
}

// ---- what the shim serves ----

// Running answers the turn the shim is running, "" for none.
func (w *Workspace) Running() ids.TurnID { return w.shim.runningTurn() }

// Say has the main agent write MARKDOWN as one settled response of the running
// turn, and answers the response's activity. The turn goes on.
func (w *Workspace) Say(markdown string) *conversationv1.AgentActivityId {
	w.d.t.Helper()
	w.activities++
	id := &conversationv1.AgentActivityId{Value: "activity-" + strconv.Itoa(w.activities)}
	response := func(r *conversationv1.AgentResponse) *conversationv1.AgentFrame {
		return ActivityFrame(&conversationv1.AgentActivity{ActivityId: id, Item: &conversationv1.AgentActivity_Response{Response: r}})
	}
	w.Serve(MainAgent, response(&conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Start{Start: &conversationv1.AgentResponseStart{}}}))
	w.Serve(MainAgent, response(&conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Update{Update: &conversationv1.AgentResponseUpdate{NewMarkdown: markdown}}}))
	w.Serve(MainAgent, response(&conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Success{Success: &conversationv1.AgentResponseSuccess{
		Prose:      &conversationv1.AgentResponseProse{Markdown: markdown},
		Authorship: &conversationv1.AgentResponseSuccess_FromModel{FromModel: &conversationv1.AgentResponseFromModel{}},
	}}}))
	return id
}

// Answer has the main agent write MARKDOWN as the running turn's answer and end
// the turn.
func (w *Workspace) Answer(markdown string) {
	w.d.t.Helper()
	w.End(&conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Success{Success: &conversationv1.AgentSuccess{
		Outcome: &conversationv1.AgentSuccess_Completed{Completed: &conversationv1.AgentCompleted{Answer: w.Say(markdown)}},
	}}})
}

// Fail ends the running turn with FAILURE.
func (w *Workspace) Fail(failure *conversationv1.AgentFailure) {
	w.d.t.Helper()
	w.End(&conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Failure{Failure: failure}})
}

// End ends the running turn with TERMINAL, a frame that carries a success or a
// failure.
func (w *Workspace) End(terminal *conversationv1.AgentFrame) {
	w.d.t.Helper()
	w.Serve(MainAgent, terminal)
}

// Stop has the reader stop the running turn, as the interrupt verb does
// (internal/workspace/interrupt.go): the shim confirms the kill, and the turn
// is stopping until the test serves its end (EndStopped).
func (w *Workspace) Stop() {
	w.d.t.Helper()
	w.d.Do("stop the running turn", func(ctx context.Context) error {
		turn := w.Running()
		if turn == "" {
			return errors.New("no turn runs")
		}
		w.d.Path.Footer.SetInterrupting(w.ID, true)
		withdrawn, err := w.d.Path.Queue.WithdrawUnstartedTurn(ctx, w.ID, turn)
		if err != nil {
			return err
		}
		// THE SHIM RUNS THIS TURN, so its start was taken and nothing is held.
		if withdrawn {
			return fmt.Errorf("the prompt of turn %q, which the shim runs, was withdrawn as one no session took", turn)
		}
		w.d.Told.note("Shim.KillTurn", w.ID, turn)
		w.d.Path.Queue.OnTurnStopping(ctx, w.ID, turn)
		return nil
	})
}

// EndStopped serves the end of the turn Stop stopped.
func (w *Workspace) EndStopped() {
	w.d.t.Helper()
	w.End(interruptedByUser(&conversationv1.AgentInterruptedByUser{
		Command: &conversationv1.AgentInterruptedByUser_Direct{Direct: &conversationv1.AgentInterruptedByUserDirect{}},
	}))
}

// Interrupt has the reader stop the running turn, which ends: Stop, then
// EndStopped.
func (w *Workspace) Interrupt() {
	w.d.t.Helper()
	w.Stop()
	w.EndStopped()
}

// FoldPrompt has the running turn read TURN's prompt, which was sent to join
// it.
func (w *Workspace) FoldPrompt(turn ids.TurnID, text string) {
	w.d.t.Helper()
	into := w.Running()
	w.serve("the folded prompt of turn "+string(turn), func() error {
		return w.shim.serveEntry(MainAgent, w.shim.place(into, "prompt:"+string(turn), &conversationv1.HistoryEntry{
			Entry: &conversationv1.HistoryEntry_UserPrompt{UserPrompt: &conversationv1.AgentPrompt{
				Id: &conversationv1.TurnId{Value: string(turn)}, Agent: &conversationv1.AgentId{Value: MainAgent}, Said: Said(text),
				Origin:     conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
				FoldedInto: &conversationv1.TurnId{Value: string(into)},
			}},
		}))
	})
}

// Serve serves one frame of AGENT, in the running turn. An activity's frames
// rewrite one entry, by its id.
func (w *Workspace) Serve(agent string, frame *conversationv1.AgentFrame) {
	w.d.t.Helper()
	w.ServeIn(w.Running(), agent, frame)
}

// ServeIn is Serve in TURN, for work that outlived the turn that began it.
func (w *Workspace) ServeIn(turn ids.TurnID, agent string, frame *conversationv1.AgentFrame) {
	w.d.t.Helper()
	w.frames++
	key := "frame:" + agent + ":" + strconv.Itoa(w.frames)
	if id := frame.GetUpdate().GetActivity().GetActivityId().GetValue(); id != "" {
		key = "activity:" + id
	}
	w.serve("a frame of "+agent, func() error { return w.shim.serveFrame(agent, turn, key, frame) })
}

// ServeEntry serves one entry on AGENT's book exactly as AT places it, for a
// test that replays a recorded stream.
func (w *Workspace) ServeEntry(agent string, at *conversationv1.HistoryEntryAt) {
	w.d.t.Helper()
	w.serve("an entry of "+agent, func() error { return w.shim.serveEntry(agent, at) })
}

// ServeUpdate serves one session update.
func (w *Workspace) ServeUpdate(u *conversationv1.SessionUpdate) {
	w.d.t.Helper()
	w.serve("a session update", func() error { return w.shim.serveUpdate(u) })
}

// ServeMeasurements serves one frame of the shim's own measurements.
func (w *Workspace) ServeMeasurements(m *shimv1.ShimMeasurements) {
	w.d.t.Helper()
	w.serve("the shim's measurements", func() error { return w.shim.serveMeasurements(m) })
}

// ServeBash serves one frame of the detached shell WORK.
func (w *Workspace) ServeBash(work string, bash *conversationv1.AgentBash) {
	w.d.t.Helper()
	w.serve("a frame of the shell "+work, func() error { return w.shim.serveBash(work, bash) })
}

// serve owes RUN to the shim's watch as one step.
func (w *Workspace) serve(what string, run func() error) {
	w.d.t.Helper()
	w.d.Do("serve "+what, func(context.Context) error {
		w.d.serves.now(what, run)
		return nil
	})
}
