package merge

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	repoconfigv1 "zettel/proto/repoconfig/v1"
)

// A BATCH'S MEDIATOR (owner request, 2026-12-25) is a workspace of its own, named by
// the merge queue lead and made as the lead chooses several merges, or adds the second
// to a batch of one. Its session fixes the batch's tests (fixer); the lead chooses the
// batches and checks the deploys. It never merges: its worktree holds nothing, and
// each repair is made in the worktree of the batch's merge it is for.
//
//   - IT IS THE LEAD'S CHILD, and the lead is told nothing of its turns.
//   - IT CLOSES ONCE NOTHING OF ITS BATCH IS LEFT TO DO: the batch left the queue
//     and the queue goes on, which a landed batch's deploy lets it do only once it
//     is approved (closeMediators).
//   - A BATCH OF ONE HAS NONE (owner ruling, 2026-12-26): its merge's own workspace
//     repairs it. One that shrank to a single merge keeps the mediator it has.
//   - A BATCH OF SEVERAL WITH NONE IS THE LEAD'S TO REPAIR: only a build that made no
//     mediators chose one.

// BatchMediators makes, takes back and closes the batches' mediators
// (workspace.Verbs).
type BatchMediators interface {
	// Create makes a mediator named NAME in the repository at REPODIR: a child of
	// LEAD that LEAD does not follow, unprompted, on the model and effort AGENT
	// configures. A name that cannot be taken is answered as MediatorNameError.
	Create(ctx context.Context, repoDir string, lead ids.WorkspaceID, name string, agent *repoconfigv1.LeadAgent) (workspacestate.Workspace, error)
	// Undo removes a mediator no batch was given, its worktree and branch with it.
	Undo(ctx context.Context, ws ids.WorkspaceID) error
	// Close closes a mediator whose batch is done, interrupting nothing. One that
	// must stay open for now is answered as MediatorBusyError.
	Close(ctx context.Context, ws ids.WorkspaceID) error
}

// MediatorNameError is a mediator's name that cannot be taken, and Why.
type MediatorNameError struct{ Why string }

func (e *MediatorNameError) Error() string { return e.Why }

// MediatorBusyError is a mediator that cannot close yet, and Why.
type MediatorBusyError struct{ Why string }

func (e *MediatorBusyError) Error() string { return e.Why }

// makeMediator makes the mediator NAME of the batch that lead LEAD of queue Q
// chooses or adds to, which the caller records with the batch or takes back
// (undoMediator). A name another batch goes by is refused.
//
// WHAT IS MADE IS NEVER LOST: the name is recorded before the workspace is made, so
// one a stopped daemon left without its batch is removed by the next making.
//
// The caller holds the queue's mediatorLocks.
func (o *orchestrator) makeMediator(ctx context.Context, q checkedQueue, lead ids.WorkspaceID, name string, fields dlog.Context) (ids.WorkspaceID, error) {
	mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
	if err != nil {
		return "", err
	}
	if batchNamed(&mode, name) != nil {
		return "", refuseBatch(lead, BatchRefusal{Name: fmt.Sprintf("a batch goes by the name %s already", name)})
	}
	if mode.Making != nil {
		if err := o.undoUnrecorded(ctx, q, lead, mode, fields); err != nil {
			return "", err
		}
	}
	if err := o.recordMaking(ctx, q.key, &mergestate.MediatorMaking{Name: name, At: o.deps.Now()}); err != nil {
		return "", err
	}
	agent, _ := deployRole.agent(q.config)
	made, err := o.deps.BatchMediators.Create(ctx, q.repository.Dir, lead, name, agent)
	if err != nil {
		if cleared := o.recordMaking(context.WithoutCancel(ctx), q.key, nil); cleared != nil {
			return "", errors.Join(err, cleared)
		}
		if refused := (*MediatorNameError)(nil); errors.As(err, &refused) {
			return "", refuseBatch(lead, BatchRefusal{Name: refused.Why})
		}
		return "", fmt.Errorf("merge: making the mediator %q of a batch: %w", name, err)
	}
	return made.ID, nil
}

// recordMaking records MAKING as the mediator REPO's queue is making, nil for none.
func (o *orchestrator) recordMaking(ctx context.Context, repo mergestate.RepoKey, making *mergestate.MediatorMaking) error {
	_, err := o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error { m.Making = making; return nil })
	return err
}

