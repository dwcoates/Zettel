package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/daemonpeers"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/workspaceapi"
	"zettel/logging/logsite"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/protohelpers/carry"
	"zettel/shared/dlog"
	"zettel/shared/ids"
	"zettel/shared/standdown"
)

// ForwardedHeader marks a call one daemon forwarded to the daemon serving its
// workspace. A daemon never forwards a call that carries it again.
const ForwardedHeader = daemonpeers.ForwardedHeader

// RelayedPageHeader names the page a relayed subscription pushes to
// (relayWatch): the daemon holding the page's stream sets it on the dedicated
// stream it opens at the daemon serving the workspace, which holds the page
// as connected to that workspace for as long as the stream stands.
const RelayedPageHeader = "Zettel-Relayed-Page"

// AcceptedHeader is set on the response headers of a standing stream the
// daemon ACCEPTED (acceptWriter.accept). A refused stream answers headers
// too, with its refusal in the trailer, so a daemon relaying another's
// stream reads the acceptance here rather than from the headers' arrival.
const AcceptedHeader = "Zettel-Accepted"

// FORWARDING REPLACES THE REDIRECT (docs/investigations/
// 2026-11-18-stable-sockets-design.md, D3). Every client reaches the one
// shared address, which only the daemon holding the boot claim accepts on; a
// call for a workspace another live daemon serves is re-issued there, on its
// private address, and its answer relayed. The target is the daemon the
// workspace's serving row names: the one that took a workspace this daemon
// handed on, which may be newer than its successor, or the incumbent that still
// serves one this daemon has not adopted. While the row stands released, a
// workspace handed on is its successor's (servingTarget).

// errTargetGone is what a forward or a relay answers when the daemon it
// dialed no longer accepts connections (promptroute.TargetGone). The caller then answers
// the call here, exactly as it does for a daemon that no longer runs.
var errTargetGone = errors.New("server: the daemon the call was sent to no longer accepts connections")

// forwardTarget answers the private address of the daemon that serves the
// call's workspace, when that is not this one. A call already forwarded is
// served here whatever its standing: forwarding it again could only loop.
func (s *server) forwardTarget(ctx context.Context, rpc string, header http.Header, msg proto.Message) (string, bool, error) {
	if header.Get(ForwardedHeader) != "" {
		return "", false, nil
	}
	// A PAGE'S STREAM IS HELD BY THE DAEMON THAT ACCEPTED IT, before any
	// routing rule: see opensPage.
	if opensPage(msg) {
		return "", false, nil
	}
	// A MOVE IS ANNOUNCED TO THE DAEMON IT IS MADE TO, whose serving row still
	// names the announcer: see announcesMove.
	if announcesMove(msg) {
		return "", false, nil
	}
	// THE SIDEBAR IS ARRANGED ON THE DAEMON THAT DRAWS IT: see arrangesSidebar.
	if arrangesSidebar(msg) {
		return "", false, nil
	}
	// A CALL THAT NAMES A DAEMON GOES TO THAT DAEMON, before any workspace
	// rule: a page call belongs to the daemon holding the page's stream, and
	// a feed tail to the daemon holding its pin, whichever daemon serves the
	// workspace the call's arm happens to name.
	if instance, named := requestInstance(msg); named {
		return s.instanceTarget(rpc, instance)
	}
	// A MERGE NAMED BY ITS NAME IS ROUTED BY THE WORKSPACE IT RESOLVES TO,
	// exactly as the same call naming that workspace by ref is.
	if name, named := requestMergeName(msg); named {
		return s.namedMergeTarget(ctx, rpc, name)
	}
	id := servedWorkspaceID(msg)
	if id == "" {
		if target, ok := adoptTarget(rpc, s.deps.SuccessorAddress()); ok {
			return target, true, nil
		}
		return "", false, nil
	}
	return s.servingTarget(ctx, rpc, ids.WorkspaceID(id))
}

// opensPage reports whether MSG opens a page's one standing stream, which is
// served by the daemon that accepted it, whichever daemon serves the
// workspace its document names.
//
// THE DOCUMENT'S WORKSPACE SAYS WHOSE VIEW IT IS, NOT WHO HOLDS THE PAGE. The
// page's subscriptions are relayed from the daemon serving each workspace
// (relay.go), so a page attached anywhere draws a workspace served anywhere.
// Routed by that workspace, a page reopening at the successor was sent back
// to the outgoing daemon still serving its busy workspace, which ends every
// page stream it is handed once the successor accepts (EndPageStreams): the
// page reopened at once, some 160,000 times in 12 minutes (2026-12-23).
func opensPage(msg proto.Message) bool {
	_, opens := msg.(*zettelv1.WatchPageRequest)
	return opens
}

