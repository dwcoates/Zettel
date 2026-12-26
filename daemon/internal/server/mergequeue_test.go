package server

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
)

// subscribeRequest subscribes the harness workspace, scoped to REPO when it
// is set.
func subscribeRequest(repo *workspacev1.RepositoryRef) *connect.Request[zettelv1.SubscribeMergeQueueRequest] {
	return connect.NewRequest(&zettelv1.SubscribeMergeQueueRequest{Subscriber: ref(), Repository: repo})
}

// aQueue is a repository's queue with one merge running and one waiting at
// the front.
func aQueue() mergeapi.QueueStatus {
	return mergeapi.QueueStatus{
		Repository: workspacestate.Repository{ID: "repo-1", Dir: "/repo"},
		Queue: mergeapi.QueueSnapshot{Paused: true, Members: []mergeapi.QueueMember{
			{Workspace: "ws-merge", Name: "merge", Branch: "agent/merge", Started: true, Step: mergefacts.StepTesting},
			{Workspace: "ws-own", Name: "own", Branch: "agent/own", Front: true},
		}},
	}
}

func TestGetMergeQueueStatusRendersEachQueue(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Merge.statuses = []mergeapi.QueueStatus{aQueue()}

	// Act
	resp, err := h.Client.GetMergeQueueStatus(context.Background(), connect.NewRequest(&zettelv1.GetMergeQueueStatusRequest{}))

	// Assert
	if err != nil {
		t.Fatalf("GetMergeQueueStatus: %v", err)
	}
	queues := resp.Msg.GetSuccess().GetQueues()
	if len(queues) != 1 || queues[0].GetRepository().GetId() != "repo-1" || queues[0].GetAdvance().GetPaused() == nil {
		t.Fatalf("queues = %v, want repo-1's paused queue", queues)
	}
	entries := queues[0].GetEntries()
	if len(entries) != 2 {
		t.Fatalf("entries = %v, want two", entries)
	}
	running, waiting := entries[0], entries[1]
	if running.GetName() != "merge" || running.GetStage().GetRunning().GetStepDescription() != mergefacts.StepTesting.Words() {
		t.Errorf("running entry = %v, want the merge at its testing step", running)
	}
	if waiting.GetName() != "own" || waiting.GetStage().GetWaiting() == nil || waiting.GetStage().GetWaiting().PassedOver != nil || !waiting.GetPlacedAtFront() {
		t.Errorf("waiting entry = %v, want the merge waiting at the front", waiting)
	}
	if len(h.Merge.statusScopes) != 1 || h.Merge.statusScopes[0] != nil {
		t.Errorf("scopes = %v, want one unscoped read", h.Merge.statusScopes)
	}
}

func TestAMergeWaitingForAnotherDaemonsWorkspaceSaysSoOnTheWire(t *testing.T) {
	// Arrange
	queue := aQueue()
	queue.Queue.Members[1].Elsewhere = &mergeapi.WaitElsewhere{Workspace: "ws-closed", Name: "old-fix", Daemon: "daemon-1"}

	// Act
	entries := mergeQueueStatusOf(queue).GetEntries()

	// Assert
	elsewhere := entries[1].GetStage().GetWaiting().GetPassedOver().GetServedElsewhere()
	if elsewhere.GetWorkspace().GetId() != "ws-closed" || elsewhere.GetName() != "old-fix" || elsewhere.GetDaemonDescription() != "daemon-1" {
		t.Fatalf("passed over = %v, want the workspace waited for and the daemon serving it", entries[1].GetStage())
	}
}

