package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/desktopnotify"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/wsm"
	"zettel/logging/clock"
)

// THE EDITOR ACROSS A HANDOVER (docs/investigations/
// 2026-12-23-editor-across-a-handover.md). Emacs holds ONE WatchDaemon
// stream, with the daemon that accepts on the shared address. That daemon, the
// HOLDER, stands the editor on every other live daemon by RelayEditor, so each
// of them knows Emacs's focus, reach and process, and has a stream to push an
// event about a workspace it serves onto. Every event is pushed by the one
// daemon it happened on, onto the one stream the editor stands there by, so
// Emacs is told it exactly once.

// opEditorRelay is the operation the relay's records carry.
const opEditorRelay = "daemon.server.relay_editor"

// DaemonPeers is the other live daemons of this state root
// (daemonpeers.Peers).
type DaemonPeers interface {
	// Elders answers the instances that ran when this daemon booted.
	Elders() []string
	// Addresses answers the private address of every other live daemon.
	Addresses() []string
}

// editorHolder is the daemon holding an Emacs's own WatchDaemon stream.
type editorHolder struct {
	// instance is its instance id.
	instance string
	// elders are the instances that already ran when it booted.
	elders []string
	// stream orders that daemon's own streams by their arrival, and is zero
	// for a stream held here, which its watcher's seq orders.
	stream uint64
}

// editorRelay is one stream's Emacs being stood on one other daemon.
type editorRelay struct {
	target string
	// settled is closed once that daemon stands the editor, or never will.
	settled chan struct{}
	once    sync.Once
}

func (r *editorRelay) settle() { r.once.Do(func() { close(r.settled) }) }

// errStreamEnded is what a stream's body returns once it has sent its own
// planned ending (endOwnStream): nothing follows it (serveThenEnd).
var errStreamEnded = errors.New("server: the stream sent its planned ending")

// ---- standing the editor on this daemon ----

// newEditorWatcher answers an Emacs stream's watcher, not yet standing:
// attachEditor stands it. PROCESS is the operating-system process the Emacs
// stated, nil for none. CANCEL ends the stream's own context.
func newEditorWatcher(ctx context.Context, cancel context.CancelFunc, editor *zettelv1.EditorInstance, process *zettelv1.EditorProcess, holder editorHolder) *daemonWatcher {
	return &daemonWatcher{
		sent: make(chan struct{}), elisp: newEditorQueue(),
		emacs: true, editor: editor.GetValue(), process: process, holder: holder, unattached: true,
		ctx: ctx, cancel: cancel, moved: make(chan struct{}),
	}
}

