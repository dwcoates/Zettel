// Package wsmtest re-exports what a service's tests take from the daemon's
// wsmtest package. Only tests import it.
package wsmtest

import src "zettel/daemon/internal/wsm/wsmtest"

var (
	FreshFile = src.FreshFile
	OpenFile  = src.OpenFile
)