func TestGetMergeQueueStatusListsEachRepairSlotAfterTheLine(t *testing.T) {
	cases := []struct {
		name   string
		repair mergeapi.RepairSlot
		want   func(*zettelv1.MergeQueueStatusEntryStage) bool
	}{
		{name: "the merge holding the fixing-tests slot", repair: mergeapi.RepairFixingTests,
			want: func(s *zettelv1.MergeQueueStatusEntryStage) bool { return s.GetFixingTests() != nil }},
		{name: "the merge holding the resolving-conflicts slot", repair: mergeapi.RepairResolvingConflicts,
			want: func(s *zettelv1.MergeQueueStatusEntryStage) bool { return s.GetResolvingConflicts() != nil }},
		{name: "a merge awaiting the fixing-tests slot", repair: mergeapi.RepairAwaitingFixingTests,
			want: func(s *zettelv1.MergeQueueStatusEntryStage) bool {
				return s.GetAwaitingRepair().GetSlot().GetFixingTests() != nil && s.GetAwaitingRepair().GetPlace() == 1
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			queue := aQueue()
			queue.Queue.Remediating = []mergeapi.QueueMember{{Workspace: "ws-fixing", Name: "fixing", Branch: "agent/fixing", Started: true, Repair: tc.repair}}
			h.Merge.statuses = []mergeapi.QueueStatus{queue}

			// Act
			resp, err := h.Client.GetMergeQueueStatus(context.Background(), connect.NewRequest(&zettelv1.GetMergeQueueStatusRequest{}))

			// Assert
			if err != nil {
				t.Fatalf("GetMergeQueueStatus: %v", err)
			}
			entries := resp.Msg.GetSuccess().GetQueues()[0].GetEntries()
			if len(entries) != 3 || entries[2].GetName() != "fixing" || !tc.want(entries[2].GetStage()) {
				t.Fatalf("entries = %v, want the merge out of line last, at its slot's stage", entries)
			}
		})
	}
}

func TestGetMergeQueueStatusListsTheHoldersBeforeTheMergesAwaitingInOrder(t *testing.T) {
	// Arrange: out of line in the order they stepped aside -- two awaiting
	// the fixing slot around its holder.
	h := newHarness(t)
	queue := aQueue()
	queue.Queue.Remediating = []mergeapi.QueueMember{
		{Workspace: "ws-1", Name: "first-awaiting", Repair: mergeapi.RepairAwaitingFixingTests},
		{Workspace: "ws-2", Name: "holder", Repair: mergeapi.RepairFixingTests},
		{Workspace: "ws-3", Name: "second-awaiting", Repair: mergeapi.RepairAwaitingFixingTests},
	}
	h.Merge.statuses = []mergeapi.QueueStatus{queue}

	// Act
	resp, err := h.Client.GetMergeQueueStatus(context.Background(), connect.NewRequest(&zettelv1.GetMergeQueueStatusRequest{}))

	// Assert
	if err != nil {
		t.Fatalf("GetMergeQueueStatus: %v", err)
	}
	entries := resp.Msg.GetSuccess().GetQueues()[0].GetEntries()[2:]
	if len(entries) != 3 || entries[0].GetName() != "holder" || entries[1].GetName() != "first-awaiting" || entries[2].GetName() != "second-awaiting" {
		t.Fatalf("out-of-line entries = %v, want the holder, then the awaiting in order", entries)
	}
	if entries[1].GetStage().GetAwaitingRepair().GetPlace() != 1 || entries[2].GetStage().GetAwaitingRepair().GetPlace() != 2 {
		t.Fatalf("awaiting places = %v, want 1 then 2", entries[1:])
	}
}

func TestGetMergeQueueStatusAnswersAnUnknownRepository(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Merge.statusErr = &mergeapi.RefusalError{Arm: mergeapi.ArmUnknownRepository, Reason: "no such repository"}

	// Act
	resp, err := h.Client.GetMergeQueueStatus(context.Background(), connect.NewRequest(&zettelv1.GetMergeQueueStatusRequest{
		Repository: &workspacev1.RepositoryRef{Id: "repo-9"}}))

	// Assert
	if err != nil || resp.Msg.GetError().GetUnknownRepository() == nil {
		t.Fatalf("GetMergeQueueStatus = %v, %v; want unknown_repository", resp, err)
	}
}

