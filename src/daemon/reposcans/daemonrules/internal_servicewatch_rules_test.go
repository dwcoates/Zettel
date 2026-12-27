package daemonrules

import (
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalServicewatchDir is the package these rules hold, under the daemon module's root.
const internalServicewatchDir = "../src/shared/servicewatch"

// watchedServices are the daemon's clients that follow a service's standing
// watch. A new one joins this list in the change that adds it.
var watchedServices = []string{"internal/wifirpc", "internal/newsdigestfront", "internal/loginrpc", "internal/chessboardrpc"}

// TestEveryServicesWatchIsFollowedThroughServicewatch pins every client to the
// one follow: a client that reopened its watch, judged whether the service
// answered, or paced a shortage by hand would drift from the others in what
// ends the follow and what is recorded.
func TestEveryServicesWatchIsFollowedThroughServicewatch(t *testing.T) {
	sourcescan.InPackage(t, internalServicewatchDir)
	for _, dir := range watchedServices {
		t.Run(dir, func(t *testing.T) {
			// Act
			shared := sourcescan.Count(t, dir, "servicewatch.Watch[")
			byHand := map[string]int{}
			for _, call := range []string{"hostshortage.NewRetry(", "stream.ResponseHeader()"} {
				byHand[call] = sourcescan.Count(t, dir, call)
			}

			// Assert
			if shared != 1 {
				t.Errorf("%s follows %d watches through servicewatch, want its one", dir, shared)
			}
			for call, n := range byHand {
				if n != 0 {
					t.Errorf("%s calls %s %d times by hand, outside %s", dir, call, n, internalServicewatchDir)
				}
			}
		})
	}
}