// attachEditor stands W as the editor's stream on this daemon: its focus, its
// recency reach and its process live from here until the returned release,
// and every push to the editors reaches it. It answers false, standing
// nothing, when a newer daemon's stream already stands the same Emacs here.
//
// OF TWO STREAMS OF ONE EMACS, THE NEWER DAEMON'S IS THE CURRENT ONE. Emacs's
// own stream moves only from an older daemon to a newer one, so W gives way to
// a standing stream exactly when W's holder is one of that stream's holder's
// elders, and supersedes it otherwise, whichever arrived last. A superseded
// stream takes no further push: it writes what it was already owed and ends
// (endMoved), so no event is lost and none is told on both. Two relays of one
// holder are judged by the order Emacs opened the streams they serve there.
// Two streams Emacs opened here itself are not judged: the later is a
// reconnect, and the earlier ends with its connection.
//
// WHAT EMACS REPORTED STANDS THROUGH THE MOVE. The reach a superseded stream
// held is kept, so no gutter goes out for the length of the move. So is the
// focus, when W is Emacs's own stream: Emacs reports its focus as soon as it
// links here, and that report, not the stream's own statement, is what finds a
// gain made in between and claims its banner.
func (s *server) attachEditor(w *daemonWatcher, focused bool) (release func(), stands bool) {
	// The attach is one step: the streams' standing and the editor's facts
	// move together, so the facts are always the standing stream's.
	s.editorAttachMu.Lock()
	defer s.editorAttachMu.Unlock()
	superseded, stands := s.standEditorWatcher(w)
	if !stands {
		s.log.Info(opEditorRelay, "a newer daemon's stream already stands this Emacs here; the arriving stream ends", dlog.Context{
			"stream": w.id, "holder": w.holder.instance, "relayed": w.relayed,
		})
		return nil, false
	}
	for _, older := range superseded {
		s.log.Info(opEditorRelay, "an Emacs stream was superseded; it ends once it has written what it was owed", dlog.Context{
			"stream": older.id, "holder": older.holder.instance, "superseded_by": w.id, "superseding_holder": w.holder.instance,
		})
	}
	// EMACS'S FOCUS LIVES AND DIES WITH THIS STREAM: attached from the
	// request, and released when the stream ends, after which Emacs reads as
	// unfocused.
	moved := len(superseded) > 0
	if moved && !w.relayed {
		focused = s.deps.Banners.Focus().Focused()
	}
	releases := []func(){s.deps.Banners.Focus().Attach(focused)}
	// EMACS'S RECENCY REACH LIVES AND DIES WITH THIS STREAM too: it stands
	// empty until Emacs reports it, unless the stream only moved, and the
	// stream's end clears every row's gutter
	// (endpoint_report_recency_reach.proto).
	if !moved {
		s.setReach(nil)
	}
	releases = append(releases, s.deps.Sidebar.AttachRecencyReach(moved))
	// THE MEASURED EMACS IS THIS STREAM'S, for the same reason. An Emacs whose
	// elisp predates the field states no process and is not measured.
	if w.process != nil {
		releases = append(releases, s.deps.Emacs.AttachEmacs(int(w.process.GetPid())))
	} else {
		s.log.Info("WatchDaemon", "the Emacs stream stated no process; this Emacs is not measured", nil)
	}
	// A SUPERSEDED STREAM ENDS ONLY NOW. Its end releases the facts it held,
	// so were it let go before W held them, a report of Emacs's in between
	// would find no editor here and be refused.
	for _, older := range superseded {
		close(older.moved)
	}
	return func() {
		for _, r := range slices.Backward(releases) {
			r()
		}
	}, true
}

// standEditorWatcher judges W against every stream the same Emacs stands here
// by, and stands it unless it gives way, answering the streams it superseded,
// which the caller lets go once W holds the editor's facts (attachEditor).
func (s *server) standEditorWatcher(w *daemonWatcher) (superseded []*daemonWatcher, stands bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for other := range s.daemonWatchers {
		switch {
		case other == w, !other.standsEditor(), other.editor != w.editor, !w.relayed && !other.relayed:
			continue
		case slices.Contains(other.holder.elders, w.holder.instance),
			other.holder.instance == w.holder.instance && other.holder.stream > w.holder.stream:
			return nil, false
		}
		superseded = append(superseded, other)
	}
	w.unattached = false
	for _, older := range superseded {
		older.superseded = true
		// THE ANNOUNCER WAITS FOR NOTHING FROM A STREAM THAT IS MOVING: Emacs
		// follows the newer daemon's.
		older.done()
		// AN EVALUATION IT WAS PUSHED IS STILL ANSWERED: the same Emacs reads
		// it, whichever stream now stands it here.
		s.evals.editorMoved(older, w)
	}
	// A STREAM ARRIVING AFTER THE SUCCESSOR ACCEPTED IS TOLD SO TOO.
	if !w.relayed && s.editorsHandedOff {
		s.queuePush(w, successorAcceptingPush())
	}
	// AN EMACS THAT WAS NOT HERE IS TOLD THE LATEST PROGRESS, which may end an
	// operation it issued before the daemon it asked went away. One whose
	// stream only moved was told it there.
	if len(superseded) == 0 && s.latestProgress != nil {
		s.queuePush(w, s.latestProgress)
	}
	return superseded, true
}

