package landingreports

import (
	"context"

	"zettel/daemon/internal/state/deploystate"
)

// ReportStore is the landing reports owed and paid. The state client is one
// (internal/wsm, whose DB says what each method promises).
type ReportStore interface {
	CoverUndeployedLandings(ctx context.Context) (int, error)
	TakeDeployedLandings(ctx context.Context, coveredOnly bool) ([]deploystate.UndeployedLanding, error)
	CoverDeployingLandings(ctx context.Context) (deploystate.CoveredLandings, error)
}
