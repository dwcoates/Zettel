package workspace

import (
	"context"
	"errors"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/shimapi"
)

// HandedOver answers whether ERR is a HANDOVER rather than a failure: the
// workspace or the bring-up belongs to another daemon now, or this one is
// exiting. Every case is the rollout's ordering, which the caller is answered
// with and acts on; none is something to analyze. Every caller that must tell
// a handover from a failure asks here (a create, a held create's resume, the
// cache keeper's restore), so the set of handover errors cannot drift apart.
func HandedOver(err error) bool {
	if _, refused := StandingRefusal(err); refused {
		return true
	}
	return errors.Is(err, sessionapi.ErrNotServed) ||
		errors.Is(err, shimapi.ErrStandingDown) ||
		errors.Is(err, deployapi.ErrNotYetAdopted) ||
		errors.Is(err, bounce.ErrMovedAway) ||
		errors.Is(err, context.Canceled)
}
