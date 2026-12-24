package turnpathtest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/integration/fakeshim/shimfacts"
	"zettel/daemon/integration/fakestore"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/sessionwatcher"
	"zettel/daemon/internal/sessionwatcher/watchtest"
	"zettel/daemon/internal/shimclient"
)

// shim is one workspace's shim, in memory: the client its session watcher
// watches, the delivery surface its prompt queue sends through, and the store
// its feed reads history from, over one book.
//
// IT ANSWERS AS THE FAKE SHIM DOES (daemon/integration/fakeshim): the same
// opening frames, a start that opens or joins a turn, and a killed turn that
// ends on the stream. A frame it serves by itself goes through SERVES, so it is
// routed in the step that caused it. A session comes up once and stays up
// (driver.go), so every watch opens on a fresh book.
type shim struct {
	*watchtest.Client

	ws      ids.WorkspaceID
	started *conversationv1.SessionStarted
	told    *Told
	serves  *serves
	// watcher answers the session's watcher once it is up.
	watcher func() (sessionwatcher.Watcher, bool)
	// now is the instant an entry is placed at, in milliseconds.
	now func() int64

	// opened is closed once both of the session's watches took their opening
	// frames, which opening counts down.
	opened  chan struct{}
	opening atomic.Int32

	mu      sync.Mutex
	session *watchtest.Stream[*shimv1.WatchSessionResponse]
	// agents is each agent's open watch, by agent id.
	agents map[string]*watchtest.Stream[*shimv1.WatchAgentResponse]
	shells map[string]*watchtest.Stream[*conversationv1.AgentBash]
	// books is every entry served, by agent, oldest first.
	books map[string][]*conversationv1.HistoryEntryAt
	// placed counts the entries this shim placed itself, and pointers holds the
	// pointer each upsert key was first served at.
	placed   int
	placedAt int64 // the newest one's instant, in milliseconds
	pointers map[string]*conversationv1.HistoryEntryAt
	// running is the open turn, "" for none, and joining the turns sent to join
	// it, oldest first.
	running ids.TurnID
	joining []ids.TurnID
	// refusal is what the next StartTurn is refused with, nil for none.
	refusal error
}

func newShim(ws ids.WorkspaceID, told *Told, serves *serves, now func() int64) *shim {
	s := &shim{
		opened: make(chan struct{}),
		Client: watchtest.NewClient(), ws: ws, told: told, serves: serves, now: now,
		started: shimfacts.StartedSession("vendor-"+string(ws), shimfacts.DefaultBuildSHA, shimfacts.DefaultModel),
		agents:  map[string]*watchtest.Stream[*shimv1.WatchAgentResponse]{},
		shells:  map[string]*watchtest.Stream[*conversationv1.AgentBash]{},
		books:   map[string][]*conversationv1.HistoryEntryAt{}, pointers: map[string]*conversationv1.HistoryEntryAt{},
	}
	s.opening.Store(2)
	return s
}

// tookOpening notes that one of the session's two watches, its own and its
// main agent's, took its opening frames.
func (s *shim) tookOpening() {
	if s.opening.Add(-1) == 0 {
		close(s.opened)
	}
}

// awaitOpened waits until both of the session's watches took their opening
// frames.
func (s *shim) awaitOpened(ctx context.Context) error {
	select {
	case <-s.opened:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("turnpathtest: the opening frames of %s's session were never taken: %w", s.ws, ctx.Err())
	}
}

// ---- the watches ----

// WatchSession implements shimclient.Client: the watch opens at once, and its
// opening frames are served in the same step.
func (s *shim) WatchSession(ctx context.Context) (shimclient.Stream[*shimv1.WatchSessionResponse], error) {
	stream, err := s.Client.WatchSession(ctx)
	if err != nil {
		return nil, err
	}
	opened := <-s.Client.SessionOpens
	s.serves.now("the session watch's opening frames", func() error {
		s.mu.Lock()
		s.session = opened
		s.mu.Unlock()
		for _, u := range []*conversationv1.SessionUpdate{shimfacts.HealthyDiagnostics(), shimfacts.DefaultContextUsage()} {
			if err := s.serveUpdate(u); err != nil {
				return err
			}
		}
		if err := opened.SendRouted(&shimv1.WatchSessionResponse{Frame: &shimv1.WatchSessionResponse_SessionStarted{SessionStarted: s.started}}); err != nil {
			return err
		}
		s.tookOpening()
		return nil
	})
	return stream, nil
}

