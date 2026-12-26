package main

import (
	"context"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/desktopnotify"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/server"
	"zettel/daemon/internal/state/workspacestate"
)

// serverBanners is the desktop notifier as the server asks for it. The server
// names the focus by the methods it calls (server.EditorFocus) and links no
// notifier, so the focus this answers is the notifier's own, the one every
// banner is decided on, and the server can be handed no other.
type serverBanners struct{ *desktopnotify.Notifier }

// Focus is Emacs's desktop focus, the notifier's own.
func (b serverBanners) Focus() server.EditorFocus { return b.Notifier.Focus() }

// serverWithheld is server.Deps.Withheld: which of the records the daemon runs
// nothing for, by the one filter every bring-up shares, the roster's folds and
// its LIVE visibility.
func serverWithheld(repos bringup.RepositoryLister, live bringup.LiveVisibility, log dlog.Logger) func(context.Context, []workspacestate.Workspace) ([]workspacestate.Workspace, error) {
	return func(ctx context.Context, records []workspacestate.Workspace) ([]workspacestate.Workspace, error) {
		_, withheld, err := bringup.OnlyVisible(ctx, repos, sidebar.ArrangementFolds, log, bringup.WithLiveVisibility(records, live))
		return withheld, err
	}
}