func TestSubscribeMergeQueueReachesTheOrchestrator(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Merge.statuses = []mergeapi.QueueStatus{aQueue()}

	// Act
	resp, err := h.Client.SubscribeMergeQueue(context.Background(), subscribeRequest(nil))

	// Assert
	if err != nil || resp.Msg.GetSuccess().GetTaken().GetSubscribed() == nil {
		t.Fatalf("SubscribeMergeQueue = %v, %v; want subscribed", resp, err)
	}
	if len(resp.Msg.GetSuccess().GetQueues()) != 1 {
		t.Errorf("queues = %v, want the queues as they stand", resp.Msg.GetSuccess().GetQueues())
	}
	want := []fakeSubscription{{ws: ids.WorkspaceID(ref().GetId())}}
	if !reflect.DeepEqual(h.Merge.subscriptions, want) {
		t.Fatalf("subscriptions = %+v, want %+v", h.Merge.subscriptions, want)
	}
}

func TestSubscribeMergeQueueAgainIsResubscribed(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Merge.replaced = true

	// Act
	resp, err := h.Client.SubscribeMergeQueue(context.Background(), subscribeRequest(nil))

	// Assert
	if err != nil || resp.Msg.GetSuccess().GetTaken().GetResubscribed() == nil {
		t.Fatalf("SubscribeMergeQueue = %v, %v; want resubscribed", resp, err)
	}
}

func TestSubscribeMergeQueueCarriesItsRepositoryScope(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	_, err := h.Client.SubscribeMergeQueue(context.Background(), subscribeRequest(&workspacev1.RepositoryRef{Id: "repo-1"}))

	// Assert
	if err != nil {
		t.Fatalf("SubscribeMergeQueue: %v", err)
	}
	if len(h.Merge.subscriptions) != 1 || h.Merge.subscriptions[0].scope == nil || h.Merge.subscriptions[0].scope.ID != "repo-1" {
		t.Fatalf("subscriptions = %+v, want one scoped to repo-1", h.Merge.subscriptions)
	}
	if len(h.Merge.statusScopes) != 1 || h.Merge.statusScopes[0].ID != "repo-1" {
		t.Fatalf("status scopes = %v, want the subscription's scope", h.Merge.statusScopes)
	}
}

func TestSubscribeMergeQueueRefuses(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		got     func(*zettelv1.SubscribeMergeQueueError) bool
	}{
		{name: "a closed subscriber", arrange: func(h *harness) {
			h.Merge.subscribeErr = &mergeapi.RefusalError{Arm: mergeapi.ArmSubscriberClosed, Reason: "closed"}
		}, got: func(e *zettelv1.SubscribeMergeQueueError) bool { return e.GetSubscriberFinished() != nil }},
		{name: "an unknown repository", arrange: func(h *harness) {
			h.Merge.subscribeErr = &mergeapi.RefusalError{Arm: mergeapi.ArmUnknownRepository, Reason: "none"}
		}, got: func(e *zettelv1.SubscribeMergeQueueError) bool { return e.GetUnknownRepository() != nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			tt.arrange(h)

			// Act
			resp, err := h.Client.SubscribeMergeQueue(context.Background(), subscribeRequest(nil))

			// Assert
			if err != nil || !tt.got(resp.Msg.GetError()) {
				t.Fatalf("SubscribeMergeQueue = %v, %v; want the refusal", resp, err)
			}
		})
	}
}

func TestSubscribeMergeQueueOfAnUnknownSubscriberIsAnAnswer(t *testing.T) {
	// Arrange
	h := newHarness(t)

	// Act
	resp, err := h.Client.SubscribeMergeQueue(context.Background(), connect.NewRequest(&zettelv1.SubscribeMergeQueueRequest{
		Subscriber: &workspacev1.WorkspaceRef{Id: "ws-none"}}))

	// Assert
	if err != nil || resp.Msg.GetError().GetUnknownSubscriber() == nil {
		t.Fatalf("SubscribeMergeQueue = %v, %v; want unknown_subscriber", resp, err)
	}
}

