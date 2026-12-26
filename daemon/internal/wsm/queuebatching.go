package wsm

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// queueBatchingDDL is the layout-268 addition: whether a repository's merge
// queue lands its merges in BATCHES the merge queue lead chooses
// (daemon/internal/merge's batching.go), and everything the mode remembers
// between two of its steps, one row per repository that ever turned it on.
//
// IT IS ADDITIVE: a table the previous build never names. That build, taking a
// queue back mid-batch, reads the batch's merges as ordinary merges in line.
const queueBatchingDDL = `
CREATE TABLE merge_queue_batching (
  repo_key   TEXT PRIMARY KEY,
  enabled    INTEGER NOT NULL DEFAULT 0,
  state      TEXT NOT NULL DEFAULT '{}',
  updated_at INTEGER NOT NULL
);
`

// errEmptyBatch refuses a batch of no merge: no batch is a nil one.
var errEmptyBatch = errors.New("wsm: a batch has at least one merge; no batch is a nil one")

// QueueBatchingOf answers one repository's batching mode. A repository with no
// row never turned it on, answered without an error.
func (s *store) QueueBatchingOf(ctx context.Context, repo RepoKey) (QueueBatching, error) {
	const op = "daemon.wsm.queue_batching"
	key, err := s.normalizedRepoKey(op, repo, dlog.Context{"repo": string(repo)})
	if err != nil {
		return QueueBatching{}, err
	}
	var out QueueBatching
	err = s.read(ctx, op, dlog.Context{"repo": string(key)}, func(ctx context.Context) error {
		var err error
		out, err = scanQueueBatching(s.q(ctx).QueryRowContext(ctx, queueBatchingQuery, string(key)))
		return err
	})
	return out, err
}

const queueBatchingQuery = `SELECT enabled, state FROM merge_queue_batching WHERE repo_key = ?`

// scanQueueBatching decodes one row, the zero value for none.
func scanQueueBatching(row *sql.Row) (QueueBatching, error) {
	var (
		out     QueueBatching
		enabled bool
		state   string
	)
	if err := row.Scan(&enabled, &state); errors.Is(err, sql.ErrNoRows) {
		return QueueBatching{}, nil
	} else if err != nil {
		return QueueBatching{}, err
	}
	if err := json.Unmarshal([]byte(state), &out); err != nil {
		return QueueBatching{}, fmt.Errorf("wsm: decode a queue's batching state: %w", err)
	}
	out.Enabled = enabled
	// AN EARLIER BUILD KEPT A LANDED BATCH AT THE HEAD.
	if out.Batch.Landed() {
		out.Landed = append(out.Landed, *out.Batch)
		out.Batch = nil
	}
	return out, nil
}

// UpdateQueueBatching changes one repository's batching mode by CHANGE, which
// is given the mode as it stands, in the one transaction that reads and writes
// it, and answers it as changed. An error CHANGE answers writes nothing and is
// answered as it is.
func (s *store) UpdateQueueBatching(ctx context.Context, repo RepoKey, at time.Time, change func(*QueueBatching) error) (QueueBatching, error) {
	const op = "daemon.wsm.update_queue_batching"
	key, err := s.normalizedRepoKey(op, repo, dlog.Context{"repo": string(repo)})
	if err != nil {
		return QueueBatching{}, err
	}
	var out QueueBatching
	err = s.write(ctx, op, dlog.Context{"repo": string(key)}, func(ctx context.Context, tx *sql.Tx) error {
		mode, err := scanQueueBatching(tx.QueryRowContext(ctx, queueBatchingQuery, string(key)))
		if err != nil {
			return err
		}
		if err := change(&mode); err != nil {
			return err
		}
		if mode.Batch != nil && len(mode.Batch.Members) == 0 ||
			slices.ContainsFunc(mode.Repairing, func(b QueueBatch) bool { return len(b.Members) == 0 }) {
			return errEmptyBatch
		}
		state, err := json.Marshal(mode)
		if err != nil {
			return fmt.Errorf("wsm: encode a queue's batching state: %w", err)
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO merge_queue_batching (repo_key, enabled, state, updated_at) VALUES (?, ?, ?, ?)
			 ON CONFLICT(repo_key) DO UPDATE SET enabled = excluded.enabled, state = excluded.state, updated_at = excluded.updated_at`,
			string(key), mode.Enabled, string(state), sqlrows.Nanos(at))
		out = mode
		return err
	})
	if err != nil {
		return QueueBatching{}, err
	}
	return out, nil
}

// listQueueMediators reads the mediators every repository's batches still hold
// (QueueBatching.Mediators), by repository and then as each queue holds them.
func listQueueMediators(ctx context.Context, q sqlrows.Querier) ([]WorkspaceID, error) {
	return sqlrows.ListRows(ctx, q, `SELECT mediator.value FROM merge_queue_batching, json_each(merge_queue_batching.state, '$.mediators') AS mediator
		ORDER BY repo_key, mediator.key`, func(row interface{ Scan(...any) error }) (WorkspaceID, error) {
		var id WorkspaceID
		err := row.Scan(&id)
		return id, err
	})
}
