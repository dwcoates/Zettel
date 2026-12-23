package wsm

import (
	"context"
	"database/sql"
	"errors"

	"zettel/daemon/internal/dlog"
)

// QueueContextOptimization is what one repository's merge queue does to the
// context of a workspace entering it (daemon/internal/merge's
// enqueuecompaction.go). Each half is on unless the repository turned it off
// (owner ruling, 2026-12-23).
type QueueContextOptimization struct {
	// Compaction is the compaction of the entering workspace's conversation.
	Compaction bool
	// ModelSwitch is the switch of its session to the queue's own model.
	ModelSwitch bool
}

// queueContextDDL is the layout-266 addition: which halves of the queue's
// context optimization a repository turned off, on the row that already holds
// its queue's pause. IT IS ADDITIVE: the previous build neither reads nor
// writes these columns.
const queueContextDDL = `
ALTER TABLE merge_queue_repos ADD COLUMN enqueue_compaction_off INTEGER NOT NULL DEFAULT 0;
ALTER TABLE merge_queue_repos ADD COLUMN enqueue_model_switch_off INTEGER NOT NULL DEFAULT 0;
`

// SetQueueContextOptimization records what one repository's queue does to the
// context of a workspace entering it.
func (s *store) SetQueueContextOptimization(ctx context.Context, repo RepoKey, to QueueContextOptimization) error {
	const op = "daemon.wsm.set_queue_context_optimization"
	key, err := s.normalizedRepoKey(op, repo, dlog.Context{"repo": string(repo)})
	if err != nil {
		return err
	}
	return s.write(ctx, op, dlog.Context{"repo": string(key), "compaction": to.Compaction, "model_switch": to.ModelSwitch}, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO merge_queue_repos (repo_key, paused, enqueue_compaction_off, enqueue_model_switch_off) VALUES (?, 0, ?, ?)
			 ON CONFLICT(repo_key) DO UPDATE SET enqueue_compaction_off = excluded.enqueue_compaction_off, enqueue_model_switch_off = excluded.enqueue_model_switch_off`,
			key, !to.Compaction, !to.ModelSwitch)
		return err
	})
}

// QueueContextOptimizationOf answers what one repository's queue does to the
// context of a workspace entering it. A repository with no row turned nothing
// off, answered without an error.
func (s *store) QueueContextOptimizationOf(ctx context.Context, repo RepoKey) (QueueContextOptimization, error) {
	const op = "daemon.wsm.queue_context_optimization"
	key, err := s.normalizedRepoKey(op, repo, dlog.Context{"repo": string(repo)})
	if err != nil {
		return QueueContextOptimization{}, err
	}
	var compactionOff, modelSwitchOff bool
	err = s.read(ctx, op, dlog.Context{"repo": string(key)}, func(ctx context.Context) error {
		err := s.q(ctx).QueryRowContext(ctx,
			`SELECT enqueue_compaction_off, enqueue_model_switch_off FROM merge_queue_repos WHERE repo_key = ?`, key).Scan(&compactionOff, &modelSwitchOff)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return QueueContextOptimization{}, err
	}
	return QueueContextOptimization{Compaction: !compactionOff, ModelSwitch: !modelSwitchOff}, nil
}