// undoMediator takes back mediator WS, which no batch was given; empty for none made.
func (o *orchestrator) undoMediator(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID, fields dlog.Context) error {
	if ws == "" {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if err := o.deps.BatchMediators.Undo(ctx, ws); err != nil {
		return fmt.Errorf("merge: removing the mediator %s no batch was given: %w", ws, err)
	}
	o.deps.Log.Global().Info(opBatching, "removed a mediator no batch was given", withField(fields, "mediator", string(ws)))
	return o.recordMaking(ctx, repo, nil)
}

// undoUnrecorded removes the workspace MODE says a mediator was being made as, when
// a stopped daemon made it and recorded no batch for it.
func (o *orchestrator) undoUnrecorded(ctx context.Context, q checkedQueue, lead ids.WorkspaceID, mode mergestate.QueueBatching, fields dlog.Context) error {
	all, err := o.deps.DB.ListWorkspaces(ctx)
	if err != nil {
		return err
	}
	at := slices.IndexFunc(all, func(ws workspacestate.Workspace) bool {
		return ws.Name == mode.Making.Name && !ws.Finished && ws.Parent != nil && *ws.Parent == lead && !ws.ParentFollows &&
			!ws.CreatedAt.Before(mode.Making.At) && !slices.Contains(mode.Mediators, ws.ID)
	})
	if at < 0 {
		return o.recordMaking(ctx, q.key, nil)
	}
	return o.undoMediator(ctx, q.key, all[at].ID, fields)
}

// mediatorOf answers the workspace that repairs BATCH, reopened when it was closed
// under its batch.
func (o *orchestrator) mediatorOf(ctx context.Context, batch mergestate.QueueBatch, fields dlog.Context) (ids.WorkspaceID, error) {
	record, err := o.deps.DB.Workspace(ctx, batch.Mediator)
	if err != nil {
		return "", fmt.Errorf("merge: reading the mediator %s of a batch: %w", batch.Mediator, err)
	}
	if !record.Finished {
		return record.ID, nil
	}
	if err := o.deps.DeployChecks.Reopen(ctx, record.ID); err != nil {
		return "", fmt.Errorf("merge: reopening the mediator %s of a batch: %w", record.ID, err)
	}
	o.deps.Log.Global().Info(opBatching, "reopened a batch's mediator, closed before its batch was done, to repair it", withField(fields, "mediator", string(record.ID)))
	return record.ID, nil
}

// mediates answers the queue WS is the mediator of a batch of, false for a
// workspace that is none.
func (o *orchestrator) mediates(ctx context.Context, ws ids.WorkspaceID) (mergestate.RepoKey, bool, error) {
	record, err := o.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return "", false, err
	}
	q, found, err := o.queueNamed(ctx, record.Repo, "")
	if err != nil || !found {
		return "", false, err
	}
	mode, err := o.deps.DB.QueueBatchingOf(ctx, q.key)
	return q.key, slices.Contains(mode.Mediators, ws), err
}

// mediatorsDone answers the mediators of MODE no batch of the queue needs any more:
// those of no batch that stands, nor of a landed one with a merge of ENTRIES still
// concluding.
func mediatorsDone(mode mergestate.QueueBatching, entries []mergestate.MergeQueueEntry) []ids.WorkspaceID {
	var done []ids.WorkspaceID
	for _, ws := range mode.Mediators {
		held := mode.Batch != nil && mode.Batch.Mediator == ws ||
			slices.ContainsFunc(mode.Repairing, func(b mergestate.QueueBatch) bool { return b.Mediator == ws }) ||
			slices.ContainsFunc(mode.Landed, func(b mergestate.QueueBatch) bool { return b.Mediator == ws && len(batchMembersIn(b, entries)) > 0 })
		if !held {
			done = append(done, ws)
		}
	}
	return done
}

// closeMediators closes DONE, mediators of REPO's batches with nothing left to do
// (mediatorsDone), each once the turn it runs ends. It is asked by an admission of a
// queue nothing holds, so a landed batch's deploy was approved. One that cannot close
// yet is asked again at the queue's next change.
func (o *orchestrator) closeMediators(repo mergestate.RepoKey, done []ids.WorkspaceID) {
	for _, ws := range done {
		o.mu.Lock()
		closing := o.closingMediators[ws]
		o.closingMediators[ws] = true
		o.mu.Unlock()
		if closing {
			continue
		}
		run := func(ctx context.Context) {
			o.closeMediator(ctx, repo, ws)
			o.mu.Lock()
			delete(o.closingMediators, ws)
			o.mu.Unlock()
		}
		life, leave, entered := o.enterDeployCheck()
		if !entered {
			o.mu.Lock()
			delete(o.closingMediators, ws)
			o.mu.Unlock()
			o.deps.Log.Global().Info(opBatching, deployCheckNotRun, dlog.Context{"repo": string(repo), "mediator": string(ws)})
			return
		}
		if !o.async {
			run(life)
			leave()
			continue
		}
		inflight.Go(func() {
			defer leave()
			run(life)
		})
	}
}

// closeMediator closes mediator WS of a batch of REPO, and forgets it.
func (o *orchestrator) closeMediator(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) {
	log := o.deps.Log.Global()
	fields := dlog.Context{"repo": string(repo), "mediator": string(ws)}
	forget := func() error {
		_, err := o.updateBatching(ctx, repo, func(m *mergestate.QueueBatching) error {
			m.Mediators = slices.DeleteFunc(m.Mediators, func(other ids.WorkspaceID) bool { return other == ws })
			return nil
		})
		return err
	}
	err := func() error {
		record, err := o.deps.DB.Workspace(ctx, ws)
		if errors.Is(err, state.ErrNotFound) || err == nil && record.Finished {
			log.Info(opBatching, "a done batch's mediator was closed already", fields)
			return forget()
		}
		if err != nil {
			return err
		}
		if _, err := o.awaitTurns(ctx, ws); err != nil {
			return err
		}
		if err := o.deps.BatchMediators.Close(ctx, ws); err != nil {
			return err
		}
		log.Info(opBatching, "closed a batch's mediator, its batch done", fields)
		return forget()
	}()
	busy := (*MediatorBusyError)(nil)
	switch {
	case err == nil:
	case cutUnder(ctx, err):
		log.Info(opBatching, "closing a done batch's mediator was cut; the daemon that serves the queue next closes it", dlog.WithCause(fields, err))
	case errors.As(err, &busy):
		log.Info(opBatching, "a done batch's mediator cannot close yet; the queue's next change tries again", withField(fields, "why", busy.Why))
	default:
		if _, standing := o.deps.StandingRefusal(err); standing {
			log.Info(opBatching, "a done batch's mediator is not served by this daemon now; the queue's next change tries again", dlog.WithCause(fields, err))
			return
		}
		log.Error(opBatching, "a done batch's mediator could not be closed; the queue's next change tries again", dlog.WithCause(fields, err))
	}
}
