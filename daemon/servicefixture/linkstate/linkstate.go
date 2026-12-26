// Package linkstate re-exports what a service's tests take from the daemon's
// linkstate package. Only tests import it.
package linkstate

import src "zettel/daemon/internal/state/linkstate"

type (
	LinkSet = src.LinkSet
)
