package promptqueue

import (
	"context"
	"time"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// State is the daemon's durable state as the prompt queue reads and writes it:
// the turns and their closes, the held prompts, and the holds that gate them.
// The state client is one (internal/wsm, whose DB says what each method
// promises).
type State interface {
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
	Session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, bool, error)
	RecordWork(ctx context.Context, id ids.WorkspaceID, at time.Time, cause workspacestate.WorkCause) error
	Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error)
	PutHeldPrompt(ctx context.Context, h promptstate.HeldPrompt) error
	UpdateHeldPromptClassification(ctx context.Context, turn ids.TurnID, c promptstate.Classification) error
	SetHeldPromptSentNow(ctx context.Context, turn ids.TurnID, mark *promptstate.SentNow) error
	RetireVerdictsJudgedAgainst(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (int64, error)
	UpdateHeldPromptHold(ctx context.Context, turn ids.TurnID, h *promptstate.HoldKind, scheduleID string) error
	TombstoneHeldPrompt(ctx context.Context, turn ids.TurnID, why promptstate.Tombstone) error
	TombstoneHeldPrompts(ctx context.Context, turns []ids.TurnID, why promptstate.Tombstone) error
	ReplaceHeldPromptSaid(ctx context.Context, turn ids.TurnID, said *conversationv1.UserSaid) error
	CoalesceHeldPrompts(ctx context.Context, c promptstate.Coalescence) error
	HeldPromptByTurn(ctx context.Context, turn ids.TurnID) (promptstate.HeldPrompt, bool, error)
	HeldPrompts(ctx context.Context, id ids.WorkspaceID) ([]promptstate.HeldPrompt, error)
	AllHeldPrompts(ctx context.Context) ([]promptstate.HeldPrompt, error)
	PutArrivalWait(ctx context.Context, w promptstate.ArrivalWait) error
	DeleteArrivalWait(ctx context.Context, turn ids.TurnID) (bool, error)
	ArrivalWaits(ctx context.Context, id ids.WorkspaceID) ([]promptstate.ArrivalWait, error)
	AllArrivalWaits(ctx context.Context) ([]promptstate.ArrivalWait, error)
	SpendGatePasses(ctx context.Context, turns []ids.TurnID) error
	PutTurn(ctx context.Context, t promptstate.Turn) error
	CloseTurn(ctx context.Context, turn ids.TurnID, at time.Time, how promptstate.TurnClose) error
	TakeBackTurn(ctx context.Context, id ids.WorkspaceID, turn ids.TurnID) error
	OpenTurns(ctx context.Context, id ids.WorkspaceID) ([]promptstate.Turn, error)
	ClaimDisplacedTurn(ctx context.Context, turn ids.TurnID, resubmittedAs ids.TurnID, at time.Time) (promptstate.DisplacedClaim, error)
	OweResumption(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, at time.Time) error
	ClaimResumptions(ctx context.Context, ws ids.WorkspaceID, resumedAs ids.TurnID, at time.Time) (int, error)
	OwedTurns(ctx context.Context, ws ids.WorkspaceID) ([]ids.TurnID, error)
	CloseOrphans(ctx context.Context, id ids.WorkspaceID, at time.Time, cut promptstate.OrphanCut) (promptstate.OrphanReport, error)
	RecordTurnSuccession(ctx context.Context, m promptstate.TurnSuccession) error
	DrainSchedule(ctx context.Context) (*deploystate.DrainSchedule, error)
	Turn(ctx context.Context, id ids.WorkspaceID, turn ids.TurnID) (promptstate.Turn, error)
}
