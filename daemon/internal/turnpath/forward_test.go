package turnpath

import (
	"context"
	"slices"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/resolve/sidebar"
)

// fixedHistory is a feed.HistorySource answering one page.
type fixedHistory struct{ page *conversationv1.HistoryPage }

func (f fixedHistory) ReadHistory(context.Context, ids.WorkspaceID, *conversationv1.AgentId, *conversationv1.HistoryPointer) (*conversationv1.HistoryPage, error) {
	return f.page, nil
}

func (f fixedHistory) ReadInherited(context.Context, ids.WorkspaceID, *conversationv1.AgentId, *conversationv1.HistoryPointer, int64) (*conversationv1.HistoryPage, error) {
	return f.page, nil
}

func (f fixedHistory) ResolvePeerDelivery(context.Context, ids.WorkspaceID, string) (feed.PeerDeliveryEnds, error) {
	return feed.PeerDeliveryEnds{Sender: "session-a", Recipient: "session-b"}, nil
}

func (f fixedHistory) ResolveVendorTask(context.Context, ids.WorkspaceID, string, string) (feed.VendorTaskAgent, error) {
	return feed.VendorTaskAgent{Agent: "toolu_spawn", RequestedName: "vetter"}, nil
}

func TestHistoryForwarderResolvesAVendorTaskThroughTheBoundFleet(t *testing.T) {
	// Arrange.
	var f historyForwarder
	f.Bind(fixedHistory{})

	// Act.
	got, err := f.ResolveVendorTask(context.Background(), "w1", "agent-main", "a47cd")

	// Assert.
	if err != nil || got != (feed.VendorTaskAgent{Agent: "toolu_spawn", RequestedName: "vetter"}) {
		t.Fatalf("ResolveVendorTask = %+v, %v; want the fleet's agent", got, err)
	}
}

func TestHistoryForwarderResolvingAVendorTaskBeforeTheFleetIsAnError(t *testing.T) {
	// Arrange.
	var f historyForwarder

	// Act.
	_, err := f.ResolveVendorTask(context.Background(), "w1", "agent-main", "a47cd")

	// Assert.
	if err == nil {
		t.Fatal("ResolveVendorTask before the fleet is bound = nil, want the boot-order error")
	}
}

func TestHistoryForwarderResolvesAPeerDeliveryThroughTheBoundFleet(t *testing.T) {
	// Arrange.
	var f historyForwarder
	f.Bind(fixedHistory{})

	// Act.
	got, err := f.ResolvePeerDelivery(context.Background(), "w1", "m-1")

	// Assert.
	if err != nil || got != (feed.PeerDeliveryEnds{Sender: "session-a", Recipient: "session-b"}) {
		t.Fatalf("ResolvePeerDelivery = %+v, %v; want the fleet's ends", got, err)
	}
}

func TestHistoryForwarderResolvingAPeerDeliveryBeforeTheFleetIsAnError(t *testing.T) {
	// Arrange.
	var f historyForwarder

	// Act.
	_, err := f.ResolvePeerDelivery(context.Background(), "w1", "m-1")

	// Assert.
	if err == nil {
		t.Fatal("ResolvePeerDelivery before the fleet is bound = nil, want the boot-order error")
	}
}

func TestHistoryForwarderReadsThroughTheBoundFleet(t *testing.T) {
	// Arrange.
	want := &conversationv1.HistoryPage{}
	var f historyForwarder
	f.Bind(fixedHistory{page: want})

	// Act.
	got, err := f.ReadHistory(context.Background(), "w1", nil, nil)

	// Assert.
	if err != nil || got != want {
		t.Fatalf("ReadHistory = %v, %v; want the fleet's page", got, err)
	}
}

func TestHistoryForwarderBeforeTheFleetIsAnError(t *testing.T) {
	// Arrange.
	var f historyForwarder

	// Act.
	_, err := f.ReadHistory(context.Background(), "w1", nil, nil)

	// Assert.
	if err == nil {
		t.Fatal("ReadHistory before the fleet was bound answered no error")
	}
}

func TestHistoryForwarderReadsInheritedThroughTheBoundFleet(t *testing.T) {
	// Arrange.
	want := &conversationv1.HistoryPage{}
	var f historyForwarder
	f.Bind(fixedHistory{page: want})

	// Act.
	got, err := f.ReadInherited(context.Background(), "w1", &conversationv1.AgentId{Value: "book"}, nil, 1)

	// Assert.
	if err != nil || got != want {
		t.Fatalf("ReadInherited = %v, %v; want the fleet's page", got, err)
	}
}

func TestHistoryForwarderReadsNoInheritedPageBeforeTheFleet(t *testing.T) {
	// Arrange.
	var f historyForwarder

	// Act.
	_, err := f.ReadInherited(context.Background(), "w1", &conversationv1.AgentId{Value: "book"}, nil, 1)

	// Assert.
	if err == nil {
		t.Fatal("ReadInherited before the fleet was bound answered no error")
	}
}

// exclusiveQueue records the holds the delivery forwarder carried.
type exclusiveQueue struct {
	promptqueue.Queue
	held []ids.WorkspaceID
}

