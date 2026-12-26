package prompthandler

import (
	"context"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
)

// State is what a submitted prompt reads and writes of the daemon's durable
// state before the queue takes it. The state client is one (internal/wsm, whose
// DB says what each method promises).
type State interface {
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	TakeOwedContextSummary(ctx context.Context, id ids.WorkspaceID) (string, bool, error)
	RestoreOwedContextSummary(ctx context.Context, id ids.WorkspaceID, summary string) error
	TakeOwedRevisions(ctx context.Context, id ids.WorkspaceID) ([]promptstate.OwedRevision, error)
	RestoreOwedRevisions(ctx context.Context, id ids.WorkspaceID, owed []promptstate.OwedRevision) error
	TakeOwedRename(ctx context.Context, id ids.WorkspaceID) (string, bool, error)
	RestoreOwedRename(ctx context.Context, id ids.WorkspaceID, name string) error
	ClaimIdempotencyKey(ctx context.Context, id ids.WorkspaceID, key string, turn ids.TurnID) (promptstate.IdempotencyClaim, error)
	AcceptIdempotencyKey(ctx context.Context, id ids.WorkspaceID, key string, turn ids.TurnID) error
	SubmissionAccepted(ctx context.Context, id ids.WorkspaceID, key string) (bool, error)
	TreeWrapColumns(ctx context.Context, id ids.WorkspaceID) (uint32, bool, error)
	StampUserAttention(ctx context.Context, kind viewstate.AttentionKind, target string, at time.Time) error
}
