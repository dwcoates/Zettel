package server

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/workspaceapi"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// The daemon-admin verbs: the drain schedule, the merge queue, the two health
// answers and the console-less client's log record.

// UpdateShutdownSchedule is the deploy tooling's drain-and-exit control. A
// schedule is ENCODED before it is durable — the drain reason is stored as its
// encoded form and never as a guessed string — and a Cancel with nothing in
// force answers `nothing_scheduled`.
func (s *server) UpdateShutdownSchedule(
	ctx context.Context,
	req *connect.Request[zettelv1.UpdateShutdownScheduleRequest],
) (*connect.Response[zettelv1.UpdateShutdownScheduleResponse], error) {
	const rpc = "UpdateShutdownSchedule"
	if err := validateUpdateShutdownScheduleRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.UpdateShutdownScheduleResponse{}

	var err error
	switch {
	case req.Msg.GetSchedule() != nil:
		schedule := req.Msg.GetSchedule()
		encoded, encodeErr := deployapi.EncodeReason(schedule.GetReason())
		if encodeErr != nil {
			return nil, fail(s.log, rpc, encodeErr)
		}
		err = s.deps.Drain.Schedule(ctx, deploystate.DrainSchedule{
			Reason:   encoded,
			Deadline: time.UnixMilli(schedule.GetAtMs()),
			SetAt:    time.Now(),
		})
	case req.Msg.GetCancel() != nil:
		err = s.deps.Drain.Cancel(ctx)
	default:
		err = s.deps.Drain.ShutdownNow(ctx, req.Msg.GetNow().GetReason())
	}
	if err != nil {
		return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
	}
	s.log.Info("daemon.server.update_shutdown_schedule", "applied the shutdown schedule", nil)
	resp.Result = &zettelv1.UpdateShutdownScheduleResponse_Success{
		Success: &zettelv1.UpdateShutdownScheduleSuccess{},
	}
	return connect.NewResponse(resp), nil
}

