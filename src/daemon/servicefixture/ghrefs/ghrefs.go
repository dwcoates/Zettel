// Package ghrefs re-exports what a service's tests take from the daemon's
// ghrefs package. Only tests import it.
package ghrefs

import src "zettel/daemon/internal/ghrefs"

var (
	URLOf = src.URLOf
)
