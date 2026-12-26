package sidebar

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergerecord"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"

	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// THE MERGE QUEUE IS A SPACE (stage 6 of docs/archive/PLAN-sidebar-spaces-and-leads.md,
// rulings A5, A8 to A10, A12, A15 to A18, B27, B29): its members are the
// workspaces whose merges stand on it, drawn with the standard row under the
// merge queue lead's header, each row carrying its standing
// (frontend.v1.RosterRow.queue). The store moves a member under the lead
// (wsm's queuemembers.go) and a batch's mediator is made there; the roster draws the members from the queue it
// was told (SetMergeQueue, SetOffQueue), so a member's position, its word and
// its place always arrive in one push.
//
// A BATCH IS ONE ROW (owner ruling, 2026-12-25): its mediator's, which carries the
// batch's merge record, with the batch's merges folded beneath it (QueueEntry.Mediator).
// AN EVICTED MERGE IS DRAWN WITH ITS FAMILY AGAIN, wherever its workspace is filed,
// with the word "evicted" and the controls that put it back in line.

// queueFiling is which open workspaces the Open tree draws in their merge
// queue's space, and in what order (ruling A15). The roster's is read off the
// queue it holds (queueSpace.filing); a reader holding only a registry (Tabs)
// has the store's own flag (storedQueueFiling).
//
// IT IS PLAIN DATA, and all the Open tree takes of a queue: the kept tree is
// compared by it (openTreeKey), so a queue's change that files every
// workspace where it was builds no tree.
type queueFiling struct {
	// rank is each member's place among its queue's, lower drawn first; two
	// members of one rank are drawn in arrangement order. A workspace with no
	// rank is no member.
	rank map[ids.WorkspaceID]int
	// mediators is each batched member's mediator, whose row it is drawn beneath;
	// a member with none is drawn beneath the queue's lead.
	mediators map[ids.WorkspaceID]ids.WorkspaceID
	// held are the repositories whose queue is paused or escalated, a state
	// its space's header carries and so keeps drawn while the queue has no
	// rows.
	held map[ids.RepoID]bool
}

// member reports whether WS is drawn in its merge queue's space.
func (f queueFiling) member(ws workspacestate.Workspace) bool {
	_, ok := f.rank[ws.ID]
	return ok
}

// compare orders two members of one queue's space.
func (f queueFiling) compare(a, b ids.WorkspaceID) int { return cmp.Compare(f.rank[a], f.rank[b]) }

// under is the batch's mediator whose row member ID is drawn beneath, empty for
// one drawn beneath the queue's lead.
func (f queueFiling) under(id ids.WorkspaceID) ids.WorkspaceID { return f.mediators[id] }

// equal reports whether F and O file every workspace alike.
func (f queueFiling) equal(o queueFiling) bool {
	return maps.Equal(f.rank, o.rank) && maps.Equal(f.mediators, o.mediators) && maps.Equal(f.held, o.held)
}

// storedQueueFiling is the store's own statement of membership, in arrangement
// order: the workspaces it moved into the space (workspacestate.Workspace.QueueJoined)
// and the batches' mediators (Registry.QueueMediators). It is the tab reading of a
// reader that holds no queue. Its order inside a queue's space may differ from
// the drawn one, which is read off the merges' steps.
func storedQueueFiling(reg Registry) queueFiling {
	out := queueFiling{rank: map[ids.WorkspaceID]int{}}
	for i := range reg.Workspaces {
		// A merge OFF ITS QUEUE, which the store alone keeps in the space
		// (wsm's queuemembers.go) and which has no queue entry, is no member.
		if ws := &reg.Workspaces[i]; ws.QueueJoined && ws.MergePending || slices.Contains(reg.QueueMediators, ws.ID) {
			out.rank[ws.ID] = 0
		}
	}
	return out
}

// queueTier is the band of the queue's space a member is drawn in, top
// first (A15).
type queueTier int

const (
	// tierLanded is the mediator of a landed batch, which stands until the
	// batch's deploy is approved. Its row carries no queue standing.
	tierLanded queueTier = iota + 1
	// tierActive is a merge at active work, the one furthest along highest.
	tierActive
	// tierWaiting is a merge waiting in line, by its place.
	tierWaiting
	// tierEvicted is a merge off its queue: never a member, its standing drawn
	// where it is filed.
	tierEvicted
	// tierGithub is a workspace whose pull request stands in a GitHub merge
	// queue: never a member, its standing drawn where it is filed.
	tierGithub
)

