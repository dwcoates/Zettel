package daemonrules

import (
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalSlackwatchDir is the package these rules hold, under the daemon module's root.
const internalSlackwatchDir = "../src/services/watcher/internal/slackwatch"

// TestEveryWatcherNoticeSubmitsThroughTheWatchersComposer holds the
// Watcher's notifiers to its one shape: the pull-request watcher's notices
// and the Slack digest each submit through watcherhost.Composer, and none
// calls the host's SubmitNotice by hand.
func TestEveryWatcherNoticeSubmitsThroughTheWatchersComposer(t *testing.T) {
	sourcescan.InPackage(t, internalSlackwatchDir)
	for _, file := range []string{"digest.go", "../prwatch/poller.go"} {
		t.Run(file, func(t *testing.T) {
			// Arrange
			raw, err := repofiles.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			source := string(raw)

			// Assert
			if !strings.Contains(source, "watcherhost.Composer{") {
				t.Errorf("%s does not submit through watcherhost.Composer", file)
			}
			if strings.Contains(source, ".SubmitNotice(") {
				t.Errorf("%s submits a notice to the host by hand", file)
			}
		})
	}
}
