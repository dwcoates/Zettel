package merge

import (
	"context"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// DroppedCommit implements Orchestrator: WS's own agent declares, from the
// conflict resolution the queue gave it, that its rebase drops COMMIT on
// purpose, saying REASON. The declaration is recorded on the rebase the
// resolution works on (wsm.DeclareDroppedCommit), so it outlives a restart and
// the attempt that made it, and the check of the finished rebase passes over
// that commit's absence (rebaseShortfall). A workspace running no conflict
// resolution of its merge is refused (ArmNoRepairTurn).
func (o *orchestrator) DroppedCommit(ctx context.Context, ws ids.WorkspaceID, commit, reason string) error {
	const op = "daemon.merge.dropped_commit"
	log := o.log(ctx, ws)
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "commit": commit, "reason": reason}
	merge, running, open, err := o.mergeRepairedBy(ctx, ws, []string{conflictRepairOrigin})
	if err != nil {
		log.Error(op, "could not read whether the workspace runs a conflict resolution; the declaration of a dropped commit is not recorded", withField(fields, "error", err.Error()))
		return err
	}
	if !running {
		log.Info(op, "refused a dropped commit's declaration from a workspace running no conflict resolution of its merge", withField(fields, "open_turns", open))
		return refuse(ArmNoRepairTurn, ws, "no conflict resolution of this workspace's merge is running")
	}
	fields["merge"] = string(merge)
	repo, err := o.queueOf(ctx, merge)
	if err != nil {
		log.Error(op, "could not find the queue of the merge whose conflict resolution declared a dropped commit", withField(fields, "error", err.Error()))
		return err
	}
	fields["repo"] = string(repo)
	if err := o.deps.DB.DeclareDroppedCommit(ctx, repo, merge, commit, reason); err != nil {
		log.Error(op, "could not record the conflict resolution's declaration of a dropped commit", withField(fields, "error", err.Error()))
		return err
	}
	log.Info(op, "the merge's conflict resolution declared a commit its rebase drops on purpose", fields)
	return nil
}