// UpdateMergeQueue is the operator's control of the merge queue: pause or
// resume (daemon-wide when the repository ref is UNSET), evict one
// workspace's queued merge, or move one in its queue.
func (s *server) UpdateMergeQueue(
	ctx context.Context,
	req *connect.Request[zettelv1.UpdateMergeQueueRequest],
) (*connect.Response[zettelv1.UpdateMergeQueueResponse], error) {
	const rpc = "UpdateMergeQueue"
	if err := validateUpdateMergeQueueRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.UpdateMergeQueueResponse{}
	s.recordMergeQueueAsk(req.Msg)

	if evict := req.Msg.GetEvict(); evict != nil {
		return s.actOnQueuedMerge(ctx, rpc, evict.GetWorkspace(), resp, func(ws ids.WorkspaceID) error {
			return s.deps.Merge.Evict(ctx, ws)
		})
	}

	if ref, move, ok := mergeMoveOf(req.Msg); ok {
		return s.actOnQueuedMerge(ctx, rpc, ref, resp, func(ws ids.WorkspaceID) error {
			return s.deps.Merge.Move(ctx, ws, move)
		})
	}

	if to := req.Msg.GetMoveTo(); to != nil {
		anchorRef, side := moveToPlaceOf(to)
		// THE ANCHOR IS A PLACE IN THE QUEUE, whichever daemon serves it.
		anchor, cerr, done := s.registeredForField(ctx, rpc, "workspace", anchorRef, resp)
		if done {
			return answer(resp, cerr)
		}
		return s.actOnQueuedMerge(ctx, rpc, to.GetWorkspace(), resp, func(ws ids.WorkspaceID) error {
			_, err := s.deps.Merge.MoveTo(ctx, ws, anchor.Record.ID, side)
			return err
		})
	}

	if m := req.Msg.GetDeployCheck(); m != nil {
		_, intake := askerOf(req.Msg.GetRequester())
		if err := s.deps.Merge.DecideDeployCheck(ctx, intake, decisionOf(m)); err != nil {
			return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
		}
		return s.mergeQueueActed(resp)
	}

	if ignored := req.Msg.GetIgnoredRecords(); ignored != nil {
		_, lead := askerOf(req.Msg.GetRequester())
		var err error
		switch change := ignored.GetChange().(type) {
		case *zettelv1.UpdateMergeQueueIgnoredRecords_Add:
			err = s.deps.Merge.IgnoreRecords(ctx, lead, deploystate.IgnoredRecordKind{
				Operation:       change.Add.GetKind().GetOperation(),
				MessageContains: change.Add.GetKind().GetMessageContains(),
				Why:             change.Add.GetWhy(),
			})
		case *zettelv1.UpdateMergeQueueIgnoredRecords_Remove:
			err = s.deps.Merge.UnignoreRecords(ctx, lead, change.Remove.GetKind().GetOperation(), change.Remove.GetKind().GetMessageContains())
		default:
			panic(fmt.Sprintf("server: UpdateMergeQueue ignored_records change %T past validation", ignored.GetChange()))
		}
		if err != nil {
			return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
		}
		return s.mergeQueueActed(resp)
	}

	if give := req.Msg.GetGiveUp(); give != nil {
		return s.actOnQueuedMerge(ctx, rpc, give.GetWorkspace(), resp, func(ws ids.WorkspaceID) error {
			return s.deps.Merge.GiveUp(ctx, ws, give.GetReason())
		})
	}

	if landed := req.Msg.GetAlreadyLanded(); landed != nil {
		return s.actOnQueuedMerge(ctx, rpc, landed.GetWorkspace(), resp, func(ws ids.WorkspaceID) error {
			return s.deps.Merge.AlreadyLanded(ctx, ws, landed.GetReason())
		})
	}

	if dropped := req.Msg.GetDroppedCommit(); dropped != nil {
		return s.actOnQueuedMerge(ctx, rpc, dropped.GetWorkspace(), resp, func(ws ids.WorkspaceID) error {
			return s.deps.Merge.DroppedCommit(ctx, ws, dropped.GetCommit(), dropped.GetReason())
		})
	}

	if context := req.Msg.GetContextOptimization(); context != nil {
		change := mergeapi.ContextOptimizationChange{Compaction: context.Compaction, ModelSwitch: context.ModelSwitch}
		if err := s.deps.Merge.SetContextOptimization(ctx, *scopeOf(context.GetRepository()), change); err != nil {
			return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
		}
		return s.mergeQueueActed(resp)
	}

	if batching := req.Msg.GetBatching(); batching != nil {
		if err := s.deps.Merge.SetBatching(ctx, *scopeOf(batching.GetRepository()), batching.GetOn() != nil); err != nil {
			return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
		}
		return s.mergeQueueActed(resp)
	}

	if batch := req.Msg.GetBatch(); batch != nil {
		_, lead := askerOf(req.Msg.GetRequester())
		var err error
		switch word := batch.GetWord().(type) {
		case *zettelv1.UpdateMergeQueueBatch_Choose:
			err = s.deps.Merge.ChooseBatch(ctx, lead, word.Choose.GetMerges(), word.Choose.GetName(), word.Choose.GetWhy())
		case *zettelv1.UpdateMergeQueueBatch_Add:
			err = s.deps.Merge.AddToBatch(ctx, lead, word.Add.GetBatch(), word.Add.GetMerges(), word.Add.GetName(), word.Add.GetWhy())
		case *zettelv1.UpdateMergeQueueBatch_Drop:
			err = s.deps.Merge.DropFromBatch(ctx, lead, word.Drop.GetMerge(), word.Drop.GetWhy())
		default:
			panic(fmt.Sprintf("server: UpdateMergeQueue batch word %T past validation", batch.GetWord()))
		}
		if refused, ok := mergeapi.Refused(err); ok && refused.Arm == mergeapi.ArmBatchRefused {
			return s.batchRefused(resp, refused)
		}
		if err != nil {
			return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
		}
		return s.mergeQueueActed(resp)
	}

	if release := req.Msg.GetReleaseEscalation(); release != nil {
		if err := s.deps.Merge.ReleaseEscalation(ctx, *scopeOf(release.GetRepository())); err != nil {
			return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
		}
		return s.mergeQueueActed(resp)
	}

	if move := req.Msg.GetMove(); move != nil {
		return s.actOnQueuedMerge(ctx, rpc, move.GetWorkspace(), resp, func(ws ids.WorkspaceID) error {
			_, err := s.deps.Merge.Place(ctx, ws, movePlaceOf(move))
			return err
		})
	}

	var scope *mergeapi.RepositoryScope
	var err error
	if pause := req.Msg.GetPause(); pause != nil {
		scope = scopeOf(pause.GetRepository())
		by, asker := askerOf(req.Msg.GetRequester())
		pauser := mergeapi.Pauser{By: by, Asker: asker, ToLand: pause.GetToLand()}
		if pause.GetHard() {
			err = s.deps.Merge.HardStop(ctx, scope, pauser)
		} else {
			err = s.deps.Merge.Pause(ctx, scope, pauser)
		}
	} else {
		scope = scopeOf(req.Msg.GetResume().GetRepository())
		err = s.deps.Merge.Unpause(ctx, scope)
	}
	if err != nil {
		return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
	}
	s.log.Info("daemon.server.update_merge_queue", "applied the merge-queue action",
		dlog.Context{"scoped": scope != nil})
	return s.mergeQueueActed(resp)
}

