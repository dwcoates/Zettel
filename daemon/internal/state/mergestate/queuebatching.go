package mergestate

import (
	"slices"
	"time"

	"zettel/daemon/internal/ids"
)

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
	PassedOver map[ids.WorkspaceID]int `json:"passed_over,omitempty"`
	// LeftOut are, by workspace, the places a waiting merge was left out of when the
	// lead answered (BatchRequest.Offered): it is not asked about them again.
	LeftOut map[ids.WorkspaceID][]string `json:"left_out,omitempty"`
	// Ending are the merges in line that only end: ones the main branch carries
	// already, which conclude, and ones that cannot be merged at all, which fail
	// as any merge does. No batch holds them.
	Ending []ids.WorkspaceID `json:"ending,omitempty"`
	// Bases are, by workspace, what a merge's own commits stand on while its
	// branch stands rebased on another merge of a batch, which the main branch
	// may never carry.
	Bases map[ids.WorkspaceID]BatchBase `json:"bases,omitempty"`
	// Rebased are the merges the queue rebased, the newest last, so a branch cut from
	// one of them does not replay its commits again. A landed one is kept too.
	Rebased []RebasedMerge `json:"rebased,omitempty"`
	// Ended is the last batch that ended without landing, told to the lead with
	// its next request; nil when there is nothing to tell.
	Ended *BatchEnded `json:"ended,omitempty"`
	// Request is what the lead was asked to do with the merges waiting, nil when
	// nothing stands to be answered.
	Request *BatchRequest `json:"request,omitempty"`
	// Batch is the batch at the head of the queue, nil when none is.
	Batch *QueueBatch `json:"batch,omitempty"`
	// Repairing are all the batches behind the head: one whose tests failed, while
	// they are fixed and until the head is free, and one that waits its turn,
	// rebased meanwhile. A fixed one goes to the head first, then the rest in
	// this order.
	Repairing []QueueBatch `json:"repairing,omitempty"`
	// Landed are the batches that landed, the newest last: the newest always,
	// and an older one while a merge of it still stands in line to conclude.
	Landed []QueueBatch `json:"landed,omitempty"`
	// Mediators are the batches' mediators that are still to be closed, and Making
	// the one being made, recorded before it is; nil while none is.
	Mediators []ids.WorkspaceID `json:"mediators,omitempty"`
	Making    *MediatorMaking   `json:"making,omitempty"`
}

// MediatorMaking is a batch's mediator as it is about to be made.
type MediatorMaking struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// HoldMediator records that a batch holds the mediator WS, which was being made. A
// batch that has none holds the empty one, which records nothing.
func (m *QueueBatching) HoldMediator(ws ids.WorkspaceID) {
	if ws != "" {
		m.Mediators, m.Making = append(m.Mediators, ws), nil
	}
}

// LandedBatchOf answers the landed batch holding WS, nil when none does.
func (m *QueueBatching) LandedBatchOf(ws ids.WorkspaceID) *QueueBatch {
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
	Workspace ids.WorkspaceID `json:"workspace"`
	Heads     []string        `json:"heads"`
	Now       string          `json:"now"`
}

// rebasedKept is how many merges' rebases a queue remembers, the newest: three batches
// of the largest size, since each costs every later rebase two git reads. A forgotten
// one costs a later branch only the conflicts it repeats.
const rebasedKept = 24

// NoteRebased records that WS's branch, which stood at FROM, stands at NOW after a
// rebase. A head the queue's own last rebase left is not kept: a branch is cut from
// what a workspace committed.
func (m *QueueBatching) NoteRebased(ws ids.WorkspaceID, from, now string) {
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
func (m *QueueBatching) BatchOf(ws ids.WorkspaceID) *QueueBatch {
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
func (m *QueueBatching) Prune(standing func(ids.WorkspaceID) bool) {
	gone := func(ws ids.WorkspaceID) bool { return !standing(ws) }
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
	for ws := range m.LeftOut {
		if gone(ws) {
			delete(m.LeftOut, ws)
		}
	}
}

// BatchTold is a merge the lead was told of.
type BatchTold struct {
	Workspace ids.WorkspaceID `json:"workspace"`
	Name      string          `json:"name"`
}

// BatchRequest is a request to the lead to put waiting merges into batches.
type BatchRequest struct {
	// Offered are the places each merge it is about can go, by workspace: a waiting
	// batch, or a new one. An answer takes the ones it settles out.
	Offered map[ids.WorkspaceID][]string `json:"offered,omitempty"`
	// Turn is the lead's turn the request was given as.
	Turn ids.TurnID `json:"turn"`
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
	// Mediator is the workspace that repairs the batch, empty for a batch of one,
	// which its merge's own workspace repairs, and for one of several an older build
	// made, which the merge queue lead does.
	Mediator ids.WorkspaceID `json:"mediator,omitempty"`
	// Name is what the batch goes by: its mediator's name, as the lead chose it, or
	// its one merge's. Empty for one an older build made without a mediator.
	Name string `json:"name,omitempty"`
	// ChosenAt is when it was chosen.
	ChosenAt time.Time `json:"chosen_at"`
	// Repaired is whether its tests failed and it stepped aside for them to be
	// fixed. Once fixed it waits again, takes more merges, and takes the head from
	// a batch that is not Repaired itself and has not begun its tests.
	Repaired bool `json:"repaired,omitempty"`
	// Tested is whether its tests have begun since it took the head.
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
	Workspace ids.WorkspaceID `json:"workspace"`
	Name      string          `json:"name"`
	Branch    string          `json:"branch"`
	// Base is the commit the branch was rebased onto in this batch, Head the
	// branch rebased there, and MergeCommit the merge of it into the batch. All
	// are empty until the merge is brought in.
	Base        string `json:"base,omitempty"`
	Head        string `json:"head,omitempty"`
	MergeCommit string `json:"merge_commit,omitempty"`
	// Major and ChangelogLine are what the merge's request said about the
	// version (VersionIncrement): no major and no line for one that said
	// nothing. An earlier build's record also holds the part its agent named,
	// which is not read.
	Major         bool   `json:"major,omitempty"`
	ChangelogLine string `json:"changelog_line,omitempty"`
	// EnqueuedAt is when the merge joined its queue.
	EnqueuedAt time.Time `json:"enqueued_at"`
}

// Has reports whether WS is a member of the batch; false for no batch.
func (b *QueueBatch) Has(ws ids.WorkspaceID) bool {
	return b != nil && slices.ContainsFunc(b.Members, func(m BatchMember) bool { return m.Workspace == ws })
}

// Landed reports whether the batch landed and its members only conclude.
func (b *QueueBatch) Landed() bool { return b != nil && b.LandedHead != "" }
