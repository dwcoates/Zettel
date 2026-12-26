package workspace

import (
	"context"
	"time"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/pullrefs"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/viewapi"
)

// This file is what the package calls of the other components, each as an interface
// of the methods it calls and no others. cmd/zettel hands it the real ones
// (daemon/AGENTS.md, "The daemon's components and their boundaries").

// MergeQueue is the merge queue of every repository (merge.Orchestrator).
type MergeQueue interface {
	// ResumeOwnPause resumes the one queue SCOPE names only when the pause
	// standing on it is workspace WS's own AND was made to land a change,
	// answering whether it did: the queue bypass holder lets its own landing
	// pause through at its turn's end, and never a pause the owner asked for,
	// the user's, the host's, or another workspace's.
	ResumeOwnPause(ctx context.Context, scope mergeapi.RepositoryScope, ws ids.WorkspaceID) (bool, error)
	// ProductionStandings answers, for every registered repository that
	// checks its production, whether its checks are paused and its
	// repository lead: what the topbar's production-checks chips draw.
	// One pass covers every repository, so a pass naming many workspaces
	// resolves the repositories once.
	ProductionStandings(ctx context.Context) (map[ids.RepoID]mergeapi.ProductionStanding, error)
	// Evict removes a workspace's merge from the queue. A merge that is
	// already RUNNING is ABANDONED: it is ended through the one release path,
	// which gives back its lease, its queue entry, its ledger interval and its
	// repository's slot, and the call returns once that is done.
	Evict(ctx context.Context, ws ids.WorkspaceID) error
	// DropForForcedFinish is Evict for a workspace the user is closing over
	// its own merge (CauseForcedFinish): nobody is told, and the session its
	// wait parked is not brought back up.
	DropForForcedFinish(ctx context.Context, ws ids.WorkspaceID) error
	// Discard ends a request standing off its queue without landing it
	// (offqueue.go): only the request goes.
	Discard(ctx context.Context, ws ids.WorkspaceID) error
	// Relabel is told WS was renamed: every queue WS stands in is
	// republished, so its entry's label and the line naming the merge ahead
	// read the new name. A workspace on no queue is no change.
	Relabel(ctx context.Context, ws ids.WorkspaceID) error
	// OnInterrupt raises the merge-queue question in the PINNED bubble of a
	// workspace whose sync merge is queued, answering whether it did. It
	// changes nothing on the queue.
	OnInterrupt(ctx context.Context, ws ids.WorkspaceID) bool
	// OnWorkspaceFinished settles what WS's delivered or abandoned finish
	// ended: its dropped off-queue request is republished, and a merge queue
	// lead's check is settled (a fix not yet deploying escalated, a finish not
	// yet deploying ended, an escalation released).
	OnWorkspaceFinished(ctx context.Context, ws ids.WorkspaceID)
	// DisabledChanged is told WS was disabled or enabled, already recorded: a
	// disabled workspace's merge keeps its place in line, skipped until it is
	// enabled (disabled.go). It returns at once.
	DisabledChanged(ws ids.WorkspaceID, disabled bool)
	// OnBacklogged is told WS was backlogged: a merge standing at its cold gate
	// leaves its queue (CauseBackloggedAtColdGate). It returns at once.
	OnBacklogged(ws ids.WorkspaceID)
	// WorkspaceLinksChanged draws again the heads of WS's merges once WS's
	// links changed: a merge's target
	// opens the pull request the workspace owns
	// (frontend.v1.FeedMergeBranchLineTarget.pull_request), which a finish
	// hook stores mid-merge.
	WorkspaceLinksChanged(ws ids.WorkspaceID)
	// Facts reports a workspace's merge facts for the footer and the roster;
	// the bool is false when the workspace has no merge.
	Facts(ws ids.WorkspaceID) (mergeapi.MergeFacts, bool)
	// RetireConcluded retires a CONCLUDED merge's standing state (failed or
	// merged) once the workspace has moved on -- the queue accepted a
	// submission of its own. A merge that is queued or running is untouched.
	RetireConcluded(ctx context.Context, ws ids.WorkspaceID)
	// SuspendForRestart brings a workspace's merge to a stopping point for a
	// RestartWorkspace, exactly as a transfer does, and stops this daemon
	// admitting any merge of it until ResumeAfterRestart. A merge that is
	// still waiting for the workspace to fall free is suspended the same way.
	SuspendForRestart(ctx context.Context, ws ids.WorkspaceID) error
	// ResumeAfterRestart takes the workspace's merges back from their durable
	// rows once the restart's bounce has finished, whatever its outcome: a
	// merge that was waiting waits again on the fresh session. A workspace a
	// transfer took meanwhile stays the transfer's.
	ResumeAfterRestart(ctx context.Context, ws ids.WorkspaceID) error
}