// actOnQueuedMerge is the one body of every UpdateMergeQueue arm that acts on
// ONE workspace's queued merge: the ref resolved to
// a registered workspace, ACT run on it, a refusal answered as its typed arm,
// and success otherwise.
func (s *server) actOnQueuedMerge(
	ctx context.Context,
	rpc string,
	ref *workspacev1.WorkspaceRef,
	resp *zettelv1.UpdateMergeQueueResponse,
	act func(ids.WorkspaceID) error,
) (*connect.Response[zettelv1.UpdateMergeQueueResponse], error) {
	subject, cerr, done := s.subjectFor(ctx, rpc, ref, resp)
	if done {
		return answer(resp, cerr)
	}
	if err := act(subject.Record.ID); err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	return s.mergeQueueActed(resp)
}

// batchRefused answers REFUSED, the lead's word on a batch refused, with every
// merge it got wrong. The orchestrator recorded it.
func (s *server) batchRefused(resp *zettelv1.UpdateMergeQueueResponse, refused *mergeapi.RefusalError) (*connect.Response[zettelv1.UpdateMergeQueueResponse], error) {
	why, ok := refused.Fields[mergeapi.BatchRefusalField].(mergeapi.BatchRefusal)
	if !ok {
		return nil, fail(s.log, "UpdateMergeQueue", fmt.Errorf("a refused batch says no cause: %w", refused))
	}
	out := &zettelv1.UpdateMergeQueueBatchRefused{}
	switch {
	case why.NotAsked:
		out.Cause = &zettelv1.UpdateMergeQueueBatchRefused_NotAsked{NotAsked: &zettelv1.UpdateMergeQueueBatchRefusedNotAsked{}}
	case why.Name != "":
		out.Cause = &zettelv1.UpdateMergeQueueBatchRefused_Name{Name: &zettelv1.UpdateMergeQueueBatchRefusedName{Why: why.Name}}
	case why.Closed != "":
		out.Cause = &zettelv1.UpdateMergeQueueBatchRefused_Closed{Closed: &zettelv1.UpdateMergeQueueBatchRefusedClosed{Why: why.Closed}}
	case why.Waiting != nil:
		out.Cause = &zettelv1.UpdateMergeQueueBatchRefused_BatchWaits{BatchWaits: &zettelv1.UpdateMergeQueueBatchRefusedBatchWaits{
			Batch: why.Waiting.Batch, Merges: why.Waiting.Merges, Room: uint32(why.Waiting.Room)}}
	case len(why.TooMany) > 0:
		out.Cause = &zettelv1.UpdateMergeQueueBatchRefused_TooMany{TooMany: &zettelv1.UpdateMergeQueueBatchRefusedTooMany{Batches: why.TooMany}}
	default:
		merges := &zettelv1.UpdateMergeQueueBatchRefusedMerges{}
		for _, m := range why.Merges {
			merges.Refused = append(merges.Refused, &zettelv1.UpdateMergeQueueBatchRefusedMerge{Name: m.Name, Why: m.Why, Closest: m.Closest})
		}
		out.Cause = &zettelv1.UpdateMergeQueueBatchRefused_Merges{Merges: merges}
	}
	resp.Result = &zettelv1.UpdateMergeQueueResponse_Error{Error: &zettelv1.UpdateMergeQueueError{
		Cause: &zettelv1.UpdateMergeQueueError_BatchRefused{BatchRefused: out}}}
	return connect.NewResponse(resp), nil
}

