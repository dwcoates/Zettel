package wsm

import (
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/sqlrows"
)

// RefusedByShortage reports whether a state operation failed because the host
// was out of descriptors or memory, so the same operation can succeed a moment
// later. SQLite opens temporary files as it reads and reports a refused open as
// SQLITE_CANTOPEN with no errno. This handle's own files are already open, so
// that bare code on a live handle is INFERRED to be the shortage. Its extended
// codes (a directory, a dangling symlink) name lasting causes and are not.
func RefusedByShortage(err error) bool {
	code, ok := sqlrows.ResultCode(err)
	return hostshortage.Is(err) || ok && code == sqlrows.CantOpen
}