// Sidebar is the roster (sidebar.Resolver).
type Sidebar interface {
	// SetRegistry installs the durable half, called on any WSM change.
	SetRegistry(reg sidebarapi.Registry)
	// KeysNarrowedAfter answers the space the number keys are narrowed to
	// once SELECTED is selected, over the Open tree the last render drew
	// (keysnarrowing.go); NARROW is a shift-click's ask.
	KeysNarrowedAfter(selected ids.WorkspaceID, narrow bool) *ids.WorkspaceID
	// PickSection records the section the heading's menu picked as the one
	// shown, until the next selection, or standing change of the selected
	// workspace, moves it (the shown section follows the selection).
	PickSection(section viewstate.ShownSection)
	// SetSelected records the user's selection, which also clears that
	// workspace's attention marker.
	SetSelected(ws ids.WorkspaceID)
	// SetRegistrySelected is SetRegistry and then SetSelected in ONE
	// mutation and ONE push: a select's republished registry and the
	// selection reach every client together. STAMP is what the roster
	// states about the select that made ws current; the zero stamp is a
	// selection no select of this daemon's made.
	SetRegistrySelected(reg sidebarapi.Registry, ws ids.WorkspaceID, stamp sidebarapi.SelectStamp)
	// SetSelection installs a select's change, read back in the store's own
	// write (viewstate.Selection), into the registry the roster holds, and the
	// selection with STAMP, in ONE mutation and ONE push, with NO registry
	// read: a switch reaches every client without waiting on the whole
	// registry. It answers false, installing nothing, when the registry the
	// roster holds cannot take the change -- none installed yet, or one
	// carrying no row, repository or subsection the change names -- and the
	// caller installs a whole registry instead (SetRegistrySelected).
	SetSelection(sel viewstate.Selection, stamp sidebarapi.SelectStamp) bool
	// Selected answers the workspace the roster's selection names right now,
	// and false when it names none. It lets a caller ask whether the roster
	// already agrees with the selection WSM stores before pushing a roster
	// that would change nothing.
	Selected() (ids.WorkspaceID, bool)
	// Tabs answers the editor's tab bar as REG draws it, reading nothing the
	// roster itself holds. A broken store is recorded on LOG and fails hard.
	Tabs(reg sidebarapi.Registry, log dlog.Logger) []sidebarapi.Tab
	// Arranged answers REG's arrangement for an agent, reading nothing the
	// roster itself holds.
	Arranged(reg sidebarapi.Registry, log dlog.Logger) []sidebarapi.ArrangedRepository
	// Revision answers the revision of the push last resolved (frontend.v1
	// RosterPush.revision), zero before any: every push at that revision or
	// later carries every change made before the call.
	Revision() uint64
	// SetInteracted records that the user interacted with the workspace AT
	// (zettel.v1.ReportUserInteraction, or a link followed in its page), which
	// this daemon serves:
	// the row is drawn viewed (frontend.v1.RosterRowViewed) on the arm it
	// stands on now, until its next turn starts, and AT becomes the row's
	// interaction recency (frontend.v1.RosterRowLastInteracted). It takes on
	// every arm. An interaction before the workspace's last turn started, or
	// before the user last left a draft in its composer (SetUnviewed), counts
	// toward the recency and views nothing.
	SetInteracted(ws ids.WorkspaceID, at time.Time)
	// SetUnviewed lowers the workspace's viewed fact because the user switched
	// away, AT, with text still in its composer
	// (zettel.v1.UserInteractionLeftWithDraft): the row is drawn unviewed
	// until the user's next interaction, and its interaction recency stands.
	// Idempotent: a row that is not viewed changes nothing.
	SetUnviewed(ws ids.WorkspaceID, at time.Time)
	// SetOpenOwnedPullRequest installs whether the workspace owns a pull
	// request that is still open (linkstate.OwnedPullRequestOpen), which the row's
	// open-owned-pull-request marker states. Its sole producer is the
	// workspace verbs, at registration, on every ChangeWorkspaceLinks, and on
	// every end of a followed pull request.
	SetOpenOwnedPullRequest(ws ids.WorkspaceID, open bool)
}