// announcesMove reports whether MSG is an older daemon's announcement that it
// is moving a workspace HERE. Routed by the workspace it names, it went back
// to the daemon that sent it, which still serves the workspace and refused its
// own announcement as not_newest: a first announcement had armed the
// rendezvous and timed out, so every later one was forwarded, and the
// workspace could never move (perf-switching, 2026-12-24T03:33).
func announcesMove(msg proto.Message) bool {
	_, announces := msg.(*zettelv1.AcceptHandedWorkspaceRequest)
	return announces
}

// arrangesSidebar reports whether MSG changes the order the sidebar and the
// tab bar draw. The order is the registry's, which every daemon shares, and is
// drawn from the roster of the daemon the caller is attached to. One call
// orders workspaces several daemons serve, so none of them serves it whole,
// and sent to one of them it changed that daemon's roster and not the drawn one.
func arrangesSidebar(msg proto.Message) bool {
	switch msg.(type) {
	case *zettelv1.ArrangeSidebarRequest, *zettelv1.SwapWorkspacesRequest, *zettelv1.MoveWorkspaceRequest:
		return true
	}
	return false
}

// servedWorkspaceID answers the workspace whose serving daemon MSG needs, ""
// when it needs none: the thread of a chat call, the workspace a feed belongs
// to (a child's feed is drawn in its parent's page, which another daemon may
// serve), and otherwise the workspace the request acts on (requestWorkspaceID).
//
// A CALL MAY NAME A WORKSPACE THIS DOES NOT ANSWER only to read its record,
// which any daemon does (resolveRegistered): one resolved by its standing
// (resolveRef) would be refused here for as long as another daemon serves it.
// TestEveryWorkspaceACallNamesHasARule holds every request to that.
func servedWorkspaceID(msg proto.Message) string {
	switch m := msg.(type) {
	case interface {
		GetThread() *workspacev1.WorkspaceRef
	}:
		return m.GetThread().GetId()
	case *zettelv1.OpenFeedRequest:
		return feedOwnerID(m.GetWorkspace(), m.Feed)
	case *zettelv1.GetFeedPageRequest:
		return feedOwnerID(m.GetWorkspace(), m.Feed)
	}
	return requestWorkspaceID(msg)
}

// requestInstance answers the daemon instance a call names, and whether the
// call is one that names a daemon at all: a page call names the daemon that
// issued its attachment, a feed tail the daemon that minted its token. An
// empty instance on such a call is malformed, which its handler refuses.
func requestInstance(msg proto.Message) (string, bool) {
	switch m := msg.(type) {
	case *zettelv1.SubscribePageRequest:
		return m.GetAttachment().GetInstance(), true
	case *zettelv1.UnsubscribePageRequest:
		return m.GetAttachment().GetInstance(), true
	case *zettelv1.WatchFeedRequest:
		return m.GetWatch().GetInstance(), true
	}
	return "", false
}

// requestMergeName answers the name a call names its merge by, and whether it
// names one so: a requeue or a discard, which may name its workspace instead.
func requestMergeName(msg proto.Message) (string, bool) {
	switch m := msg.(type) {
	case *zettelv1.RequeueMergeRequest:
		_, named := m.GetMerge().(*zettelv1.RequeueMergeRequest_Name)
		return m.GetName(), named
	case *zettelv1.DiscardMergeRequest:
		_, named := m.GetMerge().(*zettelv1.DiscardMergeRequest_Name)
		return m.GetName(), named
	}
	return "", false
}

// namedMergeTarget answers the private address of the daemon that serves the
// workspace of the merge off its queue NAME names, when that is not this one.
// A name refused has no workspace to be served anywhere, so the call is
// answered here, by its handler's own refusal.
func (s *server) namedMergeTarget(ctx context.Context, rpc, name string) (string, bool, error) {
	ws, err := s.deps.Merge.OffQueueMergeNamed(ctx, name)
	if _, refused := mergeapi.Refused(err); refused {
		return "", false, nil
	}
	if err != nil {
		ctxend.Log(err, s.log, dlog.LevelInfo, "daemon.server.forward",
			logsite.Msg("the caller left while the merge its call names was resolved"),
			logsite.Msg("could not resolve the merge a call names to forward it"),
			dlog.Context{"rpc": rpc, "name": name, "cause": err.Error()})
		return "", false, err
	}
	return s.servingTarget(ctx, rpc, ws)
}

