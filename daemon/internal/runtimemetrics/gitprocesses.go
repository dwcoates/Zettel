package runtimemetrics

import (
	"time"

	"zettel/daemon/internal/gitclient"
)

// ObserveGitProcess implements gitclient.Meter over the daemon's own surface
// (gitmetrics.Processes). The off surface records nothing.
func (s *Surface) ObserveGitProcess(operation string, outcome gitclient.ProcessOutcome, ran time.Duration) {
	if s == nil {
		return
	}
	s.gitProcesses.ObserveGitProcess(operation, outcome, ran)
}