// endMoved ends a superseded stream: it writes every push W was already owed,
// those still crossing to it from the daemons it relays the editor to
// included, then ENDING as its last frame. SEND writes one push.
func endMoved[R any](s *server, w *daemonWatcher, rpc string, out streamSink[R], ending *R, send func(addressedPush) error) error {
	idle := make(chan struct{})
	inflight.Standing(func() {
		// Nothing opens a relay for a superseded stream, so this wait's count
		// only falls.
		w.relays.Wait()
		close(idle)
	})
	for crossing := true; crossing; {
		select {
		case <-w.ctx.Done():
			return nil
		case <-w.elisp.ready:
			if push, waited := w.elisp.take(); waited && send(push) != nil {
				return nil
			}
		case <-idle:
			crossing = false
		}
	}
	// NOTHING IS QUEUED ONTO IT ANY MORE, so what is there is all there is.
	for {
		push, waited := w.elisp.take()
		if !waited {
			break
		}
		if send(push) != nil {
			return nil
		}
	}
	return endOwnStream(s, rpc, out, ending)
}

// ---- the peer: another daemon stands Emacs here ----

// RelayEditor stands an Emacs another daemon holds on this one, and carries
// what this daemon has for it back (endpoint_relay_editor.proto).
func (s *server) RelayEditor(
	ctx context.Context,
	req *connect.Request[zettelv1.RelayEditorRequest],
	out *connect.ServerStream[zettelv1.RelayEditorResponse],
) error {
	return serveThenEnd(s, "RelayEditor", out, relayEnding(), func() error {
		return s.relayEditor(ctx, req.Msg, out)
	})
}

// relayEnding is the relay's planned ending frame.
func relayEnding() *zettelv1.RelayEditorResponse {
	return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_Ending{Ending: &zettelv1.DaemonStreamEnding{}}}
}

func (s *server) relayEditor(ctx context.Context, msg *zettelv1.RelayEditorRequest, out streamSink[zettelv1.RelayEditorResponse]) error {
	if err := validateRelayEditorRequest(msg); err != nil {
		return err
	}
	streamCtx, cancel := s.streamContext(ctx)
	defer cancel()
	holder := editorHolder{instance: msg.GetHolder().GetInstance(), elders: msg.GetHolder().GetElders(), stream: msg.GetHolder().GetStream()}
	w := newEditorWatcher(streamCtx, cancel, msg.GetEditor(), msg.GetProcess(), holder)
	w.relayed = true
	// THE STAND-DOWN ANNOUNCEMENT NEVER CROSSES a relay, so no exit waits for
	// one to carry it.
	w.done()
	s.addDaemonWatcher(w)
	defer s.removeDaemonWatcher(w)
	release, stands := s.attachEditor(w, isFocused(msg.GetFocus()))
	s.acceptStream(ctx, "RelayEditor")
	if !stands {
		return endOwnStream(s, "RelayEditor", out, relayEnding())
	}
	defer release()
	fields := dlog.Context{"stream": w.id, "holder": holder.instance}
	s.log.Info(opEditorRelay, "the editor stands here through the daemon holding its stream", fields)
	attached := &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_Attached{Attached: &zettelv1.RelayEditorAttached{}}}
	if err := out.Send(attached); err != nil {
		s.log.Info(opEditorRelay, "the daemon holding the editor's stream went away before it was told the editor stands here", dlog.WithCause(fields, err))
		return nil
	}
	send := func(p addressedPush) error {
		defer p.sent()
		if err := out.Send(relayedPush(p.push)); err != nil {
			s.log.Error(opEditorRelay, "the daemon holding the editor's stream went away with a push unwritten; the push did not reach the editor",
				dlog.WithCause(dlog.Merge(fields, dlog.Context{"push": pushArm(p.push)}), err))
			return err
		}
		return nil
	}
	for {
		select {
		case <-streamCtx.Done():
			s.log.Info(opEditorRelay, "the daemon holding the editor's stream ended the relay, or this daemon's own streams ended; the editor stands here no more", fields)
			return nil
		case <-w.moved:
			return endMoved(s, w, "RelayEditor", out, relayEnding(), send)
		case <-w.elisp.ready:
			if p, waited := w.elisp.take(); waited && send(p) != nil {
				return nil
			}
		}
	}
}