// WatchAgent implements shimclient.Client: the watch opens at once, and its
// opening page is served in the same step.
func (s *shim) WatchAgent(ctx context.Context, req *shimv1.WatchAgentRequest) (shimclient.Stream[*shimv1.WatchAgentResponse], error) {
	stream, err := s.Client.WatchAgent(ctx, req)
	if err != nil {
		return nil, err
	}
	open := <-s.Client.AgentOpens
	agent := agentOf(open.Req.GetTarget())
	s.serves.now("the opening page of "+agent+"'s watch", func() error {
		page, err := shimfacts.OpeningPage(open.Req)
		if err != nil {
			return err
		}
		if err := open.Stream.SendRouted(&shimv1.WatchAgentResponse{Frame: &shimv1.WatchAgentResponse_Page{Page: page}}); err != nil {
			return err
		}
		s.mu.Lock()
		s.agents[agent] = open.Stream
		s.mu.Unlock()
		if agent == shimfacts.MainAgentID {
			s.tookOpening()
		}
		return nil
	})
	return stream, nil
}

// WatchBash implements shimclient.Client: the watch opens at once. Its frames
// are the test's to serve.
func (s *shim) WatchBash(ctx context.Context, work *conversationv1.DetachedWorkId) (shimclient.Stream[*conversationv1.AgentBash], error) {
	stream, err := s.Client.WatchBash(ctx, work)
	if err != nil {
		return nil, err
	}
	open := <-s.Client.BashOpens
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shells[open.Work.GetValue()] = open.Stream
	return stream, nil
}

// agentOf is the agent an unset or set watch target names.
func agentOf(target *conversationv1.AgentId) string {
	if target.GetValue() == "" {
		return shimfacts.MainAgentID
	}
	return target.GetValue()
}

// ---- what is served ----

// serveUpdate serves one session update and answers once it is routed.
func (s *shim) serveUpdate(u *conversationv1.SessionUpdate) error {
	return s.serveSession(&shimv1.WatchSessionResponse{Frame: &shimv1.WatchSessionResponse_Update{Update: u}})
}

// serveMeasurements serves the shim's own measurements and answers once they
// are folded.
func (s *shim) serveMeasurements(m *shimv1.ShimMeasurements) error {
	return s.serveSession(&shimv1.WatchSessionResponse{Frame: &shimv1.WatchSessionResponse_Measurements{Measurements: m}})
}

func (s *shim) serveSession(frame *shimv1.WatchSessionResponse) error {
	s.mu.Lock()
	stream := s.session
	s.mu.Unlock()
	if stream == nil {
		return fmt.Errorf("turnpathtest: no session watch of %s is open to serve the frame on", s.ws)
	}
	return stream.SendRouted(frame)
}

// serveBash serves one frame of WORK's shell and answers once it is routed.
func (s *shim) serveBash(work string, bash *conversationv1.AgentBash) error {
	s.mu.Lock()
	stream, ok := s.shells[work]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("turnpathtest: no watch of the shell %s is open", work)
	}
	return stream.SendRouted(bash)
}

// serveEntry keeps one entry on AGENT's book, serves it on AGENT's watch, and
// answers once it is routed.
func (s *shim) serveEntry(agent string, at *conversationv1.HistoryEntryAt) error {
	s.mu.Lock()
	stream, ok := s.agents[agent]
	if ok {
		s.keepLocked(agent, at)
		s.settleTurnLocked(agent, at)
	}
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("turnpathtest: no watch of the agent %s is open: a subagent's frames are served once the frame that announced it is", agent)
	}
	return stream.SendRouted(&shimv1.WatchAgentResponse{Frame: &shimv1.WatchAgentResponse_Entry{Entry: at}})
}

// settleTurnLocked moves the shim's own turn on by an entry it serves: a main
// agent's terminal ends the running turn and starts the first one joining it,
// and a folded prompt ends its join. The caller holds s.mu.
func (s *shim) settleTurnLocked(agent string, at *conversationv1.HistoryEntryAt) {
	if agent != shimfacts.MainAgentID {
		return
	}
	if prompt := at.GetEntry().GetUserPrompt(); prompt.GetFoldedInto() != nil {
		for i, turn := range s.joining {
			if string(turn) == prompt.GetId().GetValue() {
				s.joining = append(s.joining[:i:i], s.joining[i+1:]...)
				break
			}
		}
	}
	if frame := at.GetEntry().GetAgentFrame(); frame.GetSuccess() != nil || frame.GetFailure() != nil {
		s.running = ""
		if len(s.joining) > 0 {
			s.running, s.joining = s.joining[0], s.joining[1:]
		}
	}
}

// keepLocked files one entry on AGENT's book, in place of the one it rewrites:
// the store keeps one row under each pointer. The caller holds s.mu.
func (s *shim) keepLocked(agent string, at *conversationv1.HistoryEntryAt) {
	for i, held := range s.books[agent] {
		if held.GetAt().GetValue() == at.GetAt().GetValue() {
			s.books[agent][i] = at
			return
		}
	}
	s.books[agent] = append(s.books[agent], at)
}