func (q *exclusiveQueue) Exclusively(ctx context.Context, ws ids.WorkspaceID, _ string, perform func(context.Context) error) error {
	q.held = append(q.held, ws)
	return perform(ctx)
}

func TestDeliveryForwarderHoldsThroughTheBoundQueue(t *testing.T) {
	// Arrange.
	queue := &exclusiveQueue{}
	var d deliveryForwarder
	d.Bind(queue)
	ran := false

	// Act.
	err := d.Exclusively(context.Background(), "w1", "fork", func(context.Context) error { ran = true; return nil })

	// Assert.
	if err != nil || !ran || len(queue.held) != 1 || queue.held[0] != "w1" {
		t.Fatalf("Exclusively = %v, ran %v, held %v; want the work run under the queue's hold", err, ran, queue.held)
	}
}

func TestDeliveryForwarderBeforeTheQueueRunsNothing(t *testing.T) {
	// Arrange.
	var d deliveryForwarder
	ran := false

	// Act.
	err := d.Exclusively(context.Background(), "w1", "fork", func(context.Context) error { ran = true; return nil })

	// Assert.
	if err == nil || ran {
		t.Fatalf("Exclusively = %v, ran %v; want an error and nothing run", err, ran)
	}
}

// servedQueue records the vendor-serves edges the forwarder carried.
type servedQueue struct {
	promptqueue.Queue
	served []ids.WorkspaceID
}

func (q *servedQueue) OnVendorServes(ws ids.WorkspaceID) { q.served = append(q.served, ws) }

func TestVendorServesForwarderCarriesTheEdgeToTheBoundQueue(t *testing.T) {
	// Arrange
	queue := &servedQueue{}
	f := &vendorServesForwarder{log: dlog.NewTestLogger()}
	f.Bind(queue)

	// Act
	f.VendorServes("ws-1", "usage_limit")

	// Assert
	if !slices.Equal(queue.served, []ids.WorkspaceID{"ws-1"}) {
		t.Fatalf("served = %v, want [ws-1]", queue.served)
	}
}

func TestVendorServesForwarderWithNoQueueIsAWiringDefectAtError(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	f := &vendorServesForwarder{log: log}

	// Act
	f.VendorServes("ws-1", "usage_limit")

	// Assert
	for _, rec := range log.Records() {
		if rec.Level == "error" && rec.Operation == "daemon.cmd.vendor_serves" {
			return
		}
	}
	t.Fatalf("no ERROR record of an edge before the queue was bound")
}

// toldRoster is a roster that records the workspaces it was told a footer
// status moved for.
type toldRoster struct {
	sidebar.Resolver
	told []ids.WorkspaceID
}

func (r *toldRoster) FooterStatusChanged(ws ids.WorkspaceID) { r.told = append(r.told, ws) }

func TestStatusChangedForwarderCarriesTheEdgeToTheBoundRoster(t *testing.T) {
	// Arrange.
	log := dlog.NewTestLogger()
	f := &statusChangedForwarder{log: log}
	roster := &toldRoster{}
	f.Bind(roster)

	// Act.
	f.StatusChanged("w1")

	// Assert.
	if !slices.Equal(roster.told, []ids.WorkspaceID{"w1"}) || len(log.Records()) != 0 {
		t.Fatalf("the roster was told of %v with records %v, want w1 and none", roster.told, log.Records())
	}
}

// toldKeeper is a cache keeper that records the workspaces it was told a shim
// hold moved for.
type toldKeeper struct {
	CacheKeeper
	told []ids.WorkspaceID
}

func (k *toldKeeper) ShimHoldChanged(ws ids.WorkspaceID) { k.told = append(k.told, ws) }

func TestShimHoldForwarderCarriesTheChangeToTheBoundKeeper(t *testing.T) {
	// Arrange.
	log := dlog.NewTestLogger()
	f := &shimHoldForwarder{log: log}
	keeper := &toldKeeper{}
	f.Bind(keeper)

	// Act.
	f.ShimHoldChanged("w1")

	// Assert.
	if !slices.Equal(keeper.told, []ids.WorkspaceID{"w1"}) || len(log.Records()) != 0 {
		t.Fatalf("the keeper was told of %v with records %v, want w1 and none", keeper.told, log.Records())
	}
}

func TestAStatusEdgeBeforeItsTargetIsBoundIsAWiringDefectAtError(t *testing.T) {
	tests := []struct {
		name      string
		raise     func(log dlog.Logger)
		operation string
	}{
		{
			name:      "a footer status with no roster",
			raise:     func(log dlog.Logger) { (&statusChangedForwarder{log: log}).StatusChanged("w1") },
			operation: "daemon.cmd.status_changed",
		},
		{
			name:      "a shim hold with no cache keeper",
			raise:     func(log dlog.Logger) { (&shimHoldForwarder{log: log}).ShimHoldChanged("w1") },
			operation: "daemon.cmd.shim_hold_changed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()

			// Act.
			tt.raise(log)

			// Assert.
			record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: tt.operation})
			if !ok || record.Context[dlog.KeyWorkspaceID] != "w1" || record.Context["invariant_violation"] == nil {
				t.Fatalf("records = %+v, want one ERROR of %s naming w1 and the broken invariant", log.Records(), tt.operation)
			}
		})
	}
}