// instanceTarget answers the private address of daemon INSTANCE when it is
// another live daemon. This daemon's own instance, and one that no longer
// runs, are served here: the handler answers what a call for a daemon that is
// gone is owed (a page call `page_gone`, a feed tail `unknown_token`).
func (s *server) instanceTarget(rpc, instance string) (string, bool, error) {
	if instance == "" || instance == string(s.deps.Instance) {
		return "", false, nil
	}
	address, alive, err := s.deps.InstanceAddress(ids.InstanceID(instance))
	if err != nil {
		s.log.Error("daemon.server.forward", "could not resolve the daemon a call names to forward it", dlog.Context{"rpc": rpc, "instance": instance, "cause": err.Error()})
		return "", false, err
	}
	if !alive {
		s.log.Info("daemon.server.forward", "the daemon a call names no longer runs; the call is answered here", dlog.Context{"rpc": rpc, "instance": instance})
		return "", false, nil
	}
	return address, true, nil
}

// servingTarget answers the private address of the daemon that serves WS,
// when that is not this one.
//
// A WORKSPACE HANDED ON IS WHERE ITS SERVING ROW SAYS. It may have gone past
// this daemon's successor, straight to the newest daemon or on from the
// successor, and the successor answers a call sent to it there only with a
// refusal. The successor is named while the row names no other live daemon, as
// it does from this daemon's transfer until the adoption claims it.
//
// AN ADOPT CALL GOES WHERE ITS WORKSPACE'S RENDEZVOUS IS. For a workspace this
// daemon serves, that is its successor while a handover has one (adoptTarget).
// For one it has handed on, the serving row decides it like any other call. A
// client makes the call on the shared address, which a newer daemon accepts on
// by the time a workspace goes past the successor, yet it can still arrive
// here: a connection dialed before this daemon stopped accepting, and written
// on only later, stays this daemon's until it exits (handback.go).
//
// For a workspace this daemon has NOT adopted but whose
// rendezvous it has armed as the joining daemon (rollout RendezvousArmed), it
// is this daemon, whatever the serving row says: the rendezvous decides who
// may join and awaits the incumbent's release itself. On 2026-11-23 such a
// call was forwarded by the serving row to the incumbent, already past its
// transfer, and answered transferring_away in place of the rendezvous's own
// participant check. For any other workspace this daemon has NOT adopted it
// is decided by the serving row like any other call: an older daemon that
// still holds the workspace takes it, never this daemon's own successor,
// which serves nothing of a workspace two generations back.
//
// A CALL THE DAEMON MAKES ON ITS OWN BEHALF IS PLACED BY promptroute.Route
// INSTEAD, by the same rule for a workspace handed on: the serving row, then
// the successor. The rest differs on purpose. This is a client's call, asked
// where it goes once, so an adoption under way here is never waited out: the
// call is served here, and its handler refuses it as not yet adopted, or it is
// the adopt call that very adoption waits for. With no successor to name it is
// served here too, for the handler to refuse, where Route answers an error.
func (s *server) servingTarget(ctx context.Context, rpc string, ws ids.WorkspaceID) (string, bool, error) {
	id := string(ws)
	standing, err := s.deps.Ownership.Standing(ctx, ws)
	if err != nil {
		ctxend.Log(err, s.log, dlog.LevelInfo, "daemon.server.forward",
			logsite.Msg("the call's serving standing was not resolved; the call's context ended"),
			logsite.Msg("could not resolve the call's serving standing to forward it"),
			dlog.Context{"rpc": rpc, "workspace_id": id, "cause": err.Error()})
		return "", false, err
	}
	switch standing {
	case workspaceapi.StandingOwned:
		if target, ok := adoptTarget(rpc, s.deps.SuccessorAddress()); ok {
			return target, true, nil
		}
	case workspaceapi.StandingTransferringAway:
		if target, ok, err := s.rowTarget(ctx, rpc, ws); err != nil || ok {
			return target, ok, err
		}
		if target := s.deps.SuccessorAddress(); target != "" {
			return target, true, nil
		}
	case workspaceapi.StandingNotYetAdopted:
		// AN ARMED RENDEZVOUS IS JOINED HERE, before the serving row is read:
		// the incumbent releases that row only at freeness, after it has
		// told the participants of the transfer.
		if adoptRPCs[rpc] && s.deps.Rollout.RendezvousArmed(ws) {
			return "", false, nil
		}
		// THE SERVING ROW NAMES WHO SERVES IT. An older daemon still holding
		// it gets the call; a row released for the adoption under way here
		// means this daemon is the one adopting it, so the call -- an adopt
		// call above all, which IS the adoption -- is served here.
		return s.rowTarget(ctx, rpc, ws)
	}
	return "", false, nil
}

