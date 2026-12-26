// Package prwatch re-exports what the daemon's tests take from the service's
// prwatch package. Only tests import it.
package prwatch

import src "zettel/services/watcher/internal/prwatch"

const (
	LifecycleConfigRel = src.LifecycleConfigRel
)
