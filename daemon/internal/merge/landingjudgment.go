package merge

import (
	"context"
	"fmt"
	"slices"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// This file is HOW A LANDING'S DEPLOY ENDED, told to whoever waits for it. A
// landing in a repository whose deploys the merge queue lead checks is running
// once its deploy rolled out, so a parent's one update about its one-shot
// child's landing waits for that end and is told from there, never by a poll or
// a delay (owner ruling, 2026-12-25: a deploy that happened needs no approval to
// have happened; what its check finds is fixed by a landing of its own).
//
// A CHECK'S RELEASE TELLS WHAT NO ENDING TOLD: a deploy whose ending was never
// recorded, or a daemon's crash, which is no deploy, leaves its landings to the
// release of the check that covers them.
//
// THE LANDINGS IT COVERS are taken from the landings' own durable record (wsm
// merge_landings): every landing recorded at or before the deploy's start that
// was not told yet, marked told as they are taken (TakeUnjudgedMergeLandings),
// so each landing is told once (2026-12-14: every release re-told every landing
// ever recorded, and the purged ones among them failed to read, 902 times in two
// releases). A take that failed marks nothing and tells no one, so the next
// deploy covers them.

const opJudgment = "daemon.merge.judgment"

// DeployJudgment is how the deploy that carried its landings ended.
type DeployJudgment struct {
	// Repo is the checked repository's queue key.
	Repo mergestate.RepoKey
	// Landed are the workspaces whose landings the deploy carried.
	Landed []ids.WorkspaceID
	// Deployed reports that the build carrying them runs. False is a rollout
	// that stopped short, or a check released as escalated whose deploy's
	// ending was never recorded.
	Deployed bool
	// Outcome is how the deploy ended (deploystate.DeployEnding), or how its check did
	// (DeployCheck*) when no ending was recorded.
	Outcome string
}

// DeployJudgments is told each verdict. DeployJudged must not block.
type DeployJudgments interface {
	DeployJudged(j DeployJudgment)
}

// deployedOutcome reports whether a deploy that ended OUTCOME, or whose check
// did, runs what it carried. An outcome that is none of these is a broken
// invariant.
func deployedOutcome(outcome string) bool {
	switch outcome {
	case string(deploystate.DeployFinished), DeployCheckApproved, DeployCheckUnchanged, DeployCheckQuiet, DeployCheckUnchecked:
		return true
	case string(deploystate.DeployStoppedShort), DeployCheckEscalated:
		return false
	}
	panic(fmt.Sprintf("merge: a deploy ended as %q, which does not say whether it runs", outcome))
}

// deployEnded tells the landings the deploy of REPO that began AT carried that it
// ended as ENDING. A crash is no deploy: its landings wait for its check's release.
func (o *orchestrator) deployEnded(ctx context.Context, repo mergestate.RepoKey, at time.Time, ending deploystate.DeployEnding) {
	if ending == deploystate.DaemonCrashed {
		return
	}
	o.judgeLandings(ctx, repo, deploystate.DeployCheck{OwedAt: at}, string(ending))
	// ITS END LETS THE NEXT BATCH BE GOT READY, when it started no daemon
	// (letsPrepare).
	o.kick(repo)
}

// judgeLandings tells how the deploy the check M of REPO is of ended, as OUTCOME,
// to every workspace whose landing it carried and that was not told yet. A failed
// read is recorded at ERROR, and no one is told: the next deploy covers them.
func (o *orchestrator) judgeLandings(ctx context.Context, repo mergestate.RepoKey, m deploystate.DeployCheck, outcome string) {
	deployed := deployedOutcome(outcome)
	fields := dlog.Context{"repo": string(repo), "outcome": outcome, "owed_at": m.OwedAt.UTC().Format(time.RFC3339Nano)}
	landings, err := o.deps.DB.TakeUnjudgedMergeLandings(ctx, repo, m.OwedAt, o.deps.Now())
	if err != nil {
		o.deps.Log.Global().Error(opJudgment, "could not take the landings the deploy carried; their parents are not told how it ended, and the next deploy covers them", dlog.WithCause(fields, err))
		return
	}
	seen := map[ids.WorkspaceID]bool{}
	var landed []ids.WorkspaceID
	for _, landing := range landings {
		if landing.Workspace == "" || seen[landing.Workspace] {
			continue
		}
		seen[landing.Workspace] = true
		landed = append(landed, landing.Workspace)
	}
	if len(landed) == 0 {
		return
	}
	o.deps.Log.Global().Info(opJudgment, "told the landings the deploy carried how it ended", withField(fields, "landed", len(landed)))
	o.deps.Judgments.DeployJudged(DeployJudgment{Repo: repo, Landed: landed, Deployed: deployed, Outcome: outcome})
}

// LandingAwaitsJudgment implements Orchestrator.
func (o *orchestrator) LandingAwaitsJudgment(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	const what = "whether a landing awaits its deploy's end"
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	record, err := o.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return false, fmt.Errorf("merge: reading %s's workspace to find %s: %w", ws, what, err)
	}
	queues, err := o.registeredQueues(ctx, opJudgment)
	if err != nil {
		return false, fmt.Errorf("merge: listing the queues to find %s of %s: %w", what, ws, err)
	}
	for _, queue := range queues {
		if queue.repository.ID != record.Repo {
			continue
		}
		key := queue.key
		_, checked, err := o.checkedQueueOf(ctx, key)
		if err != nil || !checked {
			return false, err
		}
		awaits, err := o.deps.DB.UnjudgedLandingOf(ctx, key, ws)
		if err != nil {
			return false, err
		}
		if !awaits {
			if awaits, err = o.landedInBatch(ctx, key, ws); err != nil {
				return false, err
			}
		}
		if awaits {
			o.deps.Log.Global().Info(opJudgment, "a landing awaits its deploy's end", fields)
		}
		return awaits, nil
	}
	return false, fmt.Errorf("merge: %s's repository %s is not registered", ws, record.Repo)
}

// landedInBatch reports whether WS's landing on REPO was its batch's, which its
// deploy's end tells even when that came first: a batch's merges conclude one
// after another, so the last may conclude past it, and is not told twice.
func (o *orchestrator) landedInBatch(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) (bool, error) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, repo)
	if err != nil {
		return false, err
	}
	batch := mode.LandedBatchOf(ws)
	if batch == nil {
		return false, nil
	}
	landings, _, err := o.deps.DB.MergeLandingsIn(ctx, repo, batch.LandedAt, o.deps.Now())
	return slices.ContainsFunc(landings, func(l mergestate.MergeLanding) bool { return l.Workspace == ws }), err
}