// rowTarget answers the private address of the other live daemon WS's serving
// row names, ok false when it names none. A read that fails is answered, and
// recorded here once. Once the surface has closed the row is not read, since
// the state client may be closed beneath it, and none is named (readRegistry).
func (s *server) rowTarget(ctx context.Context, rpc string, ws ids.WorkspaceID) (target string, ok bool, err error) {
	_, err = s.readRegistry(func() error {
		var readErr error
		target, ok, readErr = s.deps.ServingElsewhere(ctx, ws)
		return readErr
	})
	if err != nil {
		ctxend.Log(err, s.log, dlog.LevelInfo, "daemon.server.forward",
			logsite.Msg("the workspace's serving row was not read to forward the call; the call's context ended"),
			logsite.Msg("could not read the workspace's serving row to forward the call"),
			dlog.Context{"rpc": rpc, "workspace_id": string(ws), "cause": err.Error()})
		return "", false, err
	}
	return target, ok, nil
}

// adoptRPCs are the calls that ARE an adoption: a client joining the
// rendezvous a handover arms on its successor.
var adoptRPCs = map[string]bool{"AdoptWebWorkspace": true, "AdoptHostWorkspace": true}

// adoptTarget answers SUCCESSOR for an adopt call while a handover has one.
// THE RENDEZVOUS LIVES ON THE SUCCESSOR: a client that reloads onto the
// shared address mid-handover reaches the incumbent, which still accepts on
// it, before the workspace stands transferred there, and only the successor
// can adopt it. Any other call, and an adopt call with no handover in flight,
// is decided by its workspace's standing.
func adoptTarget(rpc, successor string) (string, bool) {
	if adoptRPCs[rpc] && successor != "" {
		return successor, true
	}
	return "", false
}

// forwardRequest copies REQ for TARGET: its message and headers, marked as
// forwarded.
func forwardRequest[Req any](req *connect.Request[Req]) *connect.Request[Req] {
	out := connect.NewRequest(req.Msg)
	for name, values := range req.Header() {
		for _, v := range values {
			out.Header().Add(name, v)
		}
	}
	out.Header().Set(ForwardedHeader, "1")
	return out
}

// forwardUnary re-issues the unary call REQ of the rpc at PROCEDURE to the
// daemon at TARGET and answers its response.
func forwardUnary[Req, Resp any](ctx context.Context, s *server, rpc, target, procedure string, req *connect.Request[Req]) (*connect.Response[Resp], error) {
	resp, err := carry.NewClient[Req, Resp](s.deps.Forward, "http://"+target+procedure).CallUnary(ctx, forwardRequest(req))
	if errors.Is(err, carry.ErrWrongMessage) {
		return nil, s.miscarried(rpc, target, err)
	}
	if promptroute.TargetGone(err) {
		s.log.Info("daemon.server.forward", "the daemon a call was forwarded to no longer accepts connections; the call is answered here", dlog.Context{"rpc": rpc, "target": target, "cause": err.Error()})
		return nil, errTargetGone
	}
	if err != nil {
		s.log.Info("daemon.server.forward", "the daemon a call was forwarded to answered it with an error", dlog.Context{"rpc": rpc, "target": target, "cause": err.Error()})
		return nil, relayedError(err)
	}
	return resp, nil
}

// repeatableRPCs are the unary calls that wait on a workspace's work, for as
// long as a turn takes, and whose caller repeats one answered
// `transferring_away`: the repeat, under the same idempotency key, takes up the
// same work (SetWorkspaceModel).
var repeatableRPCs = map[string]bool{"SetWorkspaceModel": true}

