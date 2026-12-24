package rollout

import "zettel/daemon/internal/ids"

// takeBack is one workspace's reclaim in progress, and the shim bounces asked
// for while it runs.
type takeBack struct {
	asks []func()
}

// beginTakeBack marks WS as being taken back and answers the call that ends
// it, which makes every shim bounce asked for meanwhile, in order.
//
// THE REGISTRY CAN TAKE NO REPLACEMENT DURING A TAKE-BACK. The move that is
// being undone still stands there, sealed or keeping the workspace drained, so
// a replacement asked for then was refused as moved away or dropped with the
// move. The re-attached shim asks at exactly that time: it restates its build
// and its stale skills the moment it is attached (23 refusals,
// 2026-12-24T02:48).
func (c *controller) beginTakeBack(ws ids.WorkspaceID) (end func()) {
	c.mu.Lock()
	if c.takingBack == nil {
		c.takingBack = map[ids.WorkspaceID]*takeBack{}
	}
	t := &takeBack{}
	c.takingBack[ws] = t
	c.unlock()
	return func() {
		c.mu.Lock()
		delete(c.takingBack, ws)
		asks := t.asks
		c.unlock()
		for _, ask := range asks {
			ask()
		}
	}
}

// deferToTakeBack keeps ASK for the end of WS's take-back and answers true, or
// answers false when none is in progress.
func (c *controller) deferToTakeBack(ws ids.WorkspaceID, ask func()) bool {
	c.mu.Lock()
	defer c.unlock()
	t, ok := c.takingBack[ws]
	if !ok {
		return false
	}
	t.asks = append(t.asks, ask)
	return true
}