// queueStanding is one workspace's standing in a merge queue, as one render
// draws it.
type queueStanding struct {
	repo ids.RepoID
	tier queueTier
	// progress orders the active band: higher is further along.
	progress int
	// seq orders within a band where nothing else does: the line's order,
	// or the departure order off the queue.
	seq int
	// row is the row's queue standing (frontend.v1.RosterRow.queue).
	row *frontendv1.RosterRowQueue
	// batched is whether the merge is worked on in its batch alone: its own
	// workspace waits, with no session status beneath a merge of its own.
	batched bool
	// under is the mediator of the merge's batch (queueMembership.under).
	under ids.WorkspaceID
}

// queueHeader is what a merge queue space's header carries of its queue.
type queueHeader struct {
	paused *frontendv1.RosterOpenRowSpaceMergeQueuePaused
	// escalated is whether the queue's deploy check was escalated and the
	// queue waits on the user, whose release the header offers.
	escalated bool
	// deploy is what the queue's last deploy is at (deployWord), empty while
	// none holds it.
	deploy string
	// lastMerge is when the repository's last merge landed, nil while none did.
	lastMerge *time.Time
	// lastMergeWorkspace is the workspace whose merge that was.
	lastMergeWorkspace ids.WorkspaceID
	// mergesToday is how many of the repository's merges landed today,
	// counting the last one.
	mergesToday uint32
}

// queueSpace is every merge queue's space as one render draws it.
type queueSpace struct {
	standings map[ids.WorkspaceID]queueStanding
	headers   map[ids.RepoID]queueHeader
}

// member reports whether WS is drawn in its merge queue's space: it stands there
// (stands) and is not evicted.
func (q queueSpace) member(ws workspacestate.Workspace) bool {
	return q.stands(ws) && !q.evicted(ws.ID)
}

func (q queueSpace) under(id ids.WorkspaceID) ids.WorkspaceID { return q.standings[id].under }

// stands reports whether WS draws a standing on its merge queue: its merge is in
// line or off it, or it mediates a batch, and it is not a lead.
func (q queueSpace) stands(ws workspacestate.Workspace) bool {
	s, ok := q.standings[ws.ID]
	return ok && s.tier != tierGithub && ws.Leads == workspacestate.LeadsNothing
}

// evicted reports whether ID's merge stands off its queue, the standing
// drawn with the word "evicted".
func (q queueSpace) evicted(id ids.WorkspaceID) bool {
	s, ok := q.standings[id]
	return ok && s.tier == tierEvicted
}

// compare orders two members as A15 draws them: the active band, the one
// furthest along first; then the waiting band by place.
func (q queueSpace) compare(a, b ids.WorkspaceID) int {
	sa, sb := q.standings[a], q.standings[b]
	return cmp.Or(cmp.Compare(sa.tier, sb.tier), cmp.Compare(sb.progress, sa.progress), cmp.Compare(sa.seq, sb.seq))
}

// filing is how the Open tree files the queues' members (queueFiling), RECORD
// answering a workspace's record. Each queue's members are ranked on their
// own, so one queue's change moves no other's.
func (q queueSpace) filing(record func(ids.WorkspaceID) (*workspacestate.Workspace, bool)) queueFiling {
	out := queueFiling{rank: map[ids.WorkspaceID]int{}, mediators: map[ids.WorkspaceID]ids.WorkspaceID{}, held: map[ids.RepoID]bool{}}
	for repo, h := range q.headers {
		if h.paused != nil || h.escalated {
			out.held[repo] = true
		}
	}
	members := map[ids.RepoID][]ids.WorkspaceID{}
	for id, standing := range q.standings {
		if rec, ok := record(id); ok && q.member(*rec) {
			members[standing.repo] = append(members[standing.repo], id)
		}
	}
	for _, queue := range members {
		slices.SortFunc(queue, q.compare)
		rank := 0
		for i, id := range queue {
			if i > 0 && q.compare(queue[i-1], id) != 0 {
				rank++
			}
			out.rank[id] = rank
			if mediator := q.standings[id].under; mediator != "" {
				out.mediators[id] = mediator
			}
		}
	}
	return out
}

