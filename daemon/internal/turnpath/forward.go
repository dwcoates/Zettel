package turnpath

import (
	"context"
	"errors"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/latebound"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/resolve/sidebar"
)

// historyForwarder is the feed resolver's history source, which is the session
// fleet's: the fleet is built after the feed resolver (it routes into it), so
// the source is bound once the fleet exists.
type historyForwarder struct {
	latebound.Ref[History]
}

// History is what the fleet serves the feed: its history, the ends of
// its cross-session messages, and the agents its task ids name.
type History interface {
	feed.HistorySource
	feed.PeerDeliverySource
	feed.VendorTaskSource
}

// ResolveVendorTask asks through the fleet which agent of a session one vendor
// task id names. A lookup before the fleet exists is a boot-order defect and
// fails loudly.
func (h *historyForwarder) ResolveVendorTask(ctx context.Context, ws ids.WorkspaceID, session, vendorTaskID string) (feed.VendorTaskAgent, error) {
	fleet, ok := h.Load()
	if !ok {
		return feed.VendorTaskAgent{}, errors.New("zettel: a vendor task was resolved before the session fleet was built")
	}
	return fleet.ResolveVendorTask(ctx, ws, session, vendorTaskID)
}

// ReadHistory reads through the fleet. A read before the fleet exists is a
// boot-order defect and fails loudly rather than reading as "no session".
func (h *historyForwarder) ReadHistory(ctx context.Context, ws ids.WorkspaceID, target *conversationv1.AgentId, after *conversationv1.HistoryPointer) (*conversationv1.HistoryPage, error) {
	fleet, ok := h.Load()
	if !ok {
		return nil, errors.New("zettel: history was read before the session fleet was built")
	}
	return fleet.ReadHistory(ctx, ws, target, after)
}

// ReadInherited reads a fork's inherited past through the fleet. A read before
// the fleet exists is a boot-order defect and fails loudly.
func (h *historyForwarder) ReadInherited(ctx context.Context, ws ids.WorkspaceID, book *conversationv1.AgentId, after *conversationv1.HistoryPointer, throughMs int64) (*conversationv1.HistoryPage, error) {
	fleet, ok := h.Load()
	if !ok {
		return nil, errors.New("zettel: history was read before the session fleet was built")
	}
	return fleet.ReadInherited(ctx, ws, book, after, throughMs)
}

// ResolvePeerDelivery asks through the fleet which sessions hold the two ends
// of one cross-session message. A lookup before the fleet exists is a
// boot-order defect and fails loudly.
func (h *historyForwarder) ResolvePeerDelivery(ctx context.Context, ws ids.WorkspaceID, deliveryID string) (feed.PeerDeliveryEnds, error) {
	fleet, ok := h.Load()
	if !ok {
		return feed.PeerDeliveryEnds{}, errors.New("zettel: a peer delivery was resolved before the session fleet was built")
	}
	return fleet.ResolvePeerDelivery(ctx, ws, deliveryID)
}

// deliveryForwarder carries the fleet's fork to the prompt queue's
// Exclusively: the fleet is built before the queue, and a fork is made only
// at a bring-up, after both exist. A fork asked for before the queue is bound
// is a boot-order defect and fails loudly rather than forking a parent whose
// deliveries nothing holds.
type deliveryForwarder struct {
	latebound.Ref[promptqueue.Queue]
}

// Exclusively runs PERFORM while the queue delivers nothing to WS.
func (d *deliveryForwarder) Exclusively(ctx context.Context, ws ids.WorkspaceID, what string, perform func(context.Context) error) error {
	queue, ok := d.Load()
	if !ok {
		return errors.New("zettel: a fork was made before the prompt queue was built")
	}
	return queue.Exclusively(ctx, ws, what, perform)
}

// vendorServesForwarder carries the footer's vendor-serves edge
// (footer.WithVendorServes) to the prompt queue, which is built after the
// footer. An edge before the queue is bound is a wiring defect, said at ERROR:
// the prompts held after reconnect would wait for the next edge.
type vendorServesForwarder struct {
	latebound.Ref[promptqueue.Queue]
	log dlog.Logger
}

// VendorServes tells the queue the workspace's vendor serves again.
func (f *vendorServesForwarder) VendorServes(ws ids.WorkspaceID, was string) {
	queue, ok := f.Load()
	if !ok {
		f.log.Error("daemon.cmd.vendor_serves", "the vendor served again before the prompt queue was wired; its after-reconnect holds were not released", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "vendor_block": was, "invariant_violation": "the queue is bound before any footer edge",
		})
		return
	}
	queue.OnVendorServes(ws)
}

// statusChangedForwarder carries the footer's status edge to the roster,
// which is built after the footer because it takes the footer as its status
// source.
type statusChangedForwarder struct {
	latebound.Ref[sidebar.Resolver]
	log dlog.Logger
}

// StatusChanged tells the roster the workspace's footer status moved, or every
// workspace's for the empty id (footer.WithStatusChanged).
func (f *statusChangedForwarder) StatusChanged(ws ids.WorkspaceID) {
	roster, ok := f.Load()
	if !ok {
		f.log.Error("daemon.cmd.status_changed", "the footer's status moved before the roster was wired; the row did not re-project it", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "invariant_violation": "the roster is bound before any footer edge",
		})
		return
	}
	roster.FooterStatusChanged(ws)
}

// shimHoldForwarder carries the roster's shim hold changes to the cache
// keeper, which is built after the roster.
type shimHoldForwarder struct {
	latebound.Ref[CacheKeeper]
	log dlog.Logger
}

// ShimHoldChanged tells the keeper workspace WS's shim hold moved.
func (f *shimHoldForwarder) ShimHoldChanged(ws ids.WorkspaceID) {
	keeper, ok := f.Load()
	if !ok {
		f.log.Error("daemon.cmd.shim_hold_changed", "a shim hold moved before the cache keeper was wired; its stand-down was not reconciled", dlog.Context{
			dlog.KeyWorkspaceID: string(ws), "invariant_violation": "the cache keeper is bound before any roster render",
		})
		return
	}
	keeper.ShimHoldChanged(ws)
}
