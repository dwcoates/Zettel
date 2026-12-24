package wsm

import (
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/sqlrows"
)

// RefusedByShortage reports whether a state operation failed because the host
// was out of descriptors or memory, so the same operation can succeed a moment
// later. SQLite opens temporary files as it reads and reports a refused open as
// SQLITE_CANTOPEN with no errno; this handle's own files are already open, so
// that code on a live handle is read as the shortage.
func RefusedByShortage(err error) bool {
	return hostshortage.Is(err) || sqlrows.IsCantOpen(err)
}