// rowOf is WS's row standing: set for a member, for an evicted merge and for a
// workspace in a GitHub merge queue, nil for every other row.
func (q queueSpace) rowOf(ws workspacestate.Workspace) *frontendv1.RosterRowQueue {
	s, ok := q.standings[ws.ID]
	if !ok || (s.tier != tierGithub && !q.stands(ws)) {
		return nil
	}
	return s.row
}

// queueRowOf is REC's standing in its merge queue's space, as its row
// carries it: an active member's standing names the status its session
// stands on beneath its merge (frontend.v1.RosterRowQueueSessionStatus),
// which its mark draws. A workspace the footer holds no merge for has no
// status beneath one: its own arm ARM is its session's.
//
// A ROW HELD ON THE INCUMBENT'S ARMS (heldArms) names the session status the
// incumbent's row named, never ARM: ARM is then the incumbent's arm of a merge
// this daemon's footer has not taken back, and a merge's arm named as a
// session's made the sidebar refuse the whole roster (2026-12-23 19:27:28
// handover). An incumbent's row that named none leaves the field unset, which
// draws the row from its status alone. READ is the footer the row draws.
func (r *resolver) queueRowOf(rec workspacestate.Workspace, s *wsState, session *sessionstate.Session, arm string, read footerRead, rc rowContext, log dlog.Logger) *frontendv1.RosterRowQueue {
	row := rc.queue.rowOf(rec)
	if row.GetActive() == nil {
		return row
	}
	if !read.drawn.hasBeneath && rc.queue.standings[rec.ID].batched {
		// ITS OWN ARM IS ITS WAITING MERGE'S, never a session's.
		return row
	}
	sessionArm := arm
	if held, _, isHeld := r.heldArms(rec.ID, s); isHeld {
		if held.Session == "" {
			return row
		}
		sessionArm = held.Session
	} else if read.drawn.hasBeneath {
		sessionArm = statusArm(s, rec, session, read.drawn.beneath, read.beneathNames, r.clock.Now(), log)
	}
	out := proto.Clone(row).(*frontendv1.RosterRowQueue)
	out.GetActive().Session = &frontendv1.RosterRowQueueSessionStatus{Arm: sessionArm}
	log.Debug("daemon.sidebar.queue_session", "an active queue member's row carries the status its session stands on beneath its merge",
		dlog.Context{"status": arm, "session": sessionArm})
	return out
}

// header states REPO's merge queue header (frontend.v1.RosterOpenRowSpaceMergeQueue)
// for the queue's space, folded or not: its run, its count of the HIDDEN
// workspaces under it (hiddenOf), its
// escalation and when the repository's last merge landed.
func (q queueSpace) header(r *resolver, repo workspacestate.Repository, hidden uint32) *frontendv1.RosterOpenRowSpaceMergeQueue {
	h := q.headers[repo.ID]
	out := &frontendv1.RosterOpenRowSpaceMergeQueue{Key: repoKey(repo),
		Count: &frontendv1.RosterOpenRowSpaceMergeQueueCount{Hidden: hidden}}
	if h.paused != nil {
		out.Run = &frontendv1.RosterOpenRowSpaceMergeQueue_Paused{Paused: h.paused}
	} else {
		out.Run = &frontendv1.RosterOpenRowSpaceMergeQueue_Running{Running: &frontendv1.RosterOpenRowSpaceMergeQueueRunning{}}
	}
	if h.escalated {
		out.Escalation = &frontendv1.RosterOpenRowSpaceMergeQueueEscalation{Release: &frontendv1.RosterOpenRowSpaceMergeQueueRelease{}}
	}
	if h.deploy != "" {
		out.Deploy = &frontendv1.RosterOpenRowSpaceMergeQueueDeploy{Text: h.deploy}
	}
	if h.lastMerge != nil {
		out.LastMerge = &frontendv1.RosterOpenRowSpaceMergeQueueLastMerge{MergedAtMs: h.lastMerge.UnixMilli(), Workspace: wsRef(r, h.lastMergeWorkspace), MergesToday: h.mergesToday}
	}
	return out
}