// relayedPush is an event push as it crosses to the daemon holding Emacs's
// stream. An arm that states a fact of this daemon's own never crosses, so one
// queued onto a relayed stream is a broken invariant (directEditor).
func relayedPush(push *zettelv1.WatchDaemonResponse) *zettelv1.RelayEditorResponse {
	switch p := push.GetPush().(type) {
	case *zettelv1.WatchDaemonResponse_MutationProgress:
		return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_MutationProgress{MutationProgress: p.MutationProgress}}
	case *zettelv1.WatchDaemonResponse_NotificationClicked:
		return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_NotificationClicked{NotificationClicked: p.NotificationClicked}}
	case *zettelv1.WatchDaemonResponse_SelectRequested:
		return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_SelectRequested{SelectRequested: p.SelectRequested}}
	case *zettelv1.WatchDaemonResponse_Evaluate:
		return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_Evaluate{Evaluate: p.Evaluate}}
	case *zettelv1.WatchDaemonResponse_NewThreadRequested:
		return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_NewThreadRequested{NewThreadRequested: p.NewThreadRequested}}
	case *zettelv1.WatchDaemonResponse_ProjectCreated:
		return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_ProjectCreated{ProjectCreated: p.ProjectCreated}}
	case *zettelv1.WatchDaemonResponse_AddRepositoryRequested:
		return &zettelv1.RelayEditorResponse{Push: &zettelv1.RelayEditorResponse_AddRepositoryRequested{AddRepositoryRequested: p.AddRepositoryRequested}}
	}
	panic(fmt.Sprintf("server: a push that never crosses a relay was queued onto one: %T", push.GetPush()))
}

// carriedPush is relayedPush's inverse: the event as Emacs's own stream
// carries it. The relay's own frames (attached, ending) and an arm this build
// does not name answer false.
func carriedPush(push *zettelv1.RelayEditorResponse) (*zettelv1.WatchDaemonResponse, bool) {
	switch p := push.GetPush().(type) {
	case *zettelv1.RelayEditorResponse_MutationProgress:
		return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_MutationProgress{MutationProgress: p.MutationProgress}}, true
	case *zettelv1.RelayEditorResponse_NotificationClicked:
		return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_NotificationClicked{NotificationClicked: p.NotificationClicked}}, true
	case *zettelv1.RelayEditorResponse_SelectRequested:
		return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_SelectRequested{SelectRequested: p.SelectRequested}}, true
	case *zettelv1.RelayEditorResponse_Evaluate:
		return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_Evaluate{Evaluate: p.Evaluate}}, true
	case *zettelv1.RelayEditorResponse_NewThreadRequested:
		return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_NewThreadRequested{NewThreadRequested: p.NewThreadRequested}}, true
	case *zettelv1.RelayEditorResponse_ProjectCreated:
		return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_ProjectCreated{ProjectCreated: p.ProjectCreated}}, true
	case *zettelv1.RelayEditorResponse_AddRepositoryRequested:
		return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_AddRepositoryRequested{AddRepositoryRequested: p.AddRepositoryRequested}}, true
	}
	return nil, false
}

// ---- the holder: this daemon holds Emacs's own stream ----

// editorStandBound bounds standing the editor on one other daemon, from the
// relay's request until that daemon holds the focus and the reach Emacs last
// reported. At worst that is five calls one after another, each bounded by
// daemonpeers.CallBound: the relay itself, a focus report being told onward
// when the restated focus asks for its turn, the restated focus, and the same
// two for the reach.
const editorStandBound = 5 * daemonpeers.CallBound

// predatesRelay says whether ERR is the answer of a daemon whose build has no
// relay endpoints. It takes no editor for as long as it runs, which is no
// failure of its: it goes on without one, as every daemon did before.
func predatesRelay(err error) bool { return connect.CodeOf(err) == connect.CodeUnimplemented }

