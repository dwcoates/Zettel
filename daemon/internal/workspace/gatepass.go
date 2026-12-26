package workspace

import (
	"context"
	"fmt"

	"zettel/daemon/internal/ids"
)

// awaitServed waits, within the rollout's adoption bound, until this daemon
// has adopted WS or is known not to serve it, and answers whether it serves
// WS and whether there was an adoption to wait for.
func (v *verbs) awaitServed(ctx context.Context, ws ids.WorkspaceID) (served, waited bool, err error) {
	first, err := v.deps.Ownership.Standing(ctx, ws)
	if err != nil {
		return false, false, fmt.Errorf("read the serving standing of %s: %w", ws, err)
	}
	waited = first == StandingNotYetAdopted
	reached, err := v.deps.Ownership.AwaitAdopted(ctx, ws)
	if err != nil {
		return false, waited, fmt.Errorf("await the adoption of %s: %w", ws, err)
	}
	switch reached {
	case StandingOwned:
		return true, waited, nil
	case StandingTransferringAway:
		return false, waited, nil
	}
	return false, waited, fmt.Errorf("the adoption wait of %s ended at the standing %d", ws, reached)
}