// queueSpace resolves every merge queue's space from the queues the roster
// was told (repoQueues) and each merge's facts: the one place a member's
// standing, its word and its order are decided.
func (r *resolver) queueSpace(log dlog.Logger) queueSpace {
	out := queueSpace{standings: map[ids.WorkspaceID]queueStanding{}, headers: map[ids.RepoID]queueHeader{}}
	lastMerge := map[ids.RepoID]time.Time{}
	lastMergeWorkspace := map[ids.RepoID]ids.WorkspaceID{}
	mergesToday := map[ids.RepoID]uint32{}
	now := r.clock.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	landedInBatch := r.landedInBatch()
	for _, ws := range r.state.reg.Workspaces {
		mergedAt := ws.MergedAt
		if at, ok := landedInBatch[ws.ID]; ok && mergedAt == nil {
			mergedAt = &at
		}
		if mergedAt != nil && mergedAt.After(lastMerge[ws.Repo]) {
			lastMerge[ws.Repo] = *mergedAt
			lastMergeWorkspace[ws.Repo] = ws.ID
		}
		if mergedAt != nil && !mergedAt.Before(dayStart) {
			mergesToday[ws.Repo]++
		}
	}
	for repo, q := range r.repoQueues(log) {
		out.headers[repo] = queueHeader{paused: spacePaused(q.pause, q.deployCheck),
			escalated: q.mediation != nil && q.mediation.Stage == MediationEscalated, deploy: deployWord(q)}
		if at, ok := lastMerge[repo]; ok {
			h := out.headers[repo]
			h.lastMerge = &at
			h.lastMergeWorkspace = lastMergeWorkspace[repo]
			h.mergesToday = mergesToday[repo]
			if h.mergesToday > 0 {
				r.noteDue(dayStart.AddDate(0, 0, 1))
			}
			out.headers[repo] = h
		}
		// A LANDED MERGE IS NO MEMBER OF ITS QUEUE (owner ruling, 2026-12-25):
		// its change is on the main branch, so its workspace stands under
		// Recently Merged from its landing, and what its deploy is at stands on
		// the header (deployWord). A landed batch's merges wait only for their
		// turn to conclude, and are drawn as any merge in line.
		place := 0
		batch := r.batchAt(q)
		for i, entry := range q.line {
			if entry.Batch != BatchNone && entry.Batch != BatchLanded {
				out.standBatched(repo, i, entry, batch)
				continue
			}
			if !entry.Admitted {
				place++
				out.standings[entry.Workspace] = queueStanding{repo: repo, tier: tierWaiting, seq: i, row: &frontendv1.RosterRowQueue{
					Standing: &frontendv1.RosterRowQueue_Waiting{Waiting: &frontendv1.RosterRowQueueWaiting{
						Place: &frontendv1.RosterRowQueuePlace{Number: uint32(place)}}}}}
				continue
			}
			progress := r.mergeProgress(entry.Workspace)
			// A DEPLOY CHECK'S HOLD SUSPENDS A MERGE AT ITS STEP, where it does
			// nothing until the check ends: it is drawn waiting, never at work
			// (owner ruling, 2026-12-25). A pause is drawn over the hold, by the
			// record's paused mark.
			if q.deployCheck != nil && q.pause == nil {
				out.standings[entry.Workspace] = greyStanding(repo, progress, i)
				continue
			}
			out.standings[entry.Workspace] = activeStanding(repo, i, progress)
		}
		for i, entry := range q.remediating {
			if entry.Batch != BatchNone && entry.Batch != BatchLanded {
				out.standBatched(repo, len(q.line)+i, entry, batch)
				continue
			}
			out.standings[entry.Workspace] = r.repairStanding(repo, len(q.line)+i, entry)
		}
		for i, entry := range q.offQueue {
			ref := wsRef(r, entry.Workspace)
			out.standings[entry.Workspace] = queueStanding{repo: repo, tier: tierEvicted, seq: i, row: &frontendv1.RosterRowQueue{
				Standing: &frontendv1.RosterRowQueue_Evicted{Evicted: &frontendv1.RosterRowQueueEvicted{
					Word:    &frontendv1.RosterRowQueueWord{Text: evictedWord},
					Requeue: &frontendv1.RosterRowQueueRequeue{Merge: ref},
					Discard: &frontendv1.RosterRowQueueDiscard{Merge: ref},
				}}}}
		}
		for i, entry := range q.github {
			out.standings[entry.Workspace] = queueStanding{repo: repo, tier: tierGithub, seq: i, row: &frontendv1.RosterRowQueue{
				Standing: &frontendv1.RosterRowQueue_Github{Github: &frontendv1.RosterRowQueueGithub{
					Place: &frontendv1.RosterRowQueueGithubPlace{Place: uint32(entry.Place), Total: uint32(entry.Total)}}}}}
		}
	}
	// A MEDIATOR STANDS IN ITS QUEUE UNTIL IT IS CLOSED: one no merge in line
	// gave a standing mediates a landed batch. A finished one the store has
	// purged is no row.
	for _, q := range r.state.queues {
		for _, id := range q.mediators {
			if _, stands := out.standings[id]; stands {
				continue
			}
			if rec, ok := r.state.record(id); ok {
				out.standings[id] = queueStanding{repo: rec.Repo, tier: tierLanded}
			}
		}
	}
	return out
}