func TestAMergeQueueSubscriptionMissingAFieldIsInvalid(t *testing.T) {
	tests := []struct {
		name string
		call func(h *harness) error
	}{
		{name: "a subscribe with no subscriber", call: func(h *harness) error {
			_, err := h.Client.SubscribeMergeQueue(context.Background(), connect.NewRequest(&zettelv1.SubscribeMergeQueueRequest{}))
			return err
		}},
		{name: "an unsubscribe with no subscriber", call: func(h *harness) error {
			_, err := h.Client.UnsubscribeMergeQueue(context.Background(), connect.NewRequest(&zettelv1.UnsubscribeMergeQueueRequest{}))
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			err := tt.call(h)

			// Assert
			if connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Fatalf("err = %v, want InvalidArgument", err)
			}
			if len(h.Merge.subscriptions) != 0 || len(h.Merge.unsubscriptions) != 0 {
				t.Fatalf("subscriptions %+v, unsubscriptions %+v; want none", h.Merge.subscriptions, h.Merge.unsubscriptions)
			}
		})
	}
}

func TestUnsubscribeMergeQueueAnswersWhetherOneStood(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		unsubbd bool
	}{
		{name: "a subscription ended", unsubbd: true},
		{name: "none held", err: &mergeapi.RefusalError{Arm: mergeapi.ArmNotSubscribed, Reason: "none"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			h.Merge.unsubscribeErr = tt.err

			// Act
			resp, err := h.Client.UnsubscribeMergeQueue(context.Background(), connect.NewRequest(&zettelv1.UnsubscribeMergeQueueRequest{Subscriber: ref()}))

			// Assert
			if err != nil {
				t.Fatalf("UnsubscribeMergeQueue: %v", err)
			}
			success := resp.Msg.GetSuccess()
			if (success.GetUnsubscribed() != nil) != tt.unsubbd || (success.GetNotSubscribed() != nil) == tt.unsubbd {
				t.Fatalf("success = %v, want unsubscribed %v", success, tt.unsubbd)
			}
			want := []fakeSubscription{{ws: ids.WorkspaceID(ref().GetId())}}
			if !reflect.DeepEqual(h.Merge.unsubscriptions, want) {
				t.Fatalf("unsubscriptions = %+v, want %+v", h.Merge.unsubscriptions, want)
			}
		})
	}
}

func TestUnsubscribeMergeQueueFailureIsATransportError(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Merge.unsubscribeErr = errors.New("db gone")

	// Act
	_, err := h.Client.UnsubscribeMergeQueue(context.Background(), connect.NewRequest(&zettelv1.UnsubscribeMergeQueueRequest{Subscriber: ref()}))

	// Assert
	if err == nil {
		t.Fatal("UnsubscribeMergeQueue answered a failed unsubscribe without an error")
	}
}