// mergeQueueActed is the one success every UpdateMergeQueue arm answers. THE
// ORCHESTRATOR REPUBLISHED THE QUEUE BEFORE IT RETURNED (merge.rosterQueueDB),
// so the roster standing now carries the action: its revision is the one a
// page that already drew the action waits for.
func (s *server) mergeQueueActed(resp *zettelv1.UpdateMergeQueueResponse) (*connect.Response[zettelv1.UpdateMergeQueueResponse], error) {
	resp.Result = &zettelv1.UpdateMergeQueueResponse_Success{
		Success: &zettelv1.UpdateMergeQueueSuccess{RosterRevision: s.deps.Sidebar.Revision()},
	}
	return connect.NewResponse(resp), nil
}

// recordMergeQueueAsk records WHO asked for a merge-queue action, and what,
// before it is acted on: the one record that names the asker of every
// eviction, move and pause. A merge that leaves the queue is
// never unaccounted for: an eviction the store records only as "the operator"
// could not be told from a loss (2026-10-24).
func (s *server) recordMergeQueueAsk(req *zettelv1.UpdateMergeQueueRequest) {
	by, asker := askerOf(req.GetRequester())
	fields := dlog.Context{"action": mergeQueueActionName(req), "requested_by": by.String()}
	if asker != "" {
		fields["asker"] = string(asker)
	}
	if target := mergeQueueTarget(req); target != nil {
		fields["target"] = target.GetId()
	}
	s.log.Info("daemon.server.update_merge_queue", "asked to act on a merge queue", fields)
}

// mergeQueueActionName names an UpdateMergeQueue arm for the record.
func mergeQueueActionName(req *zettelv1.UpdateMergeQueueRequest) string {
	switch req.GetAction().(type) {
	case *zettelv1.UpdateMergeQueueRequest_Pause:
		return "pause"
	case *zettelv1.UpdateMergeQueueRequest_Resume:
		return "resume"
	case *zettelv1.UpdateMergeQueueRequest_Evict:
		return "evict"
	case *zettelv1.UpdateMergeQueueRequest_MoveUp:
		return "move_up"
	case *zettelv1.UpdateMergeQueueRequest_MoveDown:
		return "move_down"
	case *zettelv1.UpdateMergeQueueRequest_MoveTo:
		return "move_to"
	case *zettelv1.UpdateMergeQueueRequest_Move:
		return "move"
	case *zettelv1.UpdateMergeQueueRequest_DeployCheck:
		return "deploy check"
	case *zettelv1.UpdateMergeQueueRequest_ReleaseEscalation:
		return "release_escalation"
	case *zettelv1.UpdateMergeQueueRequest_GiveUp:
		return "give_up"
	case *zettelv1.UpdateMergeQueueRequest_AlreadyLanded:
		return "already_landed"
	case *zettelv1.UpdateMergeQueueRequest_DroppedCommit:
		return "dropped_commit"
	case *zettelv1.UpdateMergeQueueRequest_IgnoredRecords:
		return "ignored_records"
	case *zettelv1.UpdateMergeQueueRequest_ContextOptimization:
		return "context_optimization"
	case *zettelv1.UpdateMergeQueueRequest_Batching:
		return "batching"
	case *zettelv1.UpdateMergeQueueRequest_Batch:
		return "batch"
	}
	panic(fmt.Sprintf("server: UpdateMergeQueue arm %T past validation has no name", req.GetAction()))
}

// mergeQueueTarget is the workspace whose merge an arm acts on, nil for a
// queue-wide arm.
func mergeQueueTarget(req *zettelv1.UpdateMergeQueueRequest) *workspacev1.WorkspaceRef {
	if evict := req.GetEvict(); evict != nil {
		return evict.GetWorkspace()
	}
	if give := req.GetGiveUp(); give != nil {
		return give.GetWorkspace()
	}
	if landed := req.GetAlreadyLanded(); landed != nil {
		return landed.GetWorkspace()
	}
	if dropped := req.GetDroppedCommit(); dropped != nil {
		return dropped.GetWorkspace()
	}
	if ref, _, ok := mergeMoveOf(req); ok {
		return ref
	}
	if to := req.GetMoveTo(); to != nil {
		return to.GetWorkspace()
	}
	if move := req.GetMove(); move != nil {
		return move.GetWorkspace()
	}
	return nil
}