// RelayEditors stands every Emacs that holds its own stream here on every
// other live daemon, and answers once each of them stands it or never will. A
// handover asks it once its successor serves, so the successor KNOWS the
// editor before the first workspace moves to it. A daemon that has done
// neither within editorStandBound is recorded at ERROR, and the handover goes
// on without it. Every daemon is waited for at once, under the one bound.
func (s *server) RelayEditors() {
	relays := s.standEditors()
	if len(relays) == 0 {
		return
	}
	bound, cancel := clock.System{}.WithTimeout(s.life, editorStandBound)
	defer cancel()
	for _, relay := range relays {
		// ONE THAT SETTLED IS NEVER JUDGED BY THE BOUND, which another daemon's
		// relay may have run out: with both ready, a select picks either.
		select {
		case <-relay.settled:
			continue
		default:
		}
		select {
		case <-relay.settled:
		case <-bound.Done():
			if s.life.Err() != nil {
				s.log.Info(opEditorRelay, "this daemon's streams ended before another daemon stood the editor", dlog.Context{"target": relay.target})
				return
			}
			s.log.Error(opEditorRelay, "another daemon has not stood the editor within the bound; the handover goes on, and that daemon has no editor until it does",
				dlog.Context{"target": relay.target, "bound": editorStandBound.String()})
		}
	}
}

// standEditors opens a relay to every other live daemon for every Emacs that
// holds its own stream here and is not being stood there yet, waiting for
// none, and answers every relay now open. Each Emacs stream asks it as it
// attaches, and a daemon found to have lost its editor is stood it again
// (peerLacksEditor).
func (s *server) standEditors() []*editorRelay {
	addresses := s.deps.Peers.Addresses()
	s.mu.Lock()
	defer s.mu.Unlock()
	var open []*editorRelay
	for w := range s.daemonWatchers {
		if !directEditor(w) {
			continue
		}
		for _, address := range addresses {
			if relay := w.relaying[address]; relay != nil {
				open = append(open, relay)
				continue
			}
			if w.relaying == nil {
				w.relaying = map[string]*editorRelay{}
			}
			relay := &editorRelay{target: address, settled: make(chan struct{})}
			w.relaying[address] = relay
			open = append(open, relay)
			// COUNTED UNDER THE LOCK the stream's standing is judged under, so
			// a stream that was superseded or removed counts no new relay.
			w.relays.Add(1)
			inflight.Standing(func() {
				defer w.relays.Done()
				s.runEditorRelay(w, relay)
			})
		}
	}
	return open
}

// peerLacksEditor stands the editor again on the daemon at ADDRESS, which just
// said it has none. Its relay broke, which was recorded then, or is still
// opening, when this opens no second one.
func (s *server) peerLacksEditor(op, address string) {
	s.log.Info(op, "another daemon has no editor to take what Emacs reported; the editor is stood there unless it already is being", dlog.Context{"target": address})
	s.standEditors()
}

// runEditorRelay stands W's Emacs on RELAY's daemon until either side ends it,
// and writes what that daemon has for Emacs onto W.
func (s *server) runEditorRelay(w *daemonWatcher, relay *editorRelay) {
	address := relay.target
	defer func() {
		s.mu.Lock()
		delete(w.relaying, address)
		s.mu.Unlock()
		relay.settle()
	}()
	fields := dlog.Context{"stream": w.id, "target": address}
	focused := s.deps.Banners.Focus().Focused()
	req := connect.NewRequest(&zettelv1.RelayEditorRequest{
		Editor: &zettelv1.EditorInstance{Value: w.editor}, Focus: editorFocus(focused), Process: w.process,
		Holder: &zettelv1.EditorHolder{Instance: w.holder.instance, Elders: w.holder.elders, Stream: w.seq},
	})
	req.Header().Set(ForwardedHeader, "1")
	sink := &editorRelaySink{s: s, w: w, relay: relay, focused: focused, fields: fields}
	err := pipeStream[zettelv1.RelayEditorRequest, zettelv1.RelayEditorResponse](
		w.ctx, s, "RelayEditor", address, zettelv1connect.ZettelRelayEditorProcedure, req, sink, func() {})
	switch {
	case w.ctx.Err() != nil:
		s.log.Info(opEditorRelay, "the editor's stream ended here, and its relay with it", fields)
	case errors.Is(err, errTargetGone):
		s.log.Info(opEditorRelay, "the daemon the editor was to stand on no longer runs", fields)
	case predatesRelay(err):
		s.log.Info(opEditorRelay, "a daemon of an older build has no relay to stand the editor by; it goes on without one", fields)
	case sink.ended:
		s.log.Info(opEditorRelay, "the daemon the editor stood on ended the relay as planned", fields)
	default:
		cause := "the relay closed with no planned ending"
		if err != nil {
			cause = err.Error()
		}
		s.log.Error(opEditorRelay, "the relay to another daemon broke; the editor stands there no more, and what that daemon has for it reaches nothing",
			dlog.Merge(fields, dlog.Context{"cause": cause}))
	}
}