// landedInBatch is when each merge of a queue's landed batches landed, whether or
// not its workspace records it yet.
func (r *resolver) landedInBatch() map[ids.WorkspaceID]time.Time {
	out := map[ids.WorkspaceID]time.Time{}
	for _, q := range r.state.queues {
		for _, m := range q.landed {
			out[m.Workspace] = m.At
		}
	}
	return out
}

// rowQueue is what one row draws of the merge queues.
type rowQueue struct {
	// row is the row's standing (queueSpace.rowOf).
	row *frontendv1.RosterRowQueue
	// pausedOn is the paused queue the workspace has a row on, and paused
	// whether one is.
	pausedOn mergestate.RepoKey
	paused   bool
}

// same reports whether Q and O draw the same.
func (q rowQueue) same(o rowQueue) bool {
	return q.pausedOn == o.pausedOn && q.paused == o.paused && proto.Equal(q.row, o.row)
}

// keepRowQueues keeps what each row draws of the merge queues, QUEUE being
// this render's, and moves the queue version (kept.go) of each workspace whose
// row draws something else than at the last render, so a queue's change draws
// again only the rows it moved. A paused queue holds each row on it, the first
// of two in key order. Caller holds mu.
func (r *resolver) keepRowQueues(queue queueSpace) {
	fresh := make(map[ids.WorkspaceID]rowQueue, len(queue.standings))
	// A workspace the registry does not carry has no row to draw anything.
	for id := range queue.standings {
		if rec, ok := r.state.record(id); ok {
			fresh[id] = rowQueue{row: queue.rowOf(*rec)}
		}
	}
	for _, key := range r.state.queueKeys() {
		q := r.state.queues[key]
		if !q.paused() {
			continue
		}
		for id := range q.members {
			if _, registered := r.state.record(id); !registered {
				continue
			}
			if drawn := fresh[id]; !drawn.paused {
				drawn.pausedOn, drawn.paused = key, true
				fresh[id] = drawn
			}
		}
	}
	for id, drawn := range fresh {
		if !drawn.same(r.state.rowQueues[id]) {
			r.state.keptOf(id).queueVersion++
		}
	}
	for id := range r.state.rowQueues {
		_, registered := r.state.record(id)
		if _, still := fresh[id]; !still && registered {
			r.state.keptOf(id).queueVersion++
		}
	}
	r.state.rowQueues = fresh
}

// sameQueue reports whether A and B state the same queue.
//
// EVERY FIELD IS COMPARED, BY THE TYPE AND NOT BY A LIST, so a queue that
// comes to state something new cannot have a move of it taken for a
// restatement.
func sameQueue(a, b MergeQueue) bool {
	return reflect.DeepEqual(bareQueue(a), bareQueue(b))
}

// bareQueue answers Q with its empty lists nil, so an empty one equals an
// absent one.
func bareQueue(q MergeQueue) MergeQueue {
	if len(q.Line) == 0 {
		q.Line = nil
	}
	if len(q.Remediating) == 0 {
		q.Remediating = nil
	}
	if len(q.Landed) == 0 {
		q.Landed = nil
	}
	if len(q.Workspaces) == 0 {
		q.Workspaces = nil
	}
	if len(q.Mediators) == 0 {
		q.Mediators = nil
	}
	return q
}

// evictedWord is the one word of every merge off its queue, whatever made it
// leave its line. It is no merge's status: the merge has left its queue.
const evictedWord = "evicted"

// mergeProgress is how far along WS's merge stands (mergerecord.Progress).
func (r *resolver) mergeProgress(ws ids.WorkspaceID) int {
	return mergerecord.Progress(r.state.workspace(ws).merge.record)
}