// Feed is what the verbs call of the feed (feed.Resolver).
type Feed interface {
	// OnMainAgent names the session's MAIN agent: the one whose work is drawn
	// on the root feed. It is stated before any frame that agent's watch
	// carries is routed, and again whenever the naming changes. Nothing else
	// puts an agent on the root: an agent the feed has not been told is the
	// main one and never saw created is unplaceable, never defaulted.
	OnMainAgent(ws ids.WorkspaceID, agent *conversationv1.AgentId)
	// SetAccount installs the account the workspace's session spends as: the
	// logged-in email, "" for a logged-out root. A failed turn's outcome
	// marker names it (feed.proto FeedOutcomeAccount). The daemon calls it
	// beside the topbar's account cell, from the one place that resolves it.
	SetAccount(ws ids.WorkspaceID, email string)
	// SourceUp says a history source for the workspace came up (a shim
	// client the fleet can read history through, whatever the vendor session
	// is doing): every feed a reader opened while none was up has its newest
	// page loaded and pushed to that reader (book.go).
	SourceUp(ws ids.WorkspaceID)
	// NoteFreshBook says the workspace's session is coming up FRESH: its main
	// agent's book is new and holds nothing, so the root feed's newest page is
	// known empty and at its start, and no reader's open asks the store for a
	// book that does not exist yet. The first live entry makes the next open
	// read the newest page as usual (book.go).
	NoteFreshBook(ws ids.WorkspaceID)
	// NoteLineage tells the resolver where a fork's inherited past is read
	// from, nearest generation first; nil for a workspace that is no fork.
	// The fleet states it at every bring-up (lineage.go).
	NoteLineage(ws ids.WorkspaceID, segments []viewapi.LineageSegment)
	// SetPullTarget installs the GitHub repository a workspace's
	// `#<number>` references link into, nil for none: every prose and prompt
	// the feed draws afterwards links them (pullrefs.go). The workspace
	// verbs install it as they bind the workspace's views, before anything
	// is drawn for it.
	SetPullTarget(ws ids.WorkspaceID, target *pullrefs.Target)
	// SetPullTargetUnowned records that WS's `#<number>` references link
	// nowhere because the account CONFIG_DIR its work is routed to has no
	// GitHub owner (ZETTEL_GITHUB_OWNERS), though its repository is on
	// GitHub: a configuration gap, which the first such reference its text
	// holds reports to the Configuration Monitor.
	SetPullTargetUnowned(ws ids.WorkspaceID, configDir string)
	// SetWorkspaceName records WS's new display NAME, which every later row
	// naming WS draws (names.go): a rename's push, so the feed never reads a
	// name under its lock.
	SetWorkspaceName(ws ids.WorkspaceID, name string)
	// HandTurn hands over what a turn's record says of its drawing: the address
	// it draws at and the workspace whose agent sent it. It is the ONE way a
	// turn's record reaches the feed from outside, so a caller cannot hand one
	// fact and forget the other.
	HandTurn(t promptstate.Turn)
	// ResetWorkspace empties one workspace's feed whole: every row of every
	// feed is retired on the wire and every accumulation is dropped, so the
	// workspace is as it would be if its feed had never been opened. It
	// belongs to a BIND — the one verb that changes which vendor conversation
	// a workspace runs — and to nothing else; a restart resumes the same
	// conversation and keeps its rows. `because` is the sentence the record
	// carries. reset.go states exactly what is dropped and what is kept.
	ResetWorkspace(ws ids.WorkspaceID, because string)
	// UpsertSynthesized upserts a daemon-synthesized row: a merge tab, the
	// cold gate, a session separation, or the mirror of an accepted user
	// prompt. The mirror is a user_prompt row stamped with the minted TurnId
	// and drawn with the metaprompt sentinel spans STRIPPED — the full text
	// stays on the durable record.
	UpsertSynthesized(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow)
	// RetireRow removes a row from the feed — a synthesized row whose reason
	// to exist ended.
	RetireRow(ws ids.WorkspaceID, feed feedid.Feed, id *frontendv1.FeedId)
	// ServedPermission answers what the daemon SERVED for one permission ask:
	// the agent blocked on it and the standing token the vendor offered, nil
	// when none was. False means this workspace drew no such ask.
	//
	// A client sends back only the ask's identity, so the agent an answer must
	// be delivered to lives nowhere else.
	ServedPermission(ws ids.WorkspaceID, ask string) (*conversationv1.AgentId, *conversationv1.AgentPermissionStanding, bool)
	// ServedQuestion answers what the daemon SERVED for one question ask: the
	// agent blocked on it and the batch as served, so an answer naming a
	// question the batch never carried is refused rather than forwarded.
	ServedQuestion(ws ids.WorkspaceID, ask string) (*conversationv1.AgentId, *conversationv1.AgentQuestionBatch, bool)
	// EditQuestionDraft applies one edit to a STANDING question batch's draft
	// — the record the open card is drawn from — and re-publishes the card
	// (questiondraft.go). When the edit answered the batch's last question
	// the outcome carries the answers to deliver and the batch is CLAIMED:
	// no further edit applies, and a typed answer no longer routes to it,
	// until the delivery settles the ask or ReleaseQuestionDelivery frees it.
	// Refuses ErrQuestionNotStanding and *UnservedQuestionValueError.
	EditQuestionDraft(ws ids.WorkspaceID, ask string, edit viewapi.QuestionEdit) (viewapi.QuestionDraftOutcome, error)
	// ReleaseQuestionDelivery frees a claimed batch whose delivery failed, so
	// the next edit that leaves it answered delivers it again.
	ReleaseQuestionDelivery(ws ids.WorkspaceID, ask string)
	// StandingAsk answers the OLDEST ask standing on the feed a submission
	// addresses (the root when target is nil, else the sub-feed headed by
	// target) — the ask a user's typed send answers.
	StandingAsk(ws ids.WorkspaceID, target *feedid.Ref) (viewapi.StandingAsk, bool)
	// HoldTurns withholds every row of turns a rollback is cutting away while
	// it runs (rollback.go), so a running turn's interrupted ending is never
	// drawn only to vanish. Every hold ends in RollBackTurns or ReleaseTurns.
	HoldTurns(ws ids.WorkspaceID, turns []ids.TurnID)
	// ReleaseTurns ends a hold for a rollback that did not happen, drawing the
	// rows withheld meanwhile in arrival order.
	ReleaseTurns(ws ids.WorkspaceID, turns []ids.TurnID)
	// WithholdDrawnTurns takes the rows already drawn for held TURNS off the
	// feed once the shim has made the cut, until the rollback's restart
	// settles (conversation.v1.SessionRollbackSettled, routed through
	// OnSessionUpdate), which removes them for good or draws them again.
	WithholdDrawnTurns(ws ids.WorkspaceID, turns []ids.TurnID)
}
