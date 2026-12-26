package sidebarapi

import (
	"errors"
	"maps"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/ids"
	frontendv1 "zettel/proto/frontend/v1"
)

// ErrNoEmacsStream is a recency reach reported with no Emacs WatchDaemon
// stream standing: there is no connection for it to belong to.
var ErrNoEmacsStream = errors.New("no Emacs WatchDaemon stream stands, so no recency reach is held")

// RecencyReach is the connected Emacs's recency reach: the gutter each
// workspace's open row carries (frontend.v1.RosterOpenRow.recency_gutter).
// A workspace absent has none.
type RecencyReach map[ids.WorkspaceID]*frontendv1.RosterOpenRowRecencyGutter

// Equal reports whether R and OTHER hold the same gutters.
func (r RecencyReach) Equal(other RecencyReach) bool {
	return maps.EqualFunc(r, other, func(a, b *frontendv1.RosterOpenRowRecencyGutter) bool {
		return proto.Equal(a, b)
	})
}
