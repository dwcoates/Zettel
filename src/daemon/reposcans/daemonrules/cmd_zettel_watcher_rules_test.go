package daemonrules

import (
	"strings"
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// watcherProtos are the only proto packages the Watcher service may link:
// its own (src/proto/AGENTS.md, "An auxiliary service's protos are its own, and
// import no core package").
var watcherProtos = map[string]bool{
	"zettel/proto/watcher/v1":                  true,
	"zettel/proto/watcher/v1/watcherv1connect": true,
}

// TestTheWatcherServiceLinksNoProtoButItsOwn fails on any proto package in the
// Watcher's closure but the Watcher's: a core proto change must never make the
// service rebuild (src/services/AGENTS.md, "An auxiliary service is isolated from
// the daemon").
func TestTheWatcherServiceLinksNoProtoButItsOwn(t *testing.T) {
	// Arrange
	root := sourcescan.DaemonRoot(t)

	// Act
	deps, err := goListDeps(root)(serviceDir("watcher"))

	// Assert
	if err != nil {
		t.Fatalf("list the Watcher's closure: %v", err)
	}
	own := 0
	for _, dep := range deps {
		switch {
		case watcherProtos[dep]:
			own++
		case strings.HasPrefix(dep, coreProtoImportRoot):
			t.Errorf("the Watcher service links the proto %s", dep)
		}
	}
	if own != len(watcherProtos) {
		t.Fatalf("the closure holds %d of the Watcher's %d protos, so the rule read no closure", own, len(watcherProtos))
	}
}
