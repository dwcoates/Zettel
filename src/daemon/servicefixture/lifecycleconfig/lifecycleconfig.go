// Package lifecycleconfig re-exports what a service's tests take from the daemon's
// lifecycleconfig package. Only tests import it.
package lifecycleconfig

import src "zettel/daemon/internal/lifecycleconfig"

var (
	Parse = src.Parse
)
