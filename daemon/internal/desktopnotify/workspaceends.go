package desktopnotify

import (
	"context"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/workspacestate"
)

// BannerDropper lets go of one workspace's held banner (Notifier.Drop).
type BannerDropper interface {
	Drop(ws ids.WorkspaceID, reason string)
}

// EndStore is the state client's writes that close a workspace or take it out
// of the registry.
type EndStore interface {
	MarkFinished(ctx context.Context, id ids.WorkspaceID, closure workspacestate.Finish) error
	Forget(ctx context.Context, id ids.WorkspaceID) (workspacestate.ForgetReport, error)
	RetireRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error)
	ForgetRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error)
}

// DropBannersOnEnd answers the writes that close (MarkFinished) and forget
// (Forget) a workspace, each made through DB and then letting go of the
// workspace's held banner. The composition puts them in front of the whole
// state client's own (wsm.Beneath).
//
// EVERY END REACHES THE BANNERS, NOT ONLY THE ONES A CALLER REMEMBERS. A
// workspace closes from the user's close, a kill, a landed merge and a boot,
// and a landed merge's own banner is raised after its close, so the forget
// that follows lets go of it too. A write that failed recorded nothing, so
// the banner is kept.
func DropBannersOnEnd(db EndStore, banners BannerDropper) *EndObserver {
	return &EndObserver{db: db, banners: banners}
}

// EndObserver is an EndStore that lets go of banners (DropBannersOnEnd).
type EndObserver struct {
	db      EndStore
	banners BannerDropper
}

// MarkFinished records the close, then drops the workspace's banner.
func (o *EndObserver) MarkFinished(ctx context.Context, id ids.WorkspaceID, closure workspacestate.Finish) error {
	if err := o.db.MarkFinished(ctx, id, closure); err != nil {
		return err
	}
	o.banners.Drop(id, "the workspace was closed")
	return nil
}

// Forget records the forget, then drops the workspace's banner.
func (o *EndObserver) Forget(ctx context.Context, id ids.WorkspaceID) (workspacestate.ForgetReport, error) {
	report, err := o.db.Forget(ctx, id)
	if err != nil {
		return report, err
	}
	o.banners.Drop(id, "the workspace was forgotten")
	return report, nil
}

// RetireRepository records the retirement, then drops the banner of every
// workspace that went with the repository.
func (o *EndObserver) RetireRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error) {
	return o.dropRepository(o.db.RetireRepository(ctx, id))
}

// ForgetRepository records the forget, then drops the banner of every
// workspace that went with the repository.
func (o *EndObserver) ForgetRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error) {
	return o.dropRepository(o.db.ForgetRepository(ctx, id))
}

// dropRepository drops the banner of every workspace a repository deletion
// removed. A deletion that failed removed nothing, so every banner is kept.
func (o *EndObserver) dropRepository(report workspacestate.RetireReport, err error) (workspacestate.RetireReport, error) {
	if err != nil {
		return report, err
	}
	for _, ws := range report.Workspaces {
		o.banners.Drop(ws, "the workspace's repository was forgotten")
	}
	return report, nil
}
