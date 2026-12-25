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
// queue back mid-batch, reads the batch's finish as an ordinary finish of the
// lead's and its merges as ordinary merges in line.
const queueBatchingDDL = `
CREATE TABLE merge_queue_batching (
  repo_key   TEXT PRIMARY KEY,
  enabled    INTEGER NOT NULL DEFAULT 0,
  state      TEXT NOT NULL DEFAULT '{}',
  updated_at INTEGER NOT NULL
);
`

// QueueBatching is one repository's batching mode: the switch, and what the
// mode remembers. A repository that never turned it on reads as the zero value.
type QueueBatching struct {
	// Enabled is the switch.
	Enabled bool `json:"-"`
	// Told are the merges the lead was last told wait in line, so the next
	// request names only what changed since. Empty tells it every one.
	Told []BatchTold `json:"told,omitempty"`
	// PassedOver counts, by workspace, the batches a waiting merge was left out
	// of since it joined the line.
	PassedOver map[WorkspaceID]int `json:"passed_over,omitempty"`
	// Alone are the merges of a batch that was taken apart, each to be landed
	// in a batch of its own.
	Alone []WorkspaceID `json:"alone,omitempty"`
	// Direct are the merges that take the queue's ordinary path while the mode
	// is on: ones the main branch carries already, which only conclude, and ones
	// no lead could be had to batch.
	Direct []WorkspaceID `json:"direct,omitempty"`
	// Request is the choice the lead was asked for, nil when none stands.
	Request *BatchRequest `json:"request,omitempty"`
	// Batch is the batch being landed, nil when none is.
	Batch *QueueBatch `json:"batch,omitempty"`
}

// Prune forgets what the mode remembers of merges STANDING says stand in line no
// more. What the lead was told stays, so its next request says what left.
func (m *QueueBatching) Prune(standing func(WorkspaceID) bool) {
	gone := func(ws WorkspaceID) bool { return !standing(ws) }
	m.Alone = slices.DeleteFunc(m.Alone, gone)
	m.Direct = slices.DeleteFunc(m.Direct, gone)
	for ws := range m.PassedOver {
		if gone(ws) {
			delete(m.PassedOver, ws)
		}
	}
}

// BatchTold is a merge the lead was told of.
type BatchTold struct {
	Workspace WorkspaceID `json:"workspace"`
	Name      string      `json:"name"`
}

// BatchRequest is a choice of the next batch asked of the lead.
type BatchRequest struct {
	// Turn is the lead's turn the request was given as.
	Turn TurnID `json:"turn"`
	// AskedAt is when it was asked, and asked again when reminded.
	AskedAt time.Time `json:"asked_at"`
	// Reminded is whether the lead was asked a second time.
	Reminded bool `json:"reminded,omitempty"`
}

// QueueBatch is the merges landed together, in landing order.
type QueueBatch struct {
	// Members are the merges, in landing order. Never empty.
	Members []BatchMember `json:"members"`
	// Why is the reason the lead gave, empty for a batch the daemon made.
	Why string `json:"why,omitempty"`
	// ByLead is whether the lead chose it, rather than the daemon.
	ByLead bool `json:"by_lead,omitempty"`
	// ChosenAt is when it was chosen.
	ChosenAt time.Time `json:"chosen_at"`
	// Started is whether the batch was put in the lead's worktree, its finish
	// (RemediationFinish) carrying it from there.
	Started bool `json:"started,omitempty"`
	// Base is the main branch's tip the members were brought together on. Empty
	// has them brought together from the main branch's tip, whatever the lead's
	// worktree holds.
	Base string `json:"base,omitempty"`
	// Kept is the ref holding what an earlier bringing together came to, the
	// lead's repairs included, empty when nothing was given up.
	Kept string `json:"kept,omitempty"`
	// Resolving names what the conflict the lead was handed came in with: a
	// member, or the main branch. Empty when no conflict stands.
	Resolving string `json:"resolving,omitempty"`
	// ConflictRounds counts the conflicts handed to the lead, and FixRounds
	// every other repair.
	ConflictRounds int `json:"conflict_rounds,omitempty"`
	FixRounds      int `json:"fix_rounds,omitempty"`
	// Reminded is whether the lead, stopped at a repair without an answer, was
	// asked again since the repair was handed to it.
	Reminded bool `json:"reminded,omitempty"`
	// Dissolving is why the batch is being taken apart, empty while it is not:
	// recorded before its finish ends, so a cut one is finished being taken
	// apart. GivenUp is whether that is for a failure nobody repaired.
	Dissolving string `json:"dissolving,omitempty"`
	GivenUp    bool   `json:"given_up,omitempty"`
	// LandedHead is the commit the batch landed as, empty before it lands.
	LandedHead string `json:"landed_head,omitempty"`
	// LandedAt is when it landed: the landing instant of every member, which
	// concludes only once the batch's deploy is approved. Zero before the batch
	// lands, and for one a build before this field landed.
	LandedAt time.Time `json:"landed_at,omitzero"`
}

// BatchMember is one merge of a batch as it stood when it was chosen.
type BatchMember struct {
	Workspace WorkspaceID `json:"workspace"`
	Name      string      `json:"name"`
	Branch    string      `json:"branch"`
	// Head is the commit brought into the batch, empty before it is.
	Head string `json:"head,omitempty"`
	// Part and ChangelogLine are how the merge moves the version, empty for one
	// whose request named neither.
	Part          string `json:"part,omitempty"`
	ChangelogLine string `json:"changelog_line,omitempty"`
	// EnqueuedAt is when the merge joined its queue.
	EnqueuedAt time.Time `json:"enqueued_at"`
}

// Has reports whether WS is a member of the batch; false for no batch.
func (b *QueueBatch) Has(ws WorkspaceID) bool {
	return b != nil && slices.ContainsFunc(b.Members, func(m BatchMember) bool { return m.Workspace == ws })
}

// UnderWay reports whether the batch is in the lead's worktree and has not
// landed: the lead's finish is this batch's, never a fix of its own.
func (b *QueueBatch) UnderWay() bool { return b != nil && b.Started && b.LandedHead == "" }

// Landed reports whether the batch landed and its members only conclude.
func (b *QueueBatch) Landed() bool { return b != nil && b.LandedHead != "" }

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
		if mode.Batch != nil && len(mode.Batch.Members) == 0 {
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