// forwardRepeatable is forwardUnary for a call of repeatableRPCs, HANDED BACK
// AT THE PROMOTION. Once the successor accepts on the shared address
// (EndPageStreams) the caller's next connection reaches it, so the forward ends
// there with `transferring_away` and the caller repeats the call at the
// successor. Held to its answer instead, it kept this daemon's exit waiting out
// its whole grace and was then cut with no answer at all.
func forwardRepeatable[Req, Resp any](ctx context.Context, s *server, rpc, target, procedure string, req *connect.Request[Req]) (*connect.Response[Resp], error) {
	forwardCtx, release := ctxend.WithLife(ctx, s.handedOff)
	defer release()
	resp, err := forwardUnary[Req, Resp](forwardCtx, s, rpc, target, procedure, req)
	if err == nil || s.handedOff.Err() == nil || ctx.Err() != nil || connect.CodeOf(err) != connect.CodeCanceled {
		return resp, err
	}
	handedBack := new(Resp)
	message, ok := any(handedBack).(proto.Message)
	if !ok {
		panic(fmt.Sprintf("server: the response %T of %s is not a protobuf message", handedBack, rpc))
	}
	if cerr := s.refuse(s.log, rpc, message, s.fill(refusal{
		Arm:    workspaceapi.ArmTransferringAway,
		Reason: "the successor now accepts on the shared address; the call is repeated there",
		Info:   true,
	})); cerr != nil {
		return nil, cerr
	}
	return connect.NewResponse(handedBack), nil
}

// forwardStream re-issues the server-streaming call REQ to the daemon at
// TARGET and relays every message it sends onto STREAM until it ends.
//
// A RELAYED STREAM ENDS WITH THIS DAEMON'S SERVING LIFE (Close), as every
// standing stream it serves does: the client re-opens it on the shared
// address, which the daemon that accepts next answers. Kept open, it held
// this daemon's exit until the client gave up. It ends as they do, on the
// planned ending where its response has one (plannedEnding): ended by its
// cancelled context instead, it reached Emacs as a stream lost to an error
// (tests-output-on-demand, 2026-12-24T03:47).
//
// A TEST RUN IS NO STANDING STREAM: its caller does not re-open it when it
// ends, so it is relayed by forwardRunTests, which hands it back instead.
func forwardStream[Req, Resp any](ctx context.Context, s *server, rpc, target string, req *connect.Request[Req], stream *connect.ServerStream[Resp]) error {
	if runs, ok := any(stream).(*connect.ServerStream[zettelv1.RunTestsResponse]); ok {
		return s.forwardRunTests(ctx, target, any(req).(*connect.Request[zettelv1.RunTestsRequest]), runs)
	}
	relayCtx, release := ctxend.WithLife(ctx, s.life)
	defer release()
	relay := func() error {
		err := pipeStream[Req, Resp](relayCtx, s, rpc, target, req.Spec().Procedure, forwardRequest(req), stream, func() { s.acceptStream(relayCtx, rpc) })
		if s.life.Err() != nil && ctx.Err() == nil && connect.CodeOf(err) == connect.CodeCanceled {
			return nil
		}
		return err
	}
	if ending, has := plannedEnding[Resp](); has {
		return serveThenEnd(s, rpc, stream, ending, relay)
	}
	return relay()
}

// plannedEnding answers the frame of a standing stream's response that says
// its daemon ended it as planned, and whether RESP has one: the arm holding a
// DaemonStreamEnding.
func plannedEnding[Resp any]() (*Resp, bool) {
	response := new(Resp)
	message, ok := any(response).(proto.Message)
	if !ok {
		panic(fmt.Sprintf("server: a stream's response %T is not a protobuf message", response))
	}
	reflected := message.ProtoReflect()
	fields := reflected.Descriptor().Fields()
	ending := (&zettelv1.DaemonStreamEnding{}).ProtoReflect()
	for i := range fields.Len() {
		field := fields.Get(i)
		if field.Message() != nil && !field.IsList() && field.Message().FullName() == ending.Descriptor().FullName() {
			reflected.Set(field, protoreflect.ValueOfMessage(ending))
			return response, true
		}
	}
	return nil, false
}

