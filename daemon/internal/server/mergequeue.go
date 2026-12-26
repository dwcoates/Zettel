package server

import (
	"context"
	"fmt"
	"slices"

	"connectrpc.com/connect"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/workspaceapi"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// The merge queue's agent-facing reads and follows: its status, and a
// workspace's subscription to its changes.

// subscriberRenames spells an unknown subscriber as the subscription rpcs'
// own arm.
var subscriberRenames = map[string]string{workspaceapi.ArmUnknownWorkspace: "unknown_subscriber"}

// GetMergeQueueStatus answers each repository's merge queue as it stands.
func (s *server) GetMergeQueueStatus(
	ctx context.Context,
	req *connect.Request[zettelv1.GetMergeQueueStatusRequest],
) (*connect.Response[zettelv1.GetMergeQueueStatusResponse], error) {
	const rpc = "GetMergeQueueStatus"
	if err := validateGetMergeQueueStatusRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.GetMergeQueueStatusResponse{}
	queues, err := s.mergeQueueStatus(ctx, req.Msg.Repository)
	if err != nil {
		return answer(resp, s.answerRefusal(s.log, rpc, resp, err, nil))
	}
	s.log.Debug("daemon.server.merge_queue_status", "answered the merge queues' status", dlog.Context{"queues": len(queues)})
	resp.Result = &zettelv1.GetMergeQueueStatusResponse_Success{
		Success: &zettelv1.GetMergeQueueStatusSuccess{Queues: queues},
	}
	return connect.NewResponse(resp), nil
}

// SubscribeMergeQueue subscribes a workspace's agent to a merge queue's
// changes and answers the queues as they stand, so nothing slips between
// reading the queue and following it.
func (s *server) SubscribeMergeQueue(
	ctx context.Context,
	req *connect.Request[zettelv1.SubscribeMergeQueueRequest],
) (*connect.Response[zettelv1.SubscribeMergeQueueResponse], error) {
	const rpc = "SubscribeMergeQueue"
	if err := validateSubscribeMergeQueueRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.SubscribeMergeQueueResponse{}
	subject, refused, done := s.resolveRegisteredNaming(ctx, rpc, resp, req.Msg.GetSubscriber(), subscriberRenames)
	if done {
		return answer(resp, refused)
	}
	replaced, err := s.deps.Merge.Subscribe(ctx, subject.Record.ID, scopeOf(req.Msg.Repository))
	if err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	queues, err := s.mergeQueueStatus(ctx, req.Msg.Repository)
	if err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	taken := &zettelv1.SubscribeMergeQueueSuccessTaken{Taken: &zettelv1.SubscribeMergeQueueSuccessTaken_Subscribed{
		Subscribed: &zettelv1.SubscribeMergeQueueSuccessTakenSubscribed{}}}
	if replaced {
		taken.Taken = &zettelv1.SubscribeMergeQueueSuccessTaken_Resubscribed{
			Resubscribed: &zettelv1.SubscribeMergeQueueSuccessTakenResubscribed{}}
	}
	resp.Result = &zettelv1.SubscribeMergeQueueResponse_Success{
		Success: &zettelv1.SubscribeMergeQueueSuccess{Taken: taken, Queues: queues},
	}
	return connect.NewResponse(resp), nil
}

// UnsubscribeMergeQueue ends a workspace's subscription. A workspace holding
// none in the scope is an answer, not a refusal.
func (s *server) UnsubscribeMergeQueue(
	ctx context.Context,
	req *connect.Request[zettelv1.UnsubscribeMergeQueueRequest],
) (*connect.Response[zettelv1.UnsubscribeMergeQueueResponse], error) {
	const rpc = "UnsubscribeMergeQueue"
	if err := validateUnsubscribeMergeQueueRequest(req.Msg); err != nil {
		return nil, err
	}
	resp := &zettelv1.UnsubscribeMergeQueueResponse{}
	subject, refused, done := s.resolveRegisteredNaming(ctx, rpc, resp, req.Msg.GetSubscriber(), subscriberRenames)
	if done {
		return answer(resp, refused)
	}
	success := &zettelv1.UnsubscribeMergeQueueSuccess{Ended: &zettelv1.UnsubscribeMergeQueueSuccess_Unsubscribed{
		Unsubscribed: &zettelv1.UnsubscribeMergeQueueSuccessUnsubscribed{}}}
	err := s.deps.Merge.Unsubscribe(ctx, subject.Record.ID, scopeOf(req.Msg.Repository))
	if refusal, ok := mergeapi.Refused(err); ok && refusal.Arm == mergeapi.ArmNotSubscribed {
		success.Ended = &zettelv1.UnsubscribeMergeQueueSuccess_NotSubscribed{
			NotSubscribed: &zettelv1.UnsubscribeMergeQueueSuccessNotSubscribed{}}
		err = nil
	}
	if err != nil {
		return answer(resp, s.answerRefusal(subject.Log, rpc, resp, err, nil))
	}
	resp.Result = &zettelv1.UnsubscribeMergeQueueResponse_Success{Success: success}
	return connect.NewResponse(resp), nil
}

// mergeQueueStatus reads the queues REF scopes (every repository when nil)
// as the wire's status.
func (s *server) mergeQueueStatus(ctx context.Context, ref *workspacev1.RepositoryRef) ([]*zettelv1.MergeQueueStatus, error) {
	statuses, err := s.deps.Merge.Status(ctx, scopeOf(ref))
	if err != nil {
		return nil, err
	}
	out := make([]*zettelv1.MergeQueueStatus, 0, len(statuses))
	for _, status := range statuses {
		out = append(out, mergeQueueStatusOf(status))
	}
	return out, nil
}

// checkingOf renders the deploy check a queue waits on: its stage, the
// repository's merge queue lead, and the chain's remediations in a row.
func checkingOf(m mergeapi.OwedDeployCheck) *zettelv1.MergeQueueStatusAdvanceChecking {
	out := &zettelv1.MergeQueueStatusAdvanceChecking{RemediationsInARow: uint32(m.InARow)}
	if m.Lead != "" {
		out.MergeQueueLead = &workspacev1.WorkspaceRef{Id: string(m.Lead)}
	}
	switch m.Stage {
	case mergeapi.CheckRollingOut:
		out.Stage = &zettelv1.MergeQueueStatusAdvanceChecking_RollingOut{RollingOut: &zettelv1.MergeQueueStatusAdvanceCheckingRollingOut{}}
	case mergeapi.CheckAssessing:
		out.Stage = &zettelv1.MergeQueueStatusAdvanceChecking_Assessing{Assessing: &zettelv1.MergeQueueStatusAdvanceCheckingAssessing{}}
	case mergeapi.CheckFixing:
		out.Stage = &zettelv1.MergeQueueStatusAdvanceChecking_Fixing{Fixing: &zettelv1.MergeQueueStatusAdvanceCheckingFixing{}}
	case mergeapi.CheckEscalated:
		out.Stage = &zettelv1.MergeQueueStatusAdvanceChecking_Escalated{Escalated: &zettelv1.MergeQueueStatusAdvanceCheckingEscalated{}}
	default:
		panic(fmt.Sprintf("server: a deploy check stands at no stage (%+v)", m))
	}
	return out
}

// mergeQueueStatusOf renders one queue's status.
func mergeQueueStatusOf(status mergeapi.QueueStatus) *zettelv1.MergeQueueStatus {
	advance := &zettelv1.MergeQueueStatusAdvance{State: &zettelv1.MergeQueueStatusAdvance_Running{Running: &zettelv1.MergeQueueStatusAdvanceRunning{}}}
	switch {
	case status.Queue.Paused:
		advance.State = &zettelv1.MergeQueueStatusAdvance_Paused{Paused: &zettelv1.MergeQueueStatusAdvancePaused{}}
	case status.DeployCheck != nil:
		advance.State = &zettelv1.MergeQueueStatusAdvance_Checking{Checking: checkingOf(*status.DeployCheck)}
	}
	out := &zettelv1.MergeQueueStatus{
		Repository: &workspacev1.RepositoryRef{Id: string(status.Repository.ID), Dir: status.Repository.Dir},
		Advance:    advance,
		OffQueue:   offQueueStatusOf(status.OffQueue),
		ContextOptimization: &zettelv1.MergeQueueStatusContextOptimization{
			Compaction: status.ContextOptimization.Compaction, ModelSwitch: status.ContextOptimization.ModelSwitch},
	}
	out.Batching = batchingStatusOf(status.Batching)
	// EVERY MERGE OUT OF LINE IS LISTED AFTER THE LINE: each repair slot's
	// holder, then the merges awaiting each slot in the order each will be
	// granted it (zettel.v1.MergeQueueStatus.entries).
	outOfLine := slices.Clone(status.Queue.Remediating)
	slices.SortStableFunc(outOfLine, func(a, b mergeapi.QueueMember) int { return int(a.Repair) - int(b.Repair) })
	// THE LANDED MERGE STILL DEPLOYING STANDS AT THE FRONT, running its
	// deploying step until its deploy's check ends (mergeapi.QueueStatus.Deploying).
	var members []mergeapi.QueueMember
	if status.Deploying != nil {
		members = append(members, *status.Deploying)
	}
	members = append(append(members, status.Queue.Members...), outOfLine...)
	awaiting := map[mergeapi.RepairSlot]uint32{}
	for _, member := range members {
		stage := &zettelv1.MergeQueueStatusEntryStage{Stage: &zettelv1.MergeQueueStatusEntryStage_Waiting{Waiting: waitingStageOf(member)}}
		switch member.Repair {
		case mergeapi.RepairNone:
			if member.Started {
				stage.Stage = &zettelv1.MergeQueueStatusEntryStage_Running{Running: &zettelv1.MergeQueueStatusEntryStageRunning{
					StepDescription: member.Step.Words()}}
			}
		case mergeapi.RepairFixingTests:
			stage.Stage = &zettelv1.MergeQueueStatusEntryStage_FixingTests{FixingTests: &zettelv1.MergeQueueStatusEntryStageFixingTests{}}
		case mergeapi.RepairResolvingConflicts:
			stage.Stage = &zettelv1.MergeQueueStatusEntryStage_ResolvingConflicts{ResolvingConflicts: &zettelv1.MergeQueueStatusEntryStageResolvingConflicts{}}
		default:
			awaiting[member.Repair]++
			stage.Stage = &zettelv1.MergeQueueStatusEntryStage_AwaitingRepair{AwaitingRepair: &zettelv1.MergeQueueStatusEntryStageAwaitingRepair{
				Slot: awaitedSlotOf(member.Repair), Place: awaiting[member.Repair]}}
		}
		out.Entries = append(out.Entries, &zettelv1.MergeQueueStatusEntry{
			Workspace:     &workspacev1.WorkspaceRef{Id: string(member.Workspace)},
			Name:          member.Name,
			Branch:        member.Branch,
			Stage:         stage,
			PlacedAtFront: member.Front,
		})
	}
	out.Size = queueSizeOf(out)
	return out
}

// batchingStatusOf renders whether a queue lands its merges in batches, and the
// batch at hand.
func batchingStatusOf(b mergeapi.BatchingStatus) *zettelv1.MergeQueueStatusBatching {
	if !b.On {
		return &zettelv1.MergeQueueStatusBatching{Mode: &zettelv1.MergeQueueStatusBatching_Off{Off: &zettelv1.MergeQueueStatusBatchingOff{}}}
	}
	on := &zettelv1.MergeQueueStatusBatchingOn{}
	for _, repairing := range b.Repairing {
		on.Repairing = append(on.Repairing, batchStatusOf(repairing))
	}
	switch {
	case b.Batch != nil:
		on.Stage = &zettelv1.MergeQueueStatusBatchingOn_Batch{Batch: batchStatusOf(*b.Batch)}
	case !b.AskedAt.IsZero():
		on.Stage = &zettelv1.MergeQueueStatusBatchingOn_Choosing{Choosing: &zettelv1.MergeQueueStatusBatchingChoosing{AskedAtMs: b.AskedAt.UnixMilli(), Unanswered: b.Unanswered}}
	default:
		on.Stage = &zettelv1.MergeQueueStatusBatchingOn_Idle{Idle: &zettelv1.MergeQueueStatusBatchingIdle{}}
	}
	return &zettelv1.MergeQueueStatusBatching{Mode: &zettelv1.MergeQueueStatusBatching_On{On: on}}
}

// batchStatusOf renders one batch.
func batchStatusOf(b mergeapi.BatchStatus) *zettelv1.MergeQueueStatusBatch {
	out := &zettelv1.MergeQueueStatusBatch{Merges: b.Merges, Why: b.Why, Mediator: b.Mediator}
	switch b.Stage {
	case mergeapi.BatchStageTesting:
		out.Stage = &zettelv1.MergeQueueStatusBatch_Testing{Testing: &zettelv1.MergeQueueStatusBatchTesting{}}
	case mergeapi.BatchStageResolvingConflicts:
		out.Stage = &zettelv1.MergeQueueStatusBatch_ResolvingConflicts{ResolvingConflicts: &zettelv1.MergeQueueStatusBatchResolvingConflicts{Merge: b.Resolving}}
	case mergeapi.BatchStageFixingTests:
		out.Stage = &zettelv1.MergeQueueStatusBatch_FixingTests{FixingTests: &zettelv1.MergeQueueStatusBatchFixingTests{}}
	case mergeapi.BatchStageLanded:
		out.Stage = &zettelv1.MergeQueueStatusBatch_Landed{Landed: &zettelv1.MergeQueueStatusBatchLanded{Head: b.Landed}}
	case mergeapi.BatchStageWaiting:
		out.Stage = &zettelv1.MergeQueueStatusBatch_Waiting{Waiting: &zettelv1.MergeQueueStatusBatchWaiting{}}
	case mergeapi.BatchStageRebasing:
		out.Stage = &zettelv1.MergeQueueStatusBatch_Rebasing{Rebasing: &zettelv1.MergeQueueStatusBatchRebasing{}}
	default:
		panic(fmt.Sprintf("server: a batch stands at no stage (%+v)", b))
	}
	return out
}

// waitingStageOf renders a waiting merge's stage, with why it is passed over
// when it waits for a workspace another daemon serves.
func waitingStageOf(member mergeapi.QueueMember) *zettelv1.MergeQueueStatusEntryStageWaiting {
	w := member.Elsewhere
	if w == nil {
		return &zettelv1.MergeQueueStatusEntryStageWaiting{}
	}
	return &zettelv1.MergeQueueStatusEntryStageWaiting{PassedOver: &zettelv1.MergeQueueStatusEntryStageWaitingPassedOver{
		Cause: &zettelv1.MergeQueueStatusEntryStageWaitingPassedOver_ServedElsewhere{
			ServedElsewhere: &zettelv1.MergeQueueStatusEntryStageWaitingPassedOverServedElsewhere{
				Workspace: &workspacev1.WorkspaceRef{Id: string(w.Workspace)}, Name: w.Name, DaemonDescription: w.Daemon}}}}
}

// queueSizeOf counts a rendered queue's entries by stage and its merges off
// the queue, from the very lists it renders, so the counts and the lists
// never disagree (zettel.v1.MergeQueueStatusSize).
func queueSizeOf(status *zettelv1.MergeQueueStatus) *zettelv1.MergeQueueStatusSize {
	size := &zettelv1.MergeQueueStatusSize{OffQueue: uint32(len(status.GetOffQueue()))}
	for _, entry := range status.GetEntries() {
		switch entry.GetStage().GetStage().(type) {
		case *zettelv1.MergeQueueStatusEntryStage_Running:
			size.Running++
		case *zettelv1.MergeQueueStatusEntryStage_Waiting:
			size.Waiting++
		default:
			size.OutOfLine++
		}
	}
	size.InQueue = size.Running + size.Waiting + size.OutOfLine
	return size
}

// awaitedSlotOf renders the slot a merge awaiting a repair slot waits for.
// Only an awaiting repair reaches it, so any other is a defect in the
// snapshot, and panics.
func awaitedSlotOf(repair mergeapi.RepairSlot) *zettelv1.MergeQueueStatusEntryStageAwaitingRepairSlot {
	switch repair {
	case mergeapi.RepairAwaitingFixingTests:
		return &zettelv1.MergeQueueStatusEntryStageAwaitingRepairSlot{Slot: &zettelv1.MergeQueueStatusEntryStageAwaitingRepairSlot_FixingTests{
			FixingTests: &zettelv1.MergeQueueStatusEntryStageFixingTests{}}}
	}
	panic(fmt.Sprintf("server: a merge out of line awaits no repair slot (%s)", repair))
}
