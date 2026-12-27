// Package workspacestate re-exports what a service's tests take from the daemon's
// workspacestate package. Only tests import it.
package workspacestate

import src "zettel/daemon/internal/state/workspacestate"

type (
	Finish        = src.Finish
	RegisterFacts = src.RegisterFacts
	Workspace     = src.Workspace
)

const (
	FinishByAgent    = src.FinishByAgent
	FinishByDaemon   = src.FinishByDaemon
	FinishByMerge    = src.FinishByMerge
	FinishByUser     = src.FinishByUser
	OutcomeAbandoned = src.OutcomeAbandoned
)
