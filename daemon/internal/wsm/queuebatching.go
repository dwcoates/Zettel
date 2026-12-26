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
	// Ending are the merges in line that only end: ones the main branch carries
	// already, which conclude, and ones that cannot be merged at all, which fail
	// as any merge does. No batch holds them.
	Ending []WorkspaceID `json:"ending,omitempty"`
	// Bases are, by workspace, what a merge's own commits stand on while its
	// branch stands rebased on another merge of a batch, which the main branch
	// may never carry.
	Bases map[WorkspaceID]BatchBase `json:"bases,omitempty"`
	// Rebased are the merges the queue rebased, the newest last, so a branch cut from
	// one of them does not replay its commits again. A landed one is kept too.
	Rebased []RebasedMerge `json:"rebased,omitempty"`
	// Ended is the last batch that ended without landing, told to the lead with
	// its next request; nil when there is nothing to tell.
	Ended *BatchEnded `json:"ended,omitempty"`
	// Request is the choice the lead was asked for, nil when none stands.
	Request *BatchRequest `json:"request,omitempty"`
	// Batch is the batch at the head of the queue, nil when none is.
	Batch *QueueBatch `json:"batch,omitempty"`
	// Repairing are the batches behind the head: one whose tests failed, while
	// they are fixed and until the head is free, and one that waits its turn,
	// rebased meanwhile. A fixed one goes to the head first, then the rest in
	// this order.
	Repairing []QueueBatch `json:"repairing,omitempty"`
	// Landed are the batches that landed, the newest last: the newest always,
	// and an older one while a merge of it still stands in line to conclude.
	Landed []QueueBatch `json:"landed,omitempty"`
	// Mediators are the batches' mediators that are still to be closed, and Making
	// the one being made, recorded before it is; nil while none is.
	Mediators []WorkspaceID   `json:"mediators,omitempty"`
	Making    *MediatorMaking `json:"making,omitempty"`
}

// MediatorMaking is a batch's mediator as it is about to be made.
type MediatorMaking struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// LandedBatchOf answers the landed batch holding WS, nil when none does.
func (m *QueueBatching) LandedBatchOf(ws WorkspaceID) *QueueBatch {
	for i := range m.Landed {
		if m.Landed[i].Has(ws) {
			return &m.Landed[i]
		}
	}
	return nil
}

// BatchBase is what a merge's own commits stand on. A rebase that is cut
// leaves the branch on either commit, so both are kept until the next one.
type BatchBase struct {
	// Base is the commit they stood on before the last rebase, and Next the one
	// that rebase put them on.
	Base string `json:"base"`
	Next string `json:"next"`
	// LeftOut are the commits its rebases left out because another merge brought
	// them, replayed again onto anything that does not carry that merge.
	LeftOut []LeftOut `json:"left_out,omitempty"`
	// Plan is the rebase onto Next under way, nil once it finished and when it
	// replays plainly all the branch holds.
	Plan *RebasePlan `json:"plan,omitempty"`
}

// RebasePlan is a rebase as it was decided before its first command.
type RebasePlan struct {
	// Head is where the branch stood before it, and Commits what it replays, oldest
	// first.
	Head    string   `json:"head"`
	Commits []string `json:"commits"`
	// LeftOut becomes the base's once the rebase finished.
	LeftOut []LeftOut `json:"left_out,omitempty"`
}

// Settled is B once its rebase finished.
func (b BatchBase) Settled() BatchBase {
	b.LeftOut = nil
	if b.Plan != nil {
		b.LeftOut = b.Plan.LeftOut
	}
	b.Plan = nil
	return b
}

// LeftOut is what a branch that stood at From shares with a merge that stood at Of
// before the queue rebased it (RebasedMerge.Heads).
type LeftOut struct {
	Of   string `json:"of"`
	From string `json:"from"`
}

// RebasedMerge is a merge the queue rebased: the heads its branch stood at before, as
// other branches may hold them, and where its last rebase left it.
type RebasedMerge struct {
	Workspace WorkspaceID `json:"workspace"`
	Heads     []string    `json:"heads"`
	Now       string      `json:"now"`
}

// rebasedKept is how many merges' rebases a queue remembers, the newest: three batches
// of the largest size, since each costs every later rebase two git reads. A forgotten
// one costs a later branch only the conflicts it repeats.
const rebasedKept = 24

// NoteRebased records that WS's branch, which stood at FROM, stands at NOW after a
// rebase. A head the queue's own last rebase left is not kept: a branch is cut from
// what a workspace committed.
func (m *QueueBatching) NoteRebased(ws WorkspaceID, from, now string) {
	noted := RebasedMerge{Workspace: ws}
	if at := slices.IndexFunc(m.Rebased, func(b RebasedMerge) bool { return b.Workspace == ws }); at >= 0 {
		noted = m.Rebased[at]
		m.Rebased = slices.Delete(m.Rebased, at, at+1)
	}
	if from != noted.Now && !slices.Contains(noted.Heads, from) {
		noted.Heads = append(slices.Clone(noted.Heads), from)
	}
	noted.Now = now
	m.Rebased = append(m.Rebased, noted)
	// ONE A BRANCH LEFT COMMITS OUT FOR IS NEVER FORGOTTEN: whether they come back
	// is read from it.
	spare := len(m.Rebased) - rebasedKept
	m.Rebased = slices.DeleteFunc(m.Rebased, func(b RebasedMerge) bool {
		if spare <= 0 || m.leftOutFor(b) {
			return false
		}
		spare--
		return true
	})
}