// editorRelaySink writes one relay's frames onto the Emacs stream it serves.
type editorRelaySink struct {
	s     *server
	w     *daemonWatcher
	relay *editorRelay
	// focused is the focus the relay's request stated.
	focused bool
	fields  dlog.Context
	// ended is set by the relay's planned ending.
	ended bool
}

// Send takes one frame. The stream's queue outlives every relay writing to it
// (removeDaemonWatcher, endMoved), so a push put there is written or, with
// Emacs gone, given up with the stream.
func (r *editorRelaySink) Send(frame *zettelv1.RelayEditorResponse) error {
	switch frame.GetPush().(type) {
	case *zettelv1.RelayEditorResponse_Attached:
		r.s.log.Info(opEditorRelay, "the editor stands on another live daemon", r.fields)
		r.s.restateFocus(r.w.ctx, r.relay.target, r.focused)
		r.s.restateReach(r.w.ctx, r.relay.target)
		r.relay.settle()
		return nil
	case *zettelv1.RelayEditorResponse_Ending:
		r.ended = true
		return nil
	}
	push, ok := carriedPush(frame)
	if !ok {
		r.s.log.Error(opEditorRelay, "another daemon pushed an arm this build does not carry; it did not reach the editor", r.fields)
		return nil
	}
	r.s.queuePush(r.w, push)
	return nil
}

// ---- the promotion ----

// successorAcceptingPush tells Emacs the successor accepts on the shared
// address now.
func successorAcceptingPush() *zettelv1.WatchDaemonResponse {
	return &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_SuccessorAccepting{
		SuccessorAccepting: &zettelv1.DaemonSuccessorAccepting{},
	}}
}

// MoveEditorsToSuccessor tells every Emacs holding its own stream here, and
// each that connects later, that the successor accepts on the shared address
// now. Emacs dials it keeping this stream, which ends once the successor
// stands the editor here in its place.
func (s *server) MoveEditorsToSuccessor() {
	const op = "daemon.server.editors_handed_off"
	// ONE STEP, so an Emacs attaching meanwhile is told once: here, or as it
	// attaches (standEditorWatcher).
	s.mu.Lock()
	s.editorsHandedOff = true
	told := s.pushToEditorsLocked(successorAcceptingPush(), directEditor, nil)
	s.mu.Unlock()
	s.log.Info(op, "told every Emacs here that the successor accepts on the shared address", dlog.Context{"editors": told})
}

// ---- focus ----

// editorFocus states FOCUSED as the contract does.
func editorFocus(focused bool) *zettelv1.EditorFocus {
	if focused {
		return &zettelv1.EditorFocus{Focus: &zettelv1.EditorFocus_Focused{Focused: &zettelv1.EditorFocusFocused{}}}
	}
	return &zettelv1.EditorFocus{Focus: &zettelv1.EditorFocus_Unfocused{Unfocused: &zettelv1.EditorFocusUnfocused{}}}
}