// greyStanding is the standing of a merge past its place in line that the queue
// does nothing for now, drawn grey, PROGRESS along its steps.
func greyStanding(repo ids.RepoID, progress, seq int) queueStanding {
	return queueStanding{repo: repo, tier: tierActive, progress: progress, seq: seq, row: &frontendv1.RosterRowQueue{
		Standing: &frontendv1.RosterRowQueue_AwaitingRepair{AwaitingRepair: &frontendv1.RosterRowQueueAwaitingRepair{}}}}
}

// repairStanding is ENTRY's merge out of line, by the repair it stands at
// (owner ruling, 2026-12-25): the one merge fixing its tests and one resolving
// conflicts are active work, and a merge waiting its turn to fix its tests
// runs nothing, so it is drawn grey, below every active member and above the
// line. An entry out of line at no repair is a bug, and panics.
func (r *resolver) repairStanding(repo ids.RepoID, seq int, entry QueueEntry) queueStanding {
	switch entry.Repair {
	case QueueRepairFixingTests, QueueRepairResolvingConflicts:
		return activeStanding(repo, seq, r.mergeProgress(entry.Workspace))
	case QueueRepairWaiting:
		return greyStanding(repo, 0, seq)
	}
	panic(fmt.Sprintf("sidebar: the merge of %s is out of line at no repair (%d)", entry.Workspace, int(entry.Repair)))
}

// activeStanding is a merge at active work, PROGRESS along its steps.
func activeStanding(repo ids.RepoID, seq, progress int) queueStanding {
	return queueStanding{repo: repo, tier: tierActive, progress: progress, seq: seq, row: &frontendv1.RosterRowQueue{
		Standing: &frontendv1.RosterRowQueue_Active{Active: &frontendv1.RosterRowQueueActive{}}}}
}

// batchAt is where the batch at a queue's head stands, and whether the queue is
// at work on it.
type batchAt struct {
	progress int
	active   bool
}

// batchAt is where the batch at Q's head stands: the step of the merge of it
// that runs, held by the queue's pause or its deploy check.
func (r *resolver) batchAt(q repoQueue) batchAt {
	progress, repairing := mergerecord.Progress(nil), false
	for _, entry := range q.line {
		if entry.Admitted && entry.Batch == BatchRunning {
			progress = r.mergeProgress(entry.Workspace)
			repairing = mergerecord.Repairing(r.state.workspace(entry.Workspace).merge.record)
			break
		}
	}
	return batchAt{progress: progress, active: !repairing && q.pause == nil && q.deployCheck == nil}
}

// standBatched gives ENTRY, a merge of a batch of REPO's queue, its standing, and
// the batch's to its mediator: THE MEDIATOR'S ROW ALONE IS PURPLE (owner ruling,
// 2026-12-25), so its merges are drawn grey beneath it. A batch with no
// mediator has no row of its own, and each of its merges draws the batch's standing.
func (q queueSpace) standBatched(repo ids.RepoID, seq int, entry QueueEntry, at batchAt) {
	standing := batchStanding(repo, seq, entry, at)
	if entry.Mediator == "" {
		q.standings[entry.Workspace] = standing
		return
	}
	if _, told := q.standings[entry.Mediator]; !told {
		// THE MEDIATOR HAS NO MERGE: what its session is at is its own.
		batch := standing
		batch.batched = false
		q.standings[entry.Mediator] = batch
	}
	own := greyStanding(repo, standing.progress, seq)
	own.batched, own.under = true, entry.Mediator
	q.standings[entry.Workspace] = own
}

// batchStanding is the standing of ENTRY's batch, drawn by the batch's
// mediator, or by each of its merges when it has none. ONLY THE BATCH THE QUEUE
// WORKS ON IS PURPLE (owner ruling, 2026-12-25): one whose tests are fixed,
// whose conflict is resolved, that is rebased behind the head or that waits is
// grey. AT is where the batch at the head stands (resolver.batchAt).
func batchStanding(repo ids.RepoID, seq int, entry QueueEntry, at batchAt) queueStanding {
	var standing queueStanding
	switch entry.Batch {
	case BatchRunning:
		if at.active {
			standing = activeStanding(repo, seq, at.progress)
		} else {
			standing = greyStanding(repo, at.progress, seq)
		}
	case BatchFixingTests, BatchRebasing, BatchResolvingConflicts, BatchWaiting:
		standing = greyStanding(repo, 0, seq)
	default:
		panic(fmt.Sprintf("sidebar: the merge of %s is in a batch that stands nowhere (%d)", entry.Workspace, int(entry.Batch)))
	}
	standing.batched = true
	return standing
}

