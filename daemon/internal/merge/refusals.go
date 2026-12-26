package merge

import (
	"fmt"
	"zettel/daemon/internal/dlog"

	"zettel/daemon/internal/ids"
	"zettel/logging/logsite"
)

// This file holds the merge orchestrator's PRE-STATE refusals.
//
// Enqueue refuses before it records anything: an unmergeable workspace leaves
// no enqueuing→failed trail, because there is no state to stamp yet. Each
// refusal is a typed value carrying the ARM NAME the contract owes it, and the
// server maps that name onto the arm of whichever rpc it is answering — the
// same refusal is `MergeWorkspaceError.already_queued` under MergeWorkspace and
// `UpdateMergeQueueError.no_such_queued_merge` under UpdateMergeQueue, so the
// per-rpc choice belongs to the handler and the CAUSE belongs here. Every arm
// below landed in landing 4; none of them owes an ERROR-ARMS.md row.

// The arm names, spelled exactly as the landed `<Rpc>Error` oneof arms spell
// them.
const (
	// ArmUnknownBranch refuses an async request whose branch does not exist
	// (CreateWorkspaceError.async_merge_unknown_branch).
	ArmUnknownBranch = "async_merge_unknown_branch"
)

// refuse builds a refusal for one workspace.
func refuse(arm string, ws ids.WorkspaceID, format string, args ...any) *RefusalError {
	return &RefusalError{Arm: arm, Workspace: ws, Reason: fmt.Sprintf(format, args...)}
}

// logRefusal records a typed refusal answered to its caller, at INFO. THE
// CALLER ACTS ON THE ARM, so a refusal is an outcome of the request and not a
// condition to remediate: recorded at WARN, an agent retrying with
// `-changelog-line`, or picking another merge name, put a warning in the logs
// for every ordinary answer (2026-10-25). An invariant a request breaks is
// not a refusal, and stays an ERROR at its site.
func logRefusal(log dlog.Logger, op string, message logsite.Message, fields dlog.Context, refusal error) {
	log.Log(dlog.LevelInfo, op, message, withField(fields, "error", refusal.Error()))
}