// restateFocus tells the daemon at ADDRESS the focus Emacs holds now, when it
// moved since the relay's request stated FOCUSED: a report that arrived in
// between found no editor there to belong to. The gain it may be there is
// owed no claim, since the report that moved the focus made it.
func (s *server) restateFocus(ctx context.Context, address string, focused bool) {
	s.focusMu.Lock()
	defer s.focusMu.Unlock()
	if now := s.deps.Banners.Focus().Focused(); now != focused {
		s.relayFocus(ctx, address, now)
	}
}

// relayFocus tells the daemon at ADDRESS that Emacs's focus is FOCUSED, and
// answers what it held for a gain. A daemon with no editor is told by the
// relay that stands one there; a failure (tellPeer) answers nothing.
func (s *server) relayFocus(caller context.Context, address string, focused bool) desktopnotify.Claim {
	resp, told := tellPeer[zettelv1.RelayEditorFocusRequest, zettelv1.RelayEditorFocusResponse](
		caller, s, opEditorFocus, address, zettelv1connect.ZettelRelayEditorFocusProcedure,
		&zettelv1.RelayEditorFocusRequest{Focus: editorFocus(focused)}, dlog.Context{"focused": focused})
	if !told {
		return desktopnotify.Claim{}
	}
	if resp.GetSuccess() == nil {
		s.peerLacksEditor(opEditorFocus, address)
		return desktopnotify.Claim{}
	}
	return relayedClaim(resp.GetSuccess())
}

// tellPeer tells the daemon at ADDRESS what Emacs reported, MSG, with one
// unary answered from memory there (daemonpeers.CallBound), and answers its
// response, or false when that daemon did not take it. A daemon that no longer
// runs, or whose build has no such call, has nothing to be told, and a caller
// that left ends the telling; any other failure is recorded at ERROR under OP: that daemon keeps what it had.
func tellPeer[Req, Resp any](caller context.Context, s *server, op, address, procedure string, msg *Req, fields dlog.Context) (*Resp, bool) {
	ctx, cancel := clock.System{}.WithTimeout(caller, daemonpeers.CallBound)
	defer cancel()
	fields = dlog.Merge(fields, dlog.Context{"target": address, "bound": daemonpeers.CallBound.String()})
	req := connect.NewRequest(msg)
	req.Header().Set(ForwardedHeader, "1")
	resp, err := connect.NewClient[Req, Resp](s.deps.Forward, "http://"+address+procedure).CallUnary(ctx, req)
	switch {
	case promptroute.TargetGone(err):
		s.log.Info(op, "a daemon to tell what Emacs reported no longer runs", fields)
		return nil, false
	case predatesRelay(err):
		s.log.Info(op, "a daemon of an older build has no call to be told what Emacs reported by", fields)
		return nil, false
	case caller.Err() != nil:
		s.log.Info(op, "the report's own stream or caller ended before another daemon took it", fields)
		return nil, false
	case err != nil:
		s.log.Error(op, "another daemon was not told what Emacs reported; it goes on with what it had", dlog.WithCause(fields, err))
		return nil, false
	}
	return resp.Msg, true
}

// tellPeers runs TELL for every other live daemon, all at once, and answers
// what each answered.
func tellPeers[T any](s *server, tell func(address string) T) []T {
	addresses := s.deps.Peers.Addresses()
	answers := make([]T, len(addresses))
	var told sync.WaitGroup
	for i, address := range addresses {
		told.Add(1)
		inflight.Go(func() {
			defer told.Done()
			answers[i] = tell(address)
		})
	}
	told.Wait()
	return answers
}

// relayedClaim reads what another daemon held.
func relayedClaim(success *zettelv1.RelayEditorFocusSuccess) desktopnotify.Claim {
	claim := desktopnotify.Claim{}
	if success.LastChoiceAtMs != nil {
		claim.LastChoice = time.UnixMilli(success.GetLastChoiceAtMs())
	}
	if banner := success.GetBanner(); banner != nil {
		claim.Held, claim.MadeAt = true, time.UnixMilli(banner.GetMadeAtMs())
		claim.Target = desktopnotify.Target{ID: ids.WorkspaceID(banner.GetWorkspace().GetId()), Dir: banner.GetWorkspace().GetDir()}
	}
	return claim
}

