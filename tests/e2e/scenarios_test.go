package e2e

import "testing"

// THE E2E SCENARIOS: every top-level test in this package that builds a
// world (World, the shared World) is one of these.
//
// Each scenario runs its steps in order over the worlds they build, and each
// step owns its own workspaces and reports pass or fail on its own (scenario,
// scenario_test.go). A step is here because it crosses a real process
// boundary no unit test can: the family it proves is named by its `Seam:`
// line, and kit/scans holds the two tables of families that say which cross
// and which are proven by their goldens alone.
//
// New e2e coverage is a new step of the scenario whose subject it extends. A
// new scenario is only for an entirely new, large feature
// (skills/zettel-tests/SKILL.md, "E2E coverage is a step of a
// scenario"). TestEveryWorldBuildingTestIsAScenario holds the line.

// TestTurns is a turn whose card both planes write, and a chat thread's.
//
// Seam: daemon -> shim -> store, sidecar and learn, a turn's card and a chat thread's across every plane
func TestTurns(t *testing.T) {
	scenario(t,
		testSkillInvocation,
		testAChatThreadLivesItsWholeLife,
	)
}

// TestSubagents is detached work that outlives its turn.
//
// Seam: shim and sidecar -> daemon, a prompt's round trip and the detached shell that outlives it
func TestSubagents(t *testing.T) {
	scenario(t,
		testBashDetachedStartAndComplete,
	)
}

// TestDaemonLifecycle is the daemon's stop, the cold gate a crash and a cold
// boot raise, and the store restarted under the session the gate's answer opens.
//
// Seam: daemon -> store, shim and sidecar, the whole process tree across a stop, a crash, a cold boot and a store's restart
func TestDaemonLifecycle(t *testing.T) {
	scenario(t,
		testHostRequestedStopLeavesNoProcessBehind,
		testColdGate,
	)
}

// TestLanding is a deploy over a running stack with the real page mounted on it.
//
// Seam: incumbent daemon -> successor daemon -> webapp, a deploy's handover
func TestLanding(t *testing.T) {
	scenario(t,
		testADeployOverARunningTurnHandsItOverAndEndsNothing,
	)
}