// movePlaceOf reads a move arm's place as the orchestrator's. Validation
// refused an unset place before this.
func movePlaceOf(move *zettelv1.UpdateMergeQueueMove) mergeapi.MovePlace {
	switch place := move.GetPlace().(type) {
	case *zettelv1.UpdateMergeQueueMove_Front:
		return mergeapi.MovePlace{Kind: mergestate.MergePlaceFront}
	case *zettelv1.UpdateMergeQueueMove_Back:
		return mergeapi.MovePlace{Kind: mergestate.MergePlaceBack}
	case *zettelv1.UpdateMergeQueueMove_Behind:
		return mergeapi.MovePlace{Kind: mergestate.MergePlaceBehind, Behind: place.Behind.GetMerge()}
	case *zettelv1.UpdateMergeQueueMove_Index:
		return mergeapi.MovePlace{Kind: mergestate.MergePlaceIndex, Index: int(place.Index.GetIndex())}
	}
	panic(fmt.Sprintf("server: UpdateMergeQueueMove place %T past validation has no place", move.GetPlace()))
}

// moveToPlaceOf reads a move_to arm's place as the anchor it names and the
// side of it the merge goes to. Validation refused an unset place before this.
func moveToPlaceOf(to *zettelv1.UpdateMergeQueueMoveTo) (*workspacev1.WorkspaceRef, mergestate.MergeSide) {
	switch place := to.GetPlace().(type) {
	case *zettelv1.UpdateMergeQueueMoveTo_AheadOf:
		return place.AheadOf, mergestate.MergeSideAheadOf
	case *zettelv1.UpdateMergeQueueMoveTo_Behind:
		return place.Behind, mergestate.MergeSideBehind
	}
	panic(fmt.Sprintf("server: UpdateMergeQueueMoveTo place %T past validation has no side", to.GetPlace()))
}

// mergeMoveOf reads a move_up or move_down arm as the workspace it names and
// the move it asks for; ok is false for every other arm.
func mergeMoveOf(req *zettelv1.UpdateMergeQueueRequest) (*workspacev1.WorkspaceRef, mergestate.MergeMove, bool) {
	switch action := req.GetAction().(type) {
	case *zettelv1.UpdateMergeQueueRequest_MoveUp:
		return action.MoveUp.GetWorkspace(), mergestate.MergeMoveUp, true
	case *zettelv1.UpdateMergeQueueRequest_MoveDown:
		return action.MoveDown.GetWorkspace(), mergestate.MergeMoveDown, true
	}
	return nil, 0, false
}

// scopeOf renders an optional RepositoryRef as the orchestrator's scope. An
// UNSET ref is every repository, which is the daemon-wide switch.
func scopeOf(ref *workspacev1.RepositoryRef) *mergeapi.RepositoryScope {
	if ref == nil {
		return nil
	}
	return &mergeapi.RepositoryScope{ID: ids.RepoID(ref.GetId()), Dir: ref.GetDir()}
}

// DaemonHealth answers whether the daemon itself is healthy. UNHEALTHY IS AN
// ANSWER: it is never a transport error.
func (s *server) DaemonHealth(
	ctx context.Context,
	_ *connect.Request[zettelv1.DaemonHealthRequest],
) (*connect.Response[zettelv1.DaemonHealthResponse], error) {
	const rpc = "DaemonHealth"
	report, err := s.deps.Health.Daemon(ctx)
	if err != nil {
		// The reporter's one error is its caller withdrawing the ask, which it
		// recorded where it decided so: it keeps its code and adds no ERROR.
		return nil, failResolution(s.log, rpc, err)
	}
	s.log.Debug("daemon.server.daemon_health", "answered the daemon's health", nil)
	return connect.NewResponse(report), nil
}

