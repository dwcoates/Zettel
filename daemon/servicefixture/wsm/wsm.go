// Package wsm re-exports what a service's tests take from the daemon's
// wsm package. Only tests import it.
package wsm

import src "zettel/daemon/internal/wsm"

type (
	DB = src.DB
)

var (
	WithLogger         = src.WithLogger
	WithTemporaryGuard = src.WithTemporaryGuard
	WithWatcherFile    = src.WithWatcherFile
)
