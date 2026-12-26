package main

import (
	"context"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/desktopnotify"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/forkpeer"
	"zettel/daemon/internal/h2cclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptroute"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/server"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/workspace"
)

// serverBanners is the desktop notifier as the server asks for it. The server
// names the focus by the methods it calls (server.EditorFocus) and links no
// notifier, so the focus this answers is the notifier's own, the one every
// banner is decided on, and the server can be handed no other.
type serverBanners struct{ *desktopnotify.Notifier }

// Focus is Emacs's desktop focus, the notifier's own.
func (b serverBanners) Focus() server.EditorFocus { return b.Notifier.Focus() }

// forkPeerDeps is what the fork peers are built from: this daemon's standing, the
// two reads of the serving rows, and the bound the workspace verbs give one answer.
func forkPeerDeps(serving promptroute.Serving, elsewhere func(context.Context, ids.WorkspaceID) (string, bool, error), awaitLeft func(context.Context, ids.WorkspaceID, string) error, log dlog.Logger) forkpeer.Deps {
	return forkpeer.Deps{
		Serving: serving, ServingElsewhere: elsewhere, AwaitLeft: awaitLeft,
		Client: h2cclient.Client(), AnswerBound: workspace.DefaultForkAnswerBound, Log: log,
	}
}

// serverWithheld is server.Deps.Withheld: which of the records the daemon runs
// nothing for, by the one filter every bring-up shares, the roster's folds and
// its LIVE visibility. It takes the roster itself, so no other visibility can be
// handed to it.
func serverWithheld(repos bringup.RepositoryLister, roster sidebar.Resolver, log dlog.Logger) func(context.Context, []workspacestate.Workspace) ([]workspacestate.Workspace, error) {
	return func(ctx context.Context, records []workspacestate.Workspace) ([]workspacestate.Workspace, error) {
		_, withheld, err := bringup.OnlyVisible(ctx, repos, sidebar.ArrangementFolds, log, bringup.WithLiveVisibility(records, roster.Visibility))
		return withheld, err
	}
}