// pipeStream opens the server-streaming rpc at PROCEDURE on the daemon at
// TARGET with REQ and writes every message it sends into SINK, answering how
// the target's stream ended: nil for a clean end, errTargetGone for a target
// that no longer accepts connections, its error otherwise. It is
// the one place a stream is carried from another daemon, for a forwarded
// stream (forwardStream) and a relayed page subscription (relayWatch) alike.
//
// THE TARGET'S ACCEPTANCE IS STATED ONCE, BEFORE ANY MESSAGE. ACCEPTED is
// called when the target's response headers state it (AcceptedHeader), so a
// watch the target accepted with nothing to push yet is accepted here too, or
// the client would read "accepted but quiet" as "not accepted" (accept.go). A
// target that sends a message without stating acceptance has a stream that
// stands all the same, so the message is the acceptance.
func pipeStream[Req, Resp any](ctx context.Context, s *server, rpc, target, procedure string, req *connect.Request[Req], sink streamSink[Resp], accepted func()) error {
	out, err := carry.Request(req)
	if err != nil {
		return s.miscarried(rpc, target, err)
	}
	kind, err := carry.KindOf[Resp]()
	if err != nil {
		return s.miscarried(rpc, target, err)
	}
	return s.pipeCarried(ctx, rpc, target, procedure, out, kind, func(c *carry.Message) error {
		msg, err := carry.As[Resp](c)
		if err != nil {
			return s.miscarried(rpc, target, err)
		}
		return sink.Send(msg)
	}, accepted)
}

// pipeCarried is pipeStream's body, compiled once for every rpc: it receives
// each message into a new one of KIND and hands it to SEND.
func (s *server) pipeCarried(ctx context.Context, rpc, target, procedure string, req *connect.Request[carry.Message], kind protoreflect.MessageType, send func(*carry.Message) error, accepted func()) error {
	gone := func(err error) error {
		s.log.Info("daemon.server.forward", "the daemon a stream was forwarded to no longer accepts connections", dlog.Context{"rpc": rpc, "target": target, "cause": err.Error()})
		return errTargetGone
	}
	in, err := s.carrier(target, procedure, kind).CallServerStream(ctx, req)
	if promptroute.TargetGone(err) {
		return gone(err)
	}
	if standdown.CutShort(ctx, err) {
		// Ended on this side, by this daemon or the caller: no refusal of the
		// target's.
		s.log.Info("daemon.server.forward", "a forwarded stream was ended here before the daemon it was sent to answered", dlog.Context{"rpc": rpc, "target": target, "cause": err.Error()})
		return relayedError(err)
	}
	if err != nil {
		s.log.Info("daemon.server.forward", "the daemon a stream was forwarded to refused it", dlog.Context{"rpc": rpc, "target": target, "cause": err.Error()})
		return relayedError(err)
	}
	defer in.Close()
	stated := in.ResponseHeader().Get(AcceptedHeader) != ""
	if stated {
		accepted()
	}
	for in.Receive() {
		if !stated {
			stated = true
			accepted()
		}
		if err := send(in.Msg()); err != nil {
			return fmt.Errorf("relay %s from %s: %w", rpc, target, err)
		}
	}
	// A DIAL IS REFUSED AT THE FIRST RECEIVE, before the target stated
	// anything: nothing of the stream exists there or here.
	if err := in.Err(); !stated && promptroute.TargetGone(err) {
		return gone(err)
	}
	return relayedError(in.Err())
}

// relayedError is ERR, how another daemon ended a call it was sent, as this
// daemon answers it: an error off the wire is made anew with its code, its
// message, its details and the metadata a refusal is read by
// (refusalMetadata). Any other error is answered as it is.
//
// CONNECT WRITES THE METADATA ONLY OF AN ERROR MADE IN THIS PROCESS: off the
// wire, an error's metadata also holds the response's plain headers
// (Content-Type, Date), which its handlers must not send on, so they send on
// none of it. A workspace handed away while a call for it was being forwarded
// then reached the client with no successor, and the page filed a transport
// failure in place of a move.
//
// AN ADDRESS THE OTHER DAEMON NAMES IS CARRIED UNCHANGED. It names the one
// clients dial (daemonaddr.ClientAddress): the address the daemons share, or,
// where they share none, the address its successor serves clients on itself.
// Neither depends on which daemon the client had reached.
func relayedError(err error) error {
	var off *connect.Error
	if !connect.IsWireError(err) || !errors.As(err, &off) {
		return err
	}
	made := connect.NewError(off.Code(), errors.New(off.Message()))
	for _, detail := range off.Details() {
		made.AddDetail(detail)
	}
	for _, key := range refusalMetadata {
		for _, value := range off.Meta().Values(key) {
			made.Meta().Add(key, value)
		}
	}
	return made
}