// deployWord is what Q's last deploy is at, as the queue's header says it, empty
// while no deploy holds the queue. An escalated check is said by its release
// control. A landed merge whose deploy has not begun is deploying already.
func deployWord(q repoQueue) string {
	if q.mediation == nil {
		if q.deploying != nil {
			return "deploying"
		}
		return ""
	}
	switch q.mediation.Stage {
	case MediationWaiting:
		return "deploying"
	case MediationChecking:
		return "checking deploy"
	case MediationFixing:
		return "fixing deploy"
	case MediationTesting:
		return "testing deploy fix"
	case MediationEscalated:
		return ""
	}
	panic(fmt.Sprintf("sidebar: a deploy check stands at no stage (%d)", int(q.mediation.Stage)))
}

// wsRef is WS's ref as the registry holds it.
func wsRef(r *resolver, ws ids.WorkspaceID) *workspacev1.WorkspaceRef {
	rec, _ := r.state.record(ws)
	return rec.Ref()
}

// spacePaused is a held queue as its space's header carries it: its standing
// pause, else its deploy check's hold (DEPLOYCHECK), nil while the queue runs.
// A REAL PAUSE IS DRAWN OVER THE HOLD: the header still says what the deploy is
// at (deployWord). A pause recorded before its record was kept carries neither its instant nor its pauser, and a deploy check's
// hold is never a hard stop: it suspends merges at their step.
func spacePaused(pause *mergestate.MergeQueuePause, deployCheck *DeployCheckHold) *frontendv1.RosterOpenRowSpaceMergeQueuePaused {
	if pause == nil {
		return deployCheckPaused(deployCheck)
	}
	out := &frontendv1.RosterOpenRowSpaceMergeQueuePaused{Hard: pause.Hard}
	if !pause.At.IsZero() {
		at := pause.At.UnixMilli()
		out.PausedAtMs = &at
	}
	switch pause.By.Kind {
	case mergestate.MergeQueuePauserUser:
		out.By = &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_User{User: &frontendv1.RosterMergeQueuePauserUser{}}}
	case mergestate.MergeQueuePauserWorkspace:
		out.By = &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_Workspace{
			Workspace: &frontendv1.RosterMergeQueuePauserWorkspace{Name: pause.By.Name}}}
	case mergestate.MergeQueuePauserHost:
		out.By = &frontendv1.RosterMergeQueuePauser{Asker: &frontendv1.RosterMergeQueuePauser_Host{
			Host: &frontendv1.RosterMergeQueuePauserHost{Cause: pause.By.Cause}}}
	}
	return out
}

// deployCheckPaused is a queue's deploy check hold H as its space's header
// carries it, nil for none.
func deployCheckPaused(h *DeployCheckHold) *frontendv1.RosterOpenRowSpaceMergeQueuePaused {
	if h == nil {
		return nil
	}
	out := &frontendv1.RosterOpenRowSpaceMergeQueuePaused{By: &frontendv1.RosterMergeQueuePauser{
		Asker: &frontendv1.RosterMergeQueuePauser_DeployCheck{DeployCheck: &frontendv1.RosterMergeQueuePauserDeployCheck{}}}}
	if !h.Since.IsZero() {
		at := h.Since.UnixMilli()
		out.PausedAtMs = &at
	}
	return out
}

// liftQueueMembers takes every member of a merge queue's space (QUEUE) out of
// NODES, at whatever depth its family drew it, with its own family, into
// LIFTED by repository; it answers NODES without them.
func liftQueueMembers(nodes []openNode, queue queueFiling, lifted map[ids.RepoID][]openNode) []openNode {
	out := nodes[:0:0]
	for _, node := range nodes {
		node.children = liftQueueMembers(node.children, queue, lifted)
		for i := range node.blocks {
			node.blocks[i].members = liftQueueMembers(node.blocks[i].members, queue, lifted)
		}
		node.blocks = slices.DeleteFunc(node.blocks, func(b repoGroup[openNode]) bool { return len(b.members) == 0 })
		if queue.member(node.ws) {
			lifted[node.ws.Repo] = append(lifted[node.ws.Repo], node)
			continue
		}
		out = append(out, node)
	}
	return out
}