// SessionHealth answers whether one workspace's session is healthy. Unhealthy
// is an answer here too.
func (s *server) SessionHealth(
	ctx context.Context,
	req *connect.Request[zettelv1.SessionHealthRequest],
) (*connect.Response[zettelv1.SessionHealthResponse], error) {
	const rpc = "SessionHealth"
	resp := &zettelv1.SessionHealthResponse{}
	subject, cerr, done := s.subjectFor(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	report, err := s.deps.Health.Session(ctx, subject.Record.ID)
	if err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	subject.Log.Debug("daemon.server.session_health", "answered the session's health", nil)
	return connect.NewResponse(report), nil
}

// ClientLog persists a console-less client's diagnostic record into the OWNING
// WORKSPACE's durable log. A record whose workspace cannot be resolved is an
// invariant violation, never a global write -- EXCEPT a registered workspace
// whose directory is gone, which has no sink left to open: dlog files that
// record centrally, naming the workspace, and the rpc succeeds.
func (s *server) ClientLog(
	ctx context.Context,
	req *connect.Request[zettelv1.ClientLogRequest],
) (*connect.Response[zettelv1.ClientLogResponse], error) {
	const rpc = "ClientLog"
	if err := validateClientLogRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.ClientLogResponse{}
	record := req.Msg.GetRecord()
	// THE WEBHOST OWNS NO WORKSPACE: its records go to the central sink, and
	// no workspace is resolved for them.
	if _, ok := req.Msg.GetSource().(*zettelv1.ClientLogRequest_Webhost); ok {
		clientKind, err := clientRuntime(record)
		if err != nil {
			return nil, fail(s.log, rpc, err)
		}
		if err := s.deps.Log.CentralClientLog(clientRecord(clientKind, record)); err != nil {
			return nil, fail(s.log, rpc, fmt.Errorf("persist a webhost client record: %w", err))
		}
		s.observeWebhostStall(record)
		s.observeWebhostCensus(record)
		resp.Result = &zettelv1.ClientLogResponse_Success{Success: &zettelv1.ClientLogSuccess{}}
		return connect.NewResponse(resp), nil
	}
	subject, cerr, done := s.subjectForClientLog(ctx, rpc, req.Msg.GetWorkspace(), resp)
	if done {
		return answer(resp, cerr)
	}
	clientKind, err := clientRuntime(record)
	if err != nil {
		return nil, fail(subject.Log, rpc, err)
	}
	if err := s.deps.Log.ClientLog(subject.Record.Dir, clientRecord(clientKind, record)); err != nil {
		return nil, fail(subject.Log, rpc, fmt.Errorf("persist a client record: %w", err))
	}
	s.observePageCensus(subject.Log, subject.Record.ID, record)
	s.observePageStall(subject.Log, subject.Record.ID, record)
	resp.Result = &zettelv1.ClientLogResponse_Success{Success: &zettelv1.ClientLogSuccess{}}
	return connect.NewResponse(resp), nil
}

// clientRecord is RECORD, written by a client of kind CLIENT_KIND, as the
// durable log takes it.
func clientRecord(clientKind string, record *zettelv1.ClientLogRecord) dlog.ClientRecord {
	return dlog.ClientRecord{
		ClientKind: clientKind,
		Level:      clientLevel(record),
		Operation:  record.GetOperation(),
		Message:    record.GetMessage(),
		Site:       record.GetSite(),
		Template:   record.GetTemplate(),
		Context:    dlog.Context(record.GetContext().AsMap()),
		Timestamp:  record.GetTimestamp(),
		Verbose:    record.GetVerbose(),
	}
}

// subjectForClientLog is subjectFor for ClientLog, whose unknown-workspace
// refusal is ORDINARY TRAFFIC rather than a fault.
//
// A DIAGNOSTIC RECORD IS NOT INTAKE, SO IT PASSES NO SERVING-STANDING GATE.
// During a handover a forwarder keeps dialing the address daemon.addr names,
// and the successor publishes its own only once it owns EVERY workspace — so
// for that whole window records for a workspace already transferred still
// reach the incumbent, and records can reach the successor before it has
// adopted. Gated like intake, each was refused `transferring_away` or
// `not_yet_adopted`, arms ClientLogError does not carry, and every one became
// a WARN (`daemon.refusal.unlanded_arm`) whose appearance depended only on
// how the sidecar's next poll fell against the handover — the flake in
// TestRefusalOrderingDuringHandover. A record changes no workspace state and
// its sink is keyed by the registered directory, which both daemons hold, so
// whichever daemon it reaches files it. The answer no longer depends on the
// handover's timing at all.
//
// A LATE LOG LINE AFTER A CLOSE IS EXPECTED. A forwarder learns its workspace
// is gone only by being told, and records it already wrote keep arriving for
// the seconds it takes that to happen (measured, realtest 8, 2026-09-12: a
// forgotten scratch repo drew a ClientLog eighteen seconds later). So the
// refusal is recorded at INFO — the record still names the workspace — and the
// forwarder reads `ClientLogError.unknown_workspace` as its cue to stop.
//
// A RECORD IS FILED BY ITS WORKSPACE'S ID, WHATEVER DIRECTORY ITS REF ECHOES.
// A rename moves an open workspace's directory under the same id, and the
// records its page wrote before Emacs re-pointed it still echo the old one.
// Refused as `workspace_ref_mismatch`, an arm ClientLogError does not carry,
// each was lost behind an unlanded-arm WARN (2026-12-18 15:34Z: 272 records of
// one renamed workspace's page in eleven minutes). The record changes no
// workspace state and belongs to the workspace its id names, so it goes to
// the sink the registry keys by that workspace's directory now, and the stale
// echo is recorded at INFO beside it.
func (s *server) subjectForClientLog(
	ctx context.Context,
	rpc string,
	ref *workspacev1.WorkspaceRef,
	resp proto.Message,
) (resolved, *connect.Error, bool) {
	if err := validateWorkspaceRef("workspace", ref); err != nil {
		return resolved{}, err, true
	}
	subject, r, err := s.resolveRegistered(ctx, rpc, &workspacev1.WorkspaceRef{Id: ref.GetId()})
	if err != nil {
		return resolved{}, failResolution(s.log, rpc, err), true
	}
	if r != nil {
		if r.Arm == workspaceapi.ArmUnknownWorkspace {
			r.Info = true
		}
		return resolved{}, s.refuse(s.log, rpc, resp, *r), true
	}
	if dir := ref.GetDir(); dir != "" && dir != subject.Record.Dir {
		subject.Log.Info(rpc, "filed a record whose echoed ref names {echoed_dir}; the registry holds {registry_dir}",
			dlog.Context{"echoed_dir": dir, "registry_dir": subject.Record.Dir})
	}
	return subject, nil, false
}

// clientRuntime maps the record's runtime arm onto the daemon-owned client
// sink. UNSET intentionally means webapp: the browser was the historical
// forwarder before the runtime oneof existed, so old senders retain their
// declared routing while every set arm is handled explicitly.
func clientRuntime(record *zettelv1.ClientLogRecord) (string, error) {
	switch record.GetRuntime().(type) {
	case nil, *zettelv1.ClientLogRecord_Webapp:
		return dlog.RuntimeWebapp, nil
	case *zettelv1.ClientLogRecord_Sidecar:
		return dlog.RuntimeSidecar, nil
	default:
		return "", fmt.Errorf("client log record carries an unsupported runtime arm %T", record.GetRuntime())
	}
}

// clientLevel renders the record's level arm as the log level's name.
func clientLevel(record *zettelv1.ClientLogRecord) string {
	switch {
	case record.GetDebug() != nil:
		return dlog.LevelDebug
	case record.GetInfo() != nil:
		return dlog.LevelInfo
	case record.GetWarn() != nil:
		return dlog.LevelWarn
	default:
		return dlog.LevelError
	}
}

// decisionOf reads an intake's decision into the queue's (its validation
// refused a malformed one before this).
func decisionOf(m *zettelv1.UpdateMergeQueueDeployCheck) mergeapi.Decision {
	d := mergeapi.Decision{Kind: mergeapi.DeployCheckApprove, Summary: m.GetSummary()}
	switch m.GetDecision().(type) {
	case *zettelv1.UpdateMergeQueueDeployCheck_Approve:
		d.Problems = problemsOf(m.GetApprove().GetIgnored())
	case *zettelv1.UpdateMergeQueueDeployCheck_Escalate:
		d.Kind, d.Problems = mergeapi.DeployCheckEscalate, problemsOf(m.GetEscalate().GetProblems())
	case *zettelv1.UpdateMergeQueueDeployCheck_Dispatch:
		dispatch := m.GetDispatch()
		d.Kind, d.Problems = mergeapi.DeployCheckDispatch, problemsOf(dispatch.GetProblems())
	}
	return d
}

// problemsOf reads a decision's problems into the queue's.
func problemsOf(problems []*zettelv1.DeployProblem) []mergeapi.DeployProblem {
	var out []mergeapi.DeployProblem
	for _, p := range problems {
		problem := mergeapi.DeployProblem{Statement: p.GetStatement(), Evidence: p.GetEvidence()}
		for _, r := range p.GetRaceFindings() {
			problem.RaceFindings = append(problem.RaceFindings, deploystate.RaceFindingRef{Suite: r.GetSuite(), Test: r.GetTest()})
		}
		out = append(out, problem)
	}
	return out
}