// place answers ENTRY of TURN as the store serves it under upsert key KEY: at
// the pointer and place the key was first written at, which for a new key are
// the next pointer and the clock's instant. THE CLOCK STANDS STILL BETWEEN A
// TEST'S ADVANCES, so an entry's instant is at least a millisecond after the
// one before it: the feed orders its rows by these, and one it draws itself, as
// a prompt ahead of its entry, it keys a millisecond after the newest entry.
func (s *shim) place(turn ids.TurnID, key string, entry *conversationv1.HistoryEntry) *conversationv1.HistoryEntryAt {
	s.mu.Lock()
	defer s.mu.Unlock()
	first, ok := s.pointers[key]
	if !ok {
		s.placed++
		s.placedAt = max(s.now(), s.placedAt+1)
		first = shimfacts.ServedEntry("p-"+strconv.Itoa(s.placed), string(turn), s.placedAt, entry)
		first.GetRecordedPlace().Ordinal = uint32(s.placed)
		s.pointers[key] = first
		return first
	}
	return &conversationv1.HistoryEntryAt{At: first.GetAt(), Turn: first.GetTurn(), Place: first.GetPlace(), Entry: entry}
}

// serveFrame serves FRAME of AGENT in TURN under upsert key KEY.
func (s *shim) serveFrame(agent string, turn ids.TurnID, key string, frame *conversationv1.AgentFrame) error {
	return s.serveEntry(agent, s.place(turn, key, agentEntry(agent, frame)))
}

// fresh reports that this shim has served no entry: its conversation is empty.
func (s *shim) fresh() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.books) == 0
}

// runningTurn answers the open turn, "" for none.
func (s *shim) runningTurn() ids.TurnID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// ---- the history the feed reads (turnpath.History) ----

// readHistory is the newest page of TARGET's book, or the page before AFTER.
func (s *shim) readHistory(target *conversationv1.AgentId, after *conversationv1.HistoryPointer) (*conversationv1.HistoryPage, error) {
	agent := agentOf(target)
	s.mu.Lock()
	defer s.mu.Unlock()
	page, ok := fakestore.Page(s.books[agent], after, fakestore.DefaultPageSize)
	if !ok {
		return nil, fmt.Errorf("turnpathtest: %s's book never served the entry at %s", agent, after.GetValue())
	}
	return page, nil
}

// histories reads each workspace's history from its shim. The reads a
// workspace that is no fork and sends no cross-session message never makes are
// refused.
type histories struct {
	of   func(ids.WorkspaceID) (*shim, bool)
	told *Told
}

func (h histories) ReadHistory(_ context.Context, ws ids.WorkspaceID, target *conversationv1.AgentId, after *conversationv1.HistoryPointer) (*conversationv1.HistoryPage, error) {
	s, ok := h.of(ws)
	if !ok {
		return nil, fmt.Errorf("turnpathtest: the workspace %s was never opened, so it has no history", ws)
	}
	h.told.note("History.ReadHistory", ws, target.GetValue())
	return s.readHistory(target, after)
}

func (h histories) ReadInherited(context.Context, ids.WorkspaceID, *conversationv1.AgentId, *conversationv1.HistoryPointer, int64) (*conversationv1.HistoryPage, error) {
	return nil, errors.New("turnpathtest: no driver's workspace is a fork, so none inherits a past")
}

func (h histories) ResolvePeerDelivery(context.Context, ids.WorkspaceID, string) (feed.PeerDeliveryEnds, error) {
	return feed.PeerDeliveryEnds{}, errors.New("turnpathtest: no driver's store holds a cross-session message")
}

func (h histories) ResolveVendorTask(context.Context, ids.WorkspaceID, string, string) (feed.VendorTaskAgent, error) {
	return feed.VendorTaskAgent{}, errors.New("turnpathtest: no driver's store holds a vendor task")
}

// ---- the delivery surface (promptqueue.Sender) ----

// sender is the shim as the prompt queue delivers to it.
type sender struct{ shim *shim }

// StartTurn opens the turn, once the main watch stands, as the fleet's sender
// does.
func (d sender) StartTurn(ctx context.Context, turn ids.TurnID, said *conversationv1.UserSaid, origin conversationv1.PromptOrigin, _ *promptqueue.SentBy) (*shimv1.StartTurnSuccess, error) {
	return d.start(ctx, turn, said, origin, false)
}

