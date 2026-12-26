package main

import "zettel/daemon/internal/diskspace"

// delivering is the part of the prompt queue that says whether it is sending
// anything (promptqueue.StandDownGuard).
type delivering interface{ AnyDelivering() bool }

// startingSessions is the part of the session fleet that says whether any session
// starts (workspace.Fleet).
type startingSessions interface{ AnyStartUnderWay() bool }

// landing is the part of the merge orchestrator that says whether a merge lands
// (merge.Orchestrator).
type landing interface{ AnyLanding() bool }

// atWork names what is at work now that the compaction of the state database
// would hold up, "" when the moment is quiet (statespace.Deps.Working).
func atWork(prompts delivering, sessions startingSessions, merges landing) string {
	switch {
	case prompts.AnyDelivering():
		return "a prompt is being sent"
	case sessions.AnyStartUnderWay():
		return "a session is starting"
	case merges.AnyLanding():
		return "a merge is landing"
	default:
		return ""
	}
}

// freeBytes answers the bytes free on the volume DIR lies on
// (statespace.Deps.Free).
func freeBytes(dir string) (uint64, error) {
	volume, err := diskspace.Of(dir)
	return volume.FreeBytes, err
}
