// Package ghclient re-exports what the daemon's tests take from the service's
// ghclient package. Only tests import it.
package ghclient

import src "zettel/services/watcher/internal/ghclient"

var (
	Binary = src.Binary
)