// JoinRunningTurn sends the prompt to join the running turn.
func (d sender) JoinRunningTurn(ctx context.Context, turn ids.TurnID, said *conversationv1.UserSaid, origin conversationv1.PromptOrigin, _ *promptqueue.SentBy) (*shimv1.StartTurnSuccess, error) {
	return d.start(ctx, turn, said, origin, true)
}

// StartInterjection opens the turn of a prompt that interrupted the running
// one.
func (d sender) StartInterjection(ctx context.Context, turn ids.TurnID, said *conversationv1.UserSaid, origin conversationv1.PromptOrigin, _ *promptqueue.SentBy, _ string) (*shimv1.StartTurnSuccess, error) {
	return d.start(ctx, turn, said, origin, false)
}

func (d sender) start(ctx context.Context, turn ids.TurnID, said *conversationv1.UserSaid, origin conversationv1.PromptOrigin, join bool) (*shimv1.StartTurnSuccess, error) {
	s := d.shim
	watcher, ok := s.watcher()
	if !ok {
		return nil, fmt.Errorf("%w: no watcher stands for turn %q", promptqueue.ErrSessionNotWatched, turn)
	}
	if err := watcher.AwaitMainWatching(ctx); err != nil {
		return nil, fmt.Errorf("wait for the main watch before turn %q: %w", turn, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refusal != nil {
		err := s.refusal
		s.refusal = nil
		return nil, err
	}
	switch {
	case join && s.running == "":
		return nil, fmt.Errorf("turnpathtest: no turn is open for turn %q to join", turn)
	case join:
		s.joining = append(s.joining, turn)
	case s.running != "":
		return nil, fmt.Errorf("turnpathtest: turn %q was started while turn %q still runs", turn, s.running)
	default:
		s.running = turn
	}
	prompt := &conversationv1.AgentPrompt{
		Id: &conversationv1.TurnId{Value: string(turn)}, Agent: &conversationv1.AgentId{Value: shimfacts.MainAgentID},
		Said: said, Origin: origin,
	}
	// THE STORE SERVES THE PROMPT ON THE WATCH, after the start was answered. A
	// joining prompt is served once the vendor reads it, which is the test's to
	// say (Workspace.FoldPrompt).
	if !join {
		s.serves.after("the prompt of turn "+string(turn), func() error {
			return s.serveEntry(shimfacts.MainAgentID, s.place(turn, "prompt:"+string(turn), &conversationv1.HistoryEntry{Entry: &conversationv1.HistoryEntry_UserPrompt{UserPrompt: prompt}}))
		})
	}
	s.told.note("Shim.StartTurn", s.ws, turn)
	return &shimv1.StartTurnSuccess{Prompt: prompt}, nil
}

// PromptAgent records a prompt sent to one agent.
func (d sender) PromptAgent(_ context.Context, agent *conversationv1.AgentId, _ *conversationv1.UserSaid) error {
	d.shim.told.note("Shim.PromptAgent", d.shim.ws, agent.GetValue())
	return nil
}

// KillTurn is the queue's own interrupt: the shim confirms it, and the turn
// ends on the stream once the step's other work is over, as the real shim's
// does.
func (d sender) KillTurn(_ context.Context, turn ids.TurnID, _ bool, by *conversationv1.AgentInterruptedByUser) error {
	s := d.shim
	s.told.note("Shim.KillTurn", s.ws, turn)
	s.serves.after("the killed turn's end", func() error {
		return s.serveFrame(shimfacts.MainAgentID, turn, "terminal:"+string(turn), interruptedByUser(by))
	})
	return nil
}

func (d sender) SetModel(_ context.Context, model string) error {
	d.shim.told.note("Shim.SetModel", d.shim.ws, model)
	return nil
}

func (d sender) SetPermissionMode(_ context.Context, mode string) error {
	d.shim.told.note("Shim.SetPermissionMode", d.shim.ws, mode)
	return nil
}

func (d sender) RollBackTurn(_ context.Context, turn ids.TurnID) error {
	d.shim.told.note("Shim.RollBackTurn", d.shim.ws, turn)
	return nil
}

// ---- the frames ----

// agentEntry is FRAME of AGENT as an entry of its book.
func agentEntry(agent string, frame *conversationv1.AgentFrame) *conversationv1.HistoryEntry {
	frame.AgentId = &conversationv1.AgentId{Value: agent}
	return &conversationv1.HistoryEntry{Entry: &conversationv1.HistoryEntry_AgentFrame{AgentFrame: frame}}
}

func interruptedByUser(by *conversationv1.AgentInterruptedByUser) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Success{Success: &conversationv1.AgentSuccess{
		Outcome: &conversationv1.AgentSuccess_Interrupted{Interrupted: &conversationv1.AgentInterrupted{
			Cause: &conversationv1.AgentInterrupted_ByUser{ByUser: by},
		}},
	}}}
}
