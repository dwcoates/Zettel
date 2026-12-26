package server

import (
	"context"

	frontendv1 "zettel/proto/frontend/v1"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/watchkeys"
	"zettel/daemon/internal/workspacefind"
)

// State is what the server's own answers read and write of the daemon's durable
// state. The state client is one (internal/wsm, whose DB says what each method
// promises).
type State interface {
	bringup.RepositoryLister
	workspacefind.HeadReader

	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	WorkspaceHead(ctx context.Context, id ids.WorkspaceID) (workspacestate.WorkspaceHead, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
	DescendsFrom(ctx context.Context, ws ids.WorkspaceID, ancestor ids.WorkspaceID) (bool, error)
	ReadRegistry(ctx context.Context) (workspacestate.Registry, error)
	CreationJob(ctx context.Context, id ids.WorkspaceID) (workspacestate.CreationJob, bool, error)
	Session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, bool, error)
	Sessions(ctx context.Context) ([]sessionstate.Session, error)
	Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error)
	TurnCloses(ctx context.Context, id ids.WorkspaceID, turns []ids.TurnID) (map[ids.TurnID]promptstate.RecordedClose, error)
	TurnStarts(ctx context.Context) ([]promptstate.TurnStart, error)
	OpenTurns(ctx context.Context, id ids.WorkspaceID) ([]promptstate.Turn, error)
	SubmissionClaimed(ctx context.Context, id ids.WorkspaceID, key string) (bool, error)
	ListWorkspaceSummaries(ctx context.Context) (map[ids.WorkspaceID]workspacestate.WorkspaceSummary, error)
	ListVendorTitles(ctx context.Context) (map[ids.WorkspaceID]string, error)
	RecordTestCases(ctx context.Context, id ids.WorkspaceID, cases []*testrunv1.TestSelection, at int64) error
	TestCasesOf(ctx context.Context, id ids.WorkspaceID) ([]*testrunv1.TestSelection, error)
	ForgetTestCases(ctx context.Context, id ids.WorkspaceID, cases []*testrunv1.TestSelection) (int, error)
	FoldedChildren(ctx context.Context) (map[ids.WorkspaceID]ids.WorkspaceID, error)
	FooterPanel(ctx context.Context, id ids.WorkspaceID) (viewstate.FooterPanel, error)
	SetFooterPanel(ctx context.Context, id ids.WorkspaceID, panel viewstate.FooterPanel) error
	QueueBypass(ctx context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error)
	WorkspaceLinks(ctx context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error)
	PullRequestOwnerOf(ctx context.Context, pr watchkeys.PullRequestKey) (linkstate.PullRequestOwner, bool, error)
	SubscribeWorkspace(ctx context.Context, sub noticestate.WorkspaceSubscription) (bool, error)
	UnsubscribeWorkspace(ctx context.Context, subscriber ids.WorkspaceID, followed ids.WorkspaceID) (bool, error)
	MergeTestsRunOutput(ctx context.Context, id ids.WorkspaceID, rowID string) (*frontendv1.FeedMergeTestsRunPaintedOutput, bool, error)
	PutFeedTextScale(ctx context.Context, scale float64) error
	PutSidebarTextScale(ctx context.Context, scale float64) error
	Turn(ctx context.Context, id ids.WorkspaceID, turn ids.TurnID) (promptstate.Turn, error)
}