// leftOutFor reports whether a branch left out commits because B brought them.
func (m *QueueBatching) leftOutFor(b RebasedMerge) bool {
	for _, base := range m.Bases {
		left := base.LeftOut
		if base.Plan != nil {
			left = slices.Concat(left, base.Plan.LeftOut)
		}
		if slices.ContainsFunc(left, func(l LeftOut) bool { return slices.Contains(b.Heads, l.Of) }) {
			return true
		}
	}
	return false
}

// BatchEnded is a batch that ended without landing, its merges left in line.
type BatchEnded struct {
	Names []string  `json:"names"`
	Why   string    `json:"why"`
	At    time.Time `json:"at"`
}

// BatchOf answers the batch holding WS, the one at the head or one being
// repaired, nil when none does.
func (m *QueueBatching) BatchOf(ws WorkspaceID) *QueueBatch {
	if m.Batch.Has(ws) {
		return m.Batch
	}
	for i := range m.Repairing {
		if m.Repairing[i].Has(ws) {
			return &m.Repairing[i]
		}
	}
	return nil
}

// Prune forgets what the mode remembers of merges STANDING says stand in line no
// more. What the lead was told stays, so its next request says what left.
func (m *QueueBatching) Prune(standing func(WorkspaceID) bool) {
	gone := func(ws WorkspaceID) bool { return !standing(ws) }
	m.Ending = slices.DeleteFunc(m.Ending, gone)
	if last := len(m.Landed) - 1; last > 0 {
		older := slices.DeleteFunc(m.Landed[:last:last], func(b QueueBatch) bool {
			return !slices.ContainsFunc(b.Members, func(member BatchMember) bool { return standing(member.Workspace) })
		})
		m.Landed = append(older, m.Landed[last])
	}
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
	// Reminded is whether the lead was asked a second time, and Unanswered
	// whether it chose nothing then either: the user was told, and the request
	// stands until the lead answers it.
	Reminded   bool `json:"reminded,omitempty"`
	Unanswered bool `json:"unanswered,omitempty"`
}

// QueueBatch is the merges landed together, in landing order.
type QueueBatch struct {
	// Members are the merges, in landing order. Never empty.
	Members []BatchMember `json:"members"`
	// Why is the reason the lead gave.
	Why string `json:"why"`
	// Mediator is the workspace that repairs the batch, and Name its name, as the
	// lead chose it. Empty for a batch the merge queue lead repairs itself.
	Mediator WorkspaceID `json:"mediator,omitempty"`
	Name     string      `json:"name,omitempty"`
	// ChosenAt is when it was chosen.
	ChosenAt time.Time `json:"chosen_at"`
	// Repaired is whether its tests failed and it stepped aside for them to be
	// fixed. Once fixed it takes the head from a batch that is not Repaired
	// itself and has not begun its tests.
	Repaired bool `json:"repaired,omitempty"`
	// Tested is whether its tests have begun, from when on it takes no more merges.
	Tested bool `json:"tested,omitempty"`
	// Passed is what its tests passed on while a deploy's check held its landing,
	// nil until then. A batch that is still that lands without testing again.
	Passed *BatchPass `json:"passed,omitempty"`
	// Target is the checkout the batch lands in, empty for the repository's main
	// one.
	Target string `json:"target,omitempty"`
	// LandedHead is the commit the batch landed as, empty before it lands.
	LandedHead string `json:"landed_head,omitempty"`
	// LandedAt is when it landed: the landing instant of every member, which
	// concludes on its own just after. Zero before the batch lands.
	LandedAt time.Time `json:"landed_at,omitzero"`
}

// BatchPass is a passed test run of a batch: the target's tip it ran from, and its last
// merge's branch and that branch's tree.
type BatchPass struct {
	Base string `json:"base"`
	Head string `json:"head"`
	Tree string `json:"tree"`
}

// BatchMember is one merge of a batch as it stood when it was chosen.
type BatchMember struct {
	Workspace WorkspaceID `json:"workspace"`
	Name      string      `json:"name"`
	Branch    string      `json:"branch"`
	// Base is the commit the branch was rebased onto in this batch, Head the
	// branch rebased there, and MergeCommit the merge of it into the batch. All
	// are empty until the merge is brought in.
	Base        string `json:"base,omitempty"`
	Head        string `json:"head,omitempty"`
	MergeCommit string `json:"merge_commit,omitempty"`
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
