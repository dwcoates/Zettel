package runtimemetrics

import (
	"testing"
	"time"

	"zettel/daemon/internal/gitclient"
)

func TestAGitProcessIsServedByOperationAndOutcome(t *testing.T) {
	// Arrange.
	s, _ := openSurface(t)

	// Act.
	s.ObserveGitProcess("daemon.gitclient.replay_merge_trees", gitclient.ProcessOK, 30*time.Millisecond)
	s.ObserveGitProcess("daemon.gitclient.replay_merge_trees", gitclient.ProcessCancelled, time.Millisecond)
	body := scrape(t, s)

	// Assert.
	mustContain(t, body,
		`zettel_git_process_seconds_bucket{operation="daemon.gitclient.replay_merge_trees",outcome="ok",le="0.05"} 1`,
		`zettel_git_process_seconds_count{operation="daemon.gitclient.replay_merge_trees",outcome="cancelled"} 1`,
	)
}

func TestTheOffSurfaceCountsNoGitProcess(t *testing.T) {
	// Arrange.
	var s *Surface

	// Act and assert: the off surface takes the process and records nothing.
	s.ObserveGitProcess("daemon.gitclient.replay_merge_trees", gitclient.ProcessOK, time.Millisecond)
}