// claimAcross tells every other live daemon that Emacs's focus is FOCUSED, all
// at once, and answers what each held for the gain it was there.
func (s *server) claimAcross(ctx context.Context, focused bool) []desktopnotify.Claim {
	return tellPeers(s, func(address string) desktopnotify.Claim { return s.relayFocus(ctx, address, focused) })
}

// newestClaim is the one claim of every daemon's: the newest banner any of
// them held, unless the user chose a workspace on some daemon after it was
// made, when it steers nothing. Two daemons' clocks are one machine's, read
// here to the millisecond the contract carries.
func newestClaim(claims []desktopnotify.Claim) desktopnotify.Claim {
	var newest desktopnotify.Claim
	var lastChoice time.Time
	for _, c := range claims {
		if c.LastChoice.After(lastChoice) {
			lastChoice = c.LastChoice
		}
		if c.Held && (!newest.Held || c.MadeAt.After(newest.MadeAt)) {
			newest = c
		}
	}
	if newest.Held && newest.MadeAt.UnixMilli() < lastChoice.UnixMilli() {
		newest = desktopnotify.Claim{}
	}
	newest.LastChoice = lastChoice
	return newest
}

// RelayEditorFocus moves the focus of the editor another daemon stands here,
// and lets go of every banner held here when that is a gain, answering the
// newest (endpoint_relay_editor_focus.proto).
func (s *server) RelayEditorFocus(
	_ context.Context,
	req *connect.Request[zettelv1.RelayEditorFocusRequest],
) (*connect.Response[zettelv1.RelayEditorFocusResponse], error) {
	if req.Msg.GetFocus().GetFocus() == nil {
		return nil, invalid("focus", "whether Emacs is focused is required")
	}
	gained, stands := s.reportFocus(isFocused(req.Msg.GetFocus()))
	if !stands {
		return connect.NewResponse(&zettelv1.RelayEditorFocusResponse{Result: &zettelv1.RelayEditorFocusResponse_Error{
			Error: &zettelv1.RelayEditorFocusError{Cause: &zettelv1.RelayEditorFocusError_NoEditor{NoEditor: &zettelv1.RelayEditorFocusNoEditor{}}},
		}}), nil
	}
	success := &zettelv1.RelayEditorFocusSuccess{}
	if gained {
		claim := s.deps.Banners.Claim()
		if !claim.LastChoice.IsZero() {
			success.LastChoiceAtMs = proto.Int64(claim.LastChoice.UnixMilli())
		}
		if claim.Held {
			success.Banner = &zettelv1.RelayEditorFocusBanner{Workspace: claimRef(claim), MadeAtMs: claim.MadeAt.UnixMilli()}
		}
	}
	return connect.NewResponse(&zettelv1.RelayEditorFocusResponse{Result: &zettelv1.RelayEditorFocusResponse_Success{Success: success}}), nil
}

// claimRef is the claimed banner's workspace as the contract names it.
func claimRef(claim desktopnotify.Claim) *workspacev1.WorkspaceRef {
	return wsm.FamilyRef{ID: claim.Target.ID, Dir: claim.Target.Dir}.Ref()
}

// validateRelayEditorRequest is RelayEditorRequest's base function.
func validateRelayEditorRequest(req *zettelv1.RelayEditorRequest) *connect.Error {
	switch {
	case req.GetEditor().GetValue() == "":
		return invalid("editor", "the relayed Emacs's identity is required")
	case req.GetFocus().GetFocus() == nil:
		return invalid("focus", "whether the relayed Emacs is focused is required")
	case req.Process != nil && req.GetProcess().GetPid() <= 0:
		return invalid("process.pid", "a stated Emacs process must name a positive pid")
	case req.GetHolder().GetInstance() == "":
		return invalid("holder.instance", "the daemon holding the Emacs's own stream is required")
	case req.GetHolder().GetStream() == 0:
		return invalid("holder.stream", "which of the holder's streams the relay serves is required")
	}
	return nil
}