func TestMergeQueueStatusOfSaysHowTheQueueAdvances(t *testing.T) {
	tests := []struct {
		name        string
		paused      bool
		deployCheck *mergeapi.OwedDeployCheck
		want        string
	}{
		{name: "a queue neither paused nor owing a check runs", want: "running"},
		{name: "a paused queue is paused", paused: true, want: "paused"},
		{name: "a paused queue owing a check is paused", paused: true, want: "paused",
			deployCheck: &mergeapi.OwedDeployCheck{Stage: mergeapi.CheckAssessing, Lead: "ws-lead"}},
		{name: "a repository's first deploy rolls out with no lead", want: "rolling_out: in a row 0",
			deployCheck: &mergeapi.OwedDeployCheck{Stage: mergeapi.CheckRollingOut}},
		{name: "a later deploy rolls out naming the lead", want: "rolling_out ws-lead: in a row 1",
			deployCheck: &mergeapi.OwedDeployCheck{Stage: mergeapi.CheckRollingOut, Lead: "ws-lead", InARow: 1}},
		{name: "an assessed deploy names the lead", want: "assessing ws-lead: in a row 0",
			deployCheck: &mergeapi.OwedDeployCheck{Stage: mergeapi.CheckAssessing, Lead: "ws-lead"}},
		{name: "a fixed deploy names the lead", want: "fixing ws-lead: in a row 2",
			deployCheck: &mergeapi.OwedDeployCheck{Stage: mergeapi.CheckFixing, Lead: "ws-lead", InARow: 2}},
		{name: "an escalated deploy names the lead", want: "escalated ws-lead: in a row 1",
			deployCheck: &mergeapi.OwedDeployCheck{Stage: mergeapi.CheckEscalated, Lead: "ws-lead", InARow: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			status := mergeapi.QueueStatus{Repository: workspacestate.Repository{ID: "r1", Dir: "/r"}, DeployCheck: tt.deployCheck}
			status.Queue.Paused = tt.paused

			// Act
			advance := mergeQueueStatusOf(status).GetAdvance()

			// Assert
			var got string
			switch state := advance.GetState().(type) {
			case *zettelv1.MergeQueueStatusAdvance_Running:
				got = "running"
			case *zettelv1.MergeQueueStatusAdvance_Paused:
				got = "paused"
			case *zettelv1.MergeQueueStatusAdvance_Checking:
				m := state.Checking
				switch m.GetStage().(type) {
				case *zettelv1.MergeQueueStatusAdvanceChecking_RollingOut:
					got = "rolling_out"
				case *zettelv1.MergeQueueStatusAdvanceChecking_Assessing:
					got = "assessing"
				case *zettelv1.MergeQueueStatusAdvanceChecking_Fixing:
					got = "fixing"
				case *zettelv1.MergeQueueStatusAdvanceChecking_Escalated:
					got = "escalated"
				}
				got = strings.TrimSpace(got+" "+m.GetMergeQueueLead().GetId()) + fmt.Sprintf(": in a row %d", m.GetRemediationsInARow())
			}
			if got != tt.want {
				t.Fatalf("advance = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetMergeQueueStatusCountsTheQueueFromItsEntries(t *testing.T) {
	// Arrange: one running, one waiting, two out of line, and one off the
	// queue.
	h := newHarness(t)
	queue := aQueue()
	queue.Queue.Remediating = []mergeapi.QueueMember{
		{Workspace: "ws-2", Name: "holder", Repair: mergeapi.RepairFixingTests},
		{Workspace: "ws-3", Name: "awaiting", Repair: mergeapi.RepairAwaitingFixingTests},
	}
	queue.OffQueue = []mergeapi.OffQueueMember{{Workspace: "ws-off", Name: "off", Branch: "agent/off", Cause: string(mergeapi.CauseUserDrop), LeftAt: time.Unix(100, 0)}}
	h.Merge.statuses = []mergeapi.QueueStatus{queue}

	// Act
	resp, err := h.Client.GetMergeQueueStatus(context.Background(), connect.NewRequest(&zettelv1.GetMergeQueueStatusRequest{}))

	// Assert
	if err != nil {
		t.Fatalf("GetMergeQueueStatus: %v", err)
	}
	status := resp.Msg.GetSuccess().GetQueues()[0]
	size := status.GetSize()
	if size.GetRunning() != 1 || size.GetWaiting() != 1 || size.GetOutOfLine() != 2 || size.GetInQueue() != 4 || size.GetOffQueue() != 1 {
		t.Fatalf("size = %v; want 1 running, 1 waiting, 2 out of line, 4 in the queue, 1 off it", size)
	}
	if int(size.GetInQueue()) != len(status.GetEntries()) || int(size.GetOffQueue()) != len(status.GetOffQueue()) {
		t.Fatalf("size %v disagrees with %d entries and %d off the queue", size, len(status.GetEntries()), len(status.GetOffQueue()))
	}
}

func TestMergeQueueStatusOfListsTheMergeStillDeployingFirst(t *testing.T) {
	// Arrange
	status := mergeapi.QueueStatus{Repository: workspacestate.Repository{ID: "r1", Dir: "/r"},
		Deploying: &mergeapi.QueueMember{Workspace: "ws-landed", Name: "landed", Branch: "agent/landed", Started: true, Step: mergefacts.StepDeploying}}
	status.Queue.Members = []mergeapi.QueueMember{{Workspace: "ws-next", Name: "next", Branch: "agent/next"}}

	// Act
	got := mergeQueueStatusOf(status)

	// Assert
	entries := got.GetEntries()
	if len(entries) != 2 || entries[0].GetWorkspace().GetId() != "ws-landed" || entries[0].GetStage().GetRunning().GetStepDescription() != mergefacts.StepDeploying.Words() {
		t.Fatalf("entries = %v, want the landed merge first, running its deploying step", entries)
	}
	if entries[1].GetWorkspace().GetId() != "ws-next" || entries[1].GetStage().GetWaiting() == nil {
		t.Fatalf("entries = %v, want the next merge waiting behind it", entries)
	}
	if size := got.GetSize(); size.GetRunning() != 1 || size.GetWaiting() != 1 || size.GetInQueue() != 2 {
		t.Fatalf("size = %v, want one running and one waiting", size)
	}
}

func TestMergeQueueStatusOfSaysWhatTheQueueDoesToAnEnteringContext(t *testing.T) {
	// Arrange
	queue := aQueue()
	queue.ContextOptimization = mergestate.QueueContextOptimization{Compaction: true}

	// Act
	got := mergeQueueStatusOf(queue).GetContextOptimization()

	// Assert
	if got == nil || !got.GetCompaction() || got.GetModelSwitch() {
		t.Fatalf("context optimization = %v, want the compaction on and the model switch off", got)
	}
}

func TestMergeQueueStatusOfSaysWhereTheBatchStands(t *testing.T) {
	asked := time.UnixMilli(1700000000000)
	batch := func(stage mergeapi.BatchStage) *mergeapi.BatchStatus {
		return &mergeapi.BatchStatus{Merges: []string{"a", "b"}, Why: "one subsystem", Stage: stage, Resolving: "b", Landed: "abc"}
	}
	tests := []struct {
		name   string
		status mergeapi.BatchingStatus
		want   *zettelv1.MergeQueueStatusBatching
	}{
		{name: "off", want: &zettelv1.MergeQueueStatusBatching{Mode: &zettelv1.MergeQueueStatusBatching_Off{Off: &zettelv1.MergeQueueStatusBatchingOff{}}}},
		{name: "idle", status: mergeapi.BatchingStatus{On: true}, want: batchingOn(&zettelv1.MergeQueueStatusBatchingOn{
			Stage: &zettelv1.MergeQueueStatusBatchingOn_Idle{Idle: &zettelv1.MergeQueueStatusBatchingIdle{}}})},
		{name: "choosing", status: mergeapi.BatchingStatus{On: true, AskedAt: asked}, want: batchingOn(&zettelv1.MergeQueueStatusBatchingOn{
			Stage: &zettelv1.MergeQueueStatusBatchingOn_Choosing{Choosing: &zettelv1.MergeQueueStatusBatchingChoosing{AskedAtMs: 1700000000000}}})},
		{name: "waiting for a choice asked for twice", status: mergeapi.BatchingStatus{On: true, AskedAt: asked, Unanswered: true}, want: batchingOn(&zettelv1.MergeQueueStatusBatchingOn{
			Stage: &zettelv1.MergeQueueStatusBatchingOn_Choosing{Choosing: &zettelv1.MergeQueueStatusBatchingChoosing{AskedAtMs: 1700000000000, Unanswered: true}}})},
		{name: "one repaired while the lead chooses the next", status: mergeapi.BatchingStatus{On: true, AskedAt: asked, Repairing: []mergeapi.BatchStatus{{Merges: []string{"c"}, Why: "alone", Mediator: "c-fixes", Stage: mergeapi.BatchStageFixingTests}}},
			want: batchingOn(&zettelv1.MergeQueueStatusBatchingOn{
				Stage: &zettelv1.MergeQueueStatusBatchingOn_Choosing{Choosing: &zettelv1.MergeQueueStatusBatchingChoosing{AskedAtMs: 1700000000000}},
				Repairing: []*zettelv1.MergeQueueStatusBatch{{Merges: []string{"c"}, Why: "alone", Mediator: "c-fixes",
					Stage: &zettelv1.MergeQueueStatusBatch_FixingTests{FixingTests: &zettelv1.MergeQueueStatusBatchFixingTests{}}}}})},
		{name: "one waiting while the lead chooses the next", status: mergeapi.BatchingStatus{On: true, AskedAt: asked, Repairing: []mergeapi.BatchStatus{{Merges: []string{"c"}, Why: "alone", Stage: mergeapi.BatchStageWaiting}}},
			want: batchingOn(&zettelv1.MergeQueueStatusBatchingOn{
				Stage: &zettelv1.MergeQueueStatusBatchingOn_Choosing{Choosing: &zettelv1.MergeQueueStatusBatchingChoosing{AskedAtMs: 1700000000000}},
				Repairing: []*zettelv1.MergeQueueStatusBatch{{Merges: []string{"c"}, Why: "alone",
					Stage: &zettelv1.MergeQueueStatusBatch_Waiting{Waiting: &zettelv1.MergeQueueStatusBatchWaiting{}}}}})},
		{name: "one rebased while the lead chooses the next", status: mergeapi.BatchingStatus{On: true, AskedAt: asked, Repairing: []mergeapi.BatchStatus{{Merges: []string{"c"}, Why: "alone", Stage: mergeapi.BatchStageRebasing}}},
			want: batchingOn(&zettelv1.MergeQueueStatusBatchingOn{
				Stage: &zettelv1.MergeQueueStatusBatchingOn_Choosing{Choosing: &zettelv1.MergeQueueStatusBatchingChoosing{AskedAtMs: 1700000000000}},
				Repairing: []*zettelv1.MergeQueueStatusBatch{{Merges: []string{"c"}, Why: "alone",
					Stage: &zettelv1.MergeQueueStatusBatch_Rebasing{Rebasing: &zettelv1.MergeQueueStatusBatchRebasing{}}}}})},
		{name: "testing", status: mergeapi.BatchingStatus{On: true, Batch: batch(mergeapi.BatchStageTesting)}, want: batchAt(&zettelv1.MergeQueueStatusBatch{
			Stage: &zettelv1.MergeQueueStatusBatch_Testing{Testing: &zettelv1.MergeQueueStatusBatchTesting{}}})},
		{name: "resolving a conflict", status: mergeapi.BatchingStatus{On: true, Batch: batch(mergeapi.BatchStageResolvingConflicts)}, want: batchAt(&zettelv1.MergeQueueStatusBatch{
			Stage: &zettelv1.MergeQueueStatusBatch_ResolvingConflicts{ResolvingConflicts: &zettelv1.MergeQueueStatusBatchResolvingConflicts{Merge: "b"}}})},
		{name: "fixing tests", status: mergeapi.BatchingStatus{On: true, Batch: batch(mergeapi.BatchStageFixingTests)}, want: batchAt(&zettelv1.MergeQueueStatusBatch{
			Stage: &zettelv1.MergeQueueStatusBatch_FixingTests{FixingTests: &zettelv1.MergeQueueStatusBatchFixingTests{}}})},
		{name: "landed", status: mergeapi.BatchingStatus{On: true, Batch: batch(mergeapi.BatchStageLanded)}, want: batchAt(&zettelv1.MergeQueueStatusBatch{
			Stage: &zettelv1.MergeQueueStatusBatch_Landed{Landed: &zettelv1.MergeQueueStatusBatchLanded{Head: "abc"}}})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			queue := aQueue()
			queue.Batching = tt.status

			// Act
			got := mergeQueueStatusOf(queue).GetBatching()

			// Assert
			if !proto.Equal(got, tt.want) {
				t.Fatalf("batching = %v, want %v", got, tt.want)
			}
		})
	}
}

func batchingOn(on *zettelv1.MergeQueueStatusBatchingOn) *zettelv1.MergeQueueStatusBatching {
	return &zettelv1.MergeQueueStatusBatching{Mode: &zettelv1.MergeQueueStatusBatching_On{On: on}}
}

func batchAt(batch *zettelv1.MergeQueueStatusBatch) *zettelv1.MergeQueueStatusBatching {
	batch.Merges, batch.Why = []string{"a", "b"}, "one subsystem"
	return batchingOn(&zettelv1.MergeQueueStatusBatchingOn{Stage: &zettelv1.MergeQueueStatusBatchingOn_Batch{Batch: batch}})
}
