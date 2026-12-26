package workspace

import (
	"context"
	"os"
	"time"

	"zettel/daemon/internal/mergefacts"
	shimv1 "zettel/proto/shim/v1"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/effortlevel"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/pullrefs"
	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/shimapi"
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
	Facts(ws ids.WorkspaceID) (mergefacts.MergeFacts, bool)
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

// Footer is what the verbs call of the footer (footer.Resolver).
type Footer interface {
	// OnMainAgent names the session's MAIN agent, whenever the feed is told
	// it and in the same breath: the working step is the main agent's, and an
	// agent the footer has not been told is the main one is never taken for
	// it.
	OnMainAgent(ws ids.WorkspaceID, agent *conversationv1.AgentId)
	// OnHistoryPage is a watch's opening catch-up page — the frame a RESUMED
	// session's whole prior conversation arrives as.
	//
	// The footer reads ONE thing out of it: that this conversation has
	// already run turns, so an idle strip reads `done` rather than `ready`.
	// Nothing else can state that after a daemon relaunch — the turn-open
	// edge and the turn's terminal both belong to a turn some EARLIER daemon
	// process watched — and a rehydrated feed under a `ready` footer says the
	// conversation never happened.
	OnHistoryPage(ws ids.WorkspaceID, agent *conversationv1.AgentId, page *conversationv1.HistoryPage)
	// SetWorkspaceDir binds the workspace's directory, which is what resolves
	// its durable log sink. The daemon calls it at registration, BEFORE any
	// frame can arrive; a frame for an unbound workspace is an invariant
	// violation the resolver records loudly rather than writing globally by
	// default.
	SetWorkspaceDir(ws ids.WorkspaceID, dir string) error
	// SetAccount binds the workspace to the account root (Claude config dir)
	// its session spends from. The usage line is the ACCOUNT'S: every
	// workspace bound to one root draws that root's newest figures.
	SetAccount(ws ids.WorkspaceID, root string)
	// SetAwaiting states the workspace this one awaits correspondence from by
	// its drawn name, empty when it awaits none
	// (zettel.v1.SetWorkspaceCorrespondence). While it stands and no turn
	// runs, the strip shows the background arm with `awaiting` set.
	SetAwaiting(ws ids.WorkspaceID, awaitedName string)
	// Status answers the status the workspace's strip shows. It is THE
	// workspace status: the roster row and the tab bar project it
	// (resolve/sidebar), so no surface resolves a status of its own. Each
	// change of its arm or step is told to WithStatusChanged's sink.
	Status(ws ids.WorkspaceID) *frontendv1.FooterStatus
	// MergeStartedAt answers when the workspace's merge in flight started,
	// in epoch ms: its MergeFacts.QueuedAt while the merge is queued or
	// merging, nil while none is. A turn the merge runs is drawn as the turn,
	// so this, never the drawn arm, is what says a merge is in flight. The
	// roster's when-column counts a sync merge from it, and the workspace
	// status reports the merge by it.
	MergeStartedAt(ws ids.WorkspaceID) *int64
	// SetFinishing installs a close refusal, nil to clear it.
	SetFinishing(ws ids.WorkspaceID, blocked *viewapi.FinishBlocked)
	// SetColdGate installs the standing cold gate.
	SetColdGate(ws ids.WorkspaceID, gate viewapi.FooterColdGate)
	// SetStartCompacts states whether the workspace's latest start asked the
	// shim for a compaction before it (a compaction the binding owed, or the
	// resume's own remediation). The fleet calls it at EVERY start, before it
	// asks the shim for anything, so the fact always names the start whose
	// session the footer hears; a summarizer's spend with no cold gate
	// standing is that start's.
	SetStartCompacts(ws ids.WorkspaceID, compacts bool)
	// SetColdGateAnswer installs the gate answer in flight, nil to clear it.
	// The verb that spends an answer calls it ONCE AT THE CLICK, before it
	// dials the shim, again for every phase the producer relays, and once more
	// with nil when the answer has landed or failed.
	SetColdGateAnswer(ws ids.WorkspaceID, answer *viewapi.ColdGateAnswer)
	// SetInterrupting fires the waiting-interrupting status the MOMENT an
	// interrupt registers, before the real turn end arrives.
	SetInterrupting(ws ids.WorkspaceID, on bool)
	// OpenFault installs one standing daemon fault. An EMPTY workspace is a
	// DAEMON-SCOPED fault, which stands on every workspace's strip because it
	// is every workspace that is owed the service the daemon cannot give.
	//
	// It is driven from the ONE place faults are opened — health.ObserveFaults
	// — never from the raise sites: per-site plumbing is exactly how three
	// fault kinds came to have a footer path and sixteen did not.
	OpenFault(ws ids.WorkspaceID, fault viewapi.Fault)
	// SetStartFailed installs the standing bring-up failure whose line the
	// `disconnected · start_failed` step exists to explain, nil to clear it.
	// The next successful link edge clears it on its own.
	SetStartFailed(ws ids.WorkspaceID, failure *viewapi.StartFailed)
	// Prime publishes the workspace's CURRENT footer view at registration, so
	// the per-workspace footer topic holds a complete view for a
	// (re)connecting subscriber to replay even before any live session fact
	// arrives — the same register-time prime the topbar takes through
	// SetNaming.
	//
	// THE FOOTER TOPIC IS PER-WORKSPACE, and unlike the GLOBAL roster (which
	// always retains a current value) it is empty after a daemon restart
	// rebuilds the resolver. An idle session then produces no fresh live edge,
	// so serveTopic and Republish would have nothing to hand a reconnecting
	// subscriber and the footer would stay blank until the next live change —
	// which for an idle session may never come. Priming at registration —
	// the one edge every workspace passes through on a reconnect (Emacs
	// re-announces every workspace it holds) — is what keeps the topic
	// current. The view is drawn from the accumulated state, so a prime on a
	// live daemon whose footer already stands renders the same view and is a
	// no-op through the topic's value dedup; it never regresses a live footer.
	Prime(ws ids.WorkspaceID)
}

// Topbar is what the verbs call of the topbar (topbar.Resolver).
type Topbar interface {
	// SetColdGate states that this workspace is standing at the COLD GATE: the
	// shim answered `cold` to the session start, so there is no session and
	// there will be none until the reader answers the gate. While it stands
	// the topbar draws the workspace facts plus the gate's own state, exactly
	// as a park does; answering the gate retires it. It is called from the
	// same sites that raise and retire the feed's gate row and the footer's
	// cold-gate status, so the three surfaces cannot disagree about one gate.
	SetColdGate(ws ids.WorkspaceID, gate viewapi.TopbarColdGate)
	// SetWorkspaceDir binds the workspace's directory, which is what resolves
	// its durable log sink. The daemon calls it at registration, BEFORE any
	// frame can arrive; a frame for an unbound workspace is an invariant
	// violation the resolver records loudly rather than writing globally by
	// default.
	SetWorkspaceDir(ws ids.WorkspaceID, dir string) error
	// SetNaming installs the WSM-derived title and session line.
	SetNaming(ws ids.WorkspaceID, naming viewapi.TopbarNaming)
	// SetName replaces the workspace name the topbar draws
	// (TopbarWorkspaceName), leaving the session line's config dir as it is.
	// Its sole producer is the workspace verbs, on every SetWorkspaceName.
	SetName(ws ids.WorkspaceID, name string)
	// SetNamePrefix replaces the marks drawn before the workspace name
	// (TopbarWorkspaceName.prefix), leaving the rest of the naming as it is;
	// nil draws none. Its sole producer is the workspace verbs, on every
	// SetWorkspacePriority.
	SetNamePrefix(ws ids.WorkspaceID, prefix *frontendv1.WorkspaceNamePrefix)
	// SetRemoteControl replaces the workspace's remote-control mode the chip
	// draws (TopbarRemoteControl), leaving the rest of the naming as it is.
	// Its sole producer is the fleet, on every UpdateRemoteControlMode.
	SetRemoteControl(ws ids.WorkspaceID, on bool)
	// SetDisabled replaces whether the workspace is disabled, which the
	// enablement chip draws (TopbarEnablement), leaving the rest of the naming
	// as it is. Its sole producer is the workspace verbs, on every
	// SetWorkspaceDisabled.
	SetDisabled(ws ids.WorkspaceID, disabled bool)
	// SetQueueBypass replaces the workspace's queue-bypass chip standing,
	// leaving the rest of the naming as it is. Its sole producer is the
	// workspace verbs, on every UpdateQueueBypassMode, for every workspace of
	// the repository.
	SetQueueBypass(ws ids.WorkspaceID, chip viewapi.QueueBypass)
	// SetProductionChecks replaces the workspace's production-checks chip
	// standing, leaving the rest of the naming as it is. Its sole producer is
	// the workspace verbs, on every UpdateProductionPause, for every
	// workspace of the repository.
	SetProductionChecks(ws ids.WorkspaceID, chip viewapi.ProductionChecks)
	// SetLinks installs the links the workspace name's menu shows, most
	// recently set first, which the name carries for a click to open
	// (TopbarWorkspaceName.links). Empty clears them. Its sole producer is the
	// workspace verbs, at registration and on every ChangeWorkspaceLinks.
	SetLinks(ws ids.WorkspaceID, shown []viewapi.TopbarLink)
	// PermissionModes answers exactly the switchable mode set that was served,
	// in the order it was served, reporting false when no picker has been
	// installed. It is what a mode switch is validated against.
	PermissionModes(ws ids.WorkspaceID) ([]string, bool)
	// ModelCatalog answers exactly the model tokens the selector served, in
	// the order served, reporting false before a session has stated one.
	// SetModel validates against what was served here.
	ModelCatalog(ws ids.WorkspaceID) ([]string, bool)
	// SetEffortSettings installs what the session's config root persists for
	// the effort level — the selector's current level before any pick. The
	// daemon reads it at workspace initialization and on every account switch.
	SetEffortSettings(ws ids.WorkspaceID, settings claudesettings.Effort)
	// SetPickedEffort records LEVEL as the effort picked for the workspace, in
	// the store and on the strip. Every later start of its session states the
	// recorded pick (workspace.Fleet, startSessionRequest).
	//
	// A pick the store did not take is an error, and the strip is left as it was:
	// the next start would not state it.
	SetPickedEffort(ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error
	// RetractPickedEffort puts the pick back to PREVIOUS, UNSPECIFIED being
	// none, when it is still REFUSED, the level the vendor refused.
	RetractPickedEffort(ws ids.WorkspaceID, refused conversationv1.AgentEffortLevel, previous conversationv1.AgentEffortLevel) error
	// StageEffort records a pick made while no session runs, as SetPickedEffort
	// does: the next session starts at it, and the level the last shim pushed no
	// longer stands.
	StageEffort(ws ids.WorkspaceID, level conversationv1.AgentEffortLevel) error
	// EffortSupport answers which levels the selected model accepts, not known
	// when its capabilities were never stated. SetEffort validates against it.
	EffortSupport(ws ids.WorkspaceID) effortlevel.Support
	// EffortInForce answers the level the workspace runs at, or its next
	// session starts at, false when none is known. MODEL is the model the
	// workspace is recorded under, read while no session has stated its own.
	EffortInForce(ws ids.WorkspaceID, model string) (conversationv1.AgentEffortLevel, bool)
	// ContextWindow answers the window, in tokens, the context chip measures
	// the workspace's figure against: the vendor's stated window, else the
	// assumed 1,000,000. The cold gate's figure is measured against it too.
	ContextWindow(ws ids.WorkspaceID) int64
	// ContextTokens answers the tokens of context the chip states for the
	// workspace: the standing cold gate's count, else the last context usage
	// the vendor reported, 0 when it reported none.
	ContextTokens(ws ids.WorkspaceID) int64
	// SetAccount installs the account cell: the root in force and EVERY root
	// the daemon knows beside it. An EMPTY email is the logged-out arm, which
	// is a drawn label rather than a blank one.
	SetAccount(ws ids.WorkspaceID, account viewapi.TopbarAccount)
	// SetLoginDefaultModel moves the default model of the login CONFIG_DIR on
	// every strip spending as it, so a "Make default" on one workspace is
	// drawn on all of them at once. Its sole producer is SetDefaultModel.
	SetLoginDefaultModel(configDir string, model string)
	// RequestSignIn asks every strip spending as WS's account root to open the
	// login by itself: the daemon determined the root must sign in again (a
	// turn or a start the vendor rejected for the credential).
	RequestSignIn(ws ids.WorkspaceID)
}

// Queue is what the fleet and its verbs call of the prompt queue
// (promptqueue.Queue).
type Queue interface {
	// ReviveForSettings starts WS's shim for a pick that holds no row -- an
	// effort pick, or remote control turned on (workspace
	// UpdateRemoteControlMode) -- (a model or permission-mode pick is held by
	// SubmitSessionAct and
	// starts it there). It returns at once; a shim already up is no change,
	// and a revival in flight is joined. ErrNoSession when the queue has no
	// revival wired.
	ReviveForSettings(ctx context.Context, ws ids.WorkspaceID) error
	// RollBack runs a rollback while owning the workspace's turn sequence
	// (under the delivery lock), dropping the planned held prompts only once
	// it succeeds; ErrHoldsChanged when they are no longer the ones standing.
	RollBack(ctx context.Context, ws ids.WorkspaceID, since time.Time, drop []ids.TurnID, perform func(context.Context) error) error
	// Submit runs one submission through recognition-free delivery: the lease
	// policy, the classifier, the hold decision, and the shim call. The
	// disposition is the answer.
	Submit(ctx context.Context, sub promptapi.Submission) (promptapi.Disposition, error)
	// ColdGateAnswered settles what a cold gate's answer does to the prompts
	// held at the gate (gatefate.go): discarded, kept for the user, or sent
	// once the remediated session is up. The answer calls it BEFORE it brings
	// the session back, and an error refuses the answer.
	ColdGateAnswered(ctx context.Context, ws ids.WorkspaceID, fate promptapi.GateFate) error
	// SubmitSessionAct sends a session act down the same path.
	SubmitSessionAct(ctx context.Context, ws ids.WorkspaceID, act promptapi.Act) error
	// CloseOrphans closes, in one transaction, every turn of the workspace
	// that has no terminal, as orphaned, and draws each one's ending in the
	// feed. It is THE DOOR for a boot's and a teardown's close (turnclose.go):
	// no other production code closes a turn row.
	CloseOrphans(ctx context.Context, ws ids.WorkspaceID, at time.Time, cut promptstate.OrphanCut) (promptstate.OrphanReport, error)
	// OnLeaseChanged re-evaluates every hold against the new lease policy.
	OnLeaseChanged(ws ids.WorkspaceID)
	// DriveWaiting brings an enabled workspace's session up when a held
	// prompt or an arrival wait stands for it, and does nothing otherwise
	// (disabled.go). The session coming up delivers them.
	DriveWaiting(ctx context.Context, ws ids.WorkspaceID) error
	// DropArrivalWaits ends every arrival wait of WS with nothing delivered,
	// for a finish that holds the workspace's lease: a finishing workspace
	// closes, so nothing will ever serve them, and a wait left standing is
	// delivered by the lease's release into a finished workspace. It answers
	// how many were dropped; a wait the store would not read or end fails it,
	// with the rest standing.
	DropArrivalWaits(ctx context.Context, ws ids.WorkspaceID) (int, error)
}

// TurnStops follows the delivery and the end of a turn being stopped
// (promptqueue.TurnStops).
type TurnStops interface {
	// WithdrawRevivalTurn is a turn stop that lands while the workspace's
	// session is still coming up: it retires the accepted turn the status
	// surfaces already show (the first prompt held for the revival), so the
	// stop they offer is honored rather than answered "nothing running" and
	// then run anyway. It reports false, and retires nothing, when no revival
	// is in flight or nothing waits on it, which is when the turn (if any) is
	// already the session's own to kill.
	WithdrawRevivalTurn(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	// RevivalTurn answers, without retiring it, the accepted turn the status
	// surfaces show while WS's session is still coming up: the turn a
	// WithdrawRevivalTurn would withdraw. It reports false when no revival is
	// in flight or nothing waits on it. A stop of detached work asks it, so
	// that a workspace whose session is not up yet is not answered "nothing
	// running" while its accepted turn stands.
	RevivalTurn(ctx context.Context, ws ids.WorkspaceID) (ids.TurnID, bool, error)
	// WithdrawUnstartedTurn returns once no call that opens TURN on WS stands:
	// the shim has the turn, or its start failed. A kill for the turn waits on
	// it, so the kill can never reach the shim ahead of the start and find no
	// turn open. It reports true when no session took the start: the prompt was
	// held for the session's next coming up, and is withdrawn, so the stopped
	// turn never runs and there is nothing to kill. It answers ctx's error when
	// ctx ends first.
	WithdrawUnstartedTurn(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error)
	// OnTurnStopping tells the queue the shim confirmed the kill of TURN, the
	// running turn of WS: until TURN closes, no prompt is classified against
	// it, sent to join it, or sent to interrupt it again. What is submitted
	// meanwhile is held, unjudged, and runs next when TURN ends (stopping.go).
	OnTurnStopping(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID)
}

// Rollout is what the verbs and the serving standing call of the rollout
// (rollout.Controller).
type Rollout interface {
	// BounceShim asks the bounce registry to replace one workspace's shim with
	// a fresh one on the installed bundle: at once when nothing is in flight or
	// force is set, else when the workspace's work ends. endWork, when set,
	// ends the work the bounce cuts once the workspace is DRAINED, before the
	// old shim is stood down, so nothing that work's end releases is
	// dispatched to the shim being replaced. done, when set, is told how the
	// bounce ended.
	BounceShim(ctx context.Context, ws ids.WorkspaceID, reason deployapi.RelaunchReason, force bool, endWork func(context.Context), done func(error)) (bounce.Decision, error)
	// CheckStaleness re-judges a workspace's last reported shim build against
	// the installed bundle, bouncing it through the registry when they differ.
	// It is what a deploy and a mount call; neither waits on the bounce.
	CheckStaleness(ctx context.Context, ws ids.WorkspaceID, force bool) (deployapi.StaleCheck, error)
	// ReloadWebapp pushes reload_webapp to one workspace's webview.
	ReloadWebapp(ctx context.Context, ws ids.WorkspaceID) error
	// Standing answers a workspace's SERVING STANDING on this daemon, which is
	// what every per-workspace rpc refuses on before it delegates. The two
	// non-owned standings are the two the rollout itself creates: a workspace
	// transferred away, and one a joining daemon has not adopted yet.
	Standing(ws ids.WorkspaceID) deployapi.Standing
	// AwaitAdopted waits, within Deps.AdoptionWaitBound, until WS's standing is
	// no longer not_yet_adopted, and answers the standing it reached. A
	// request the incumbent sent on to this daemon mid-adoption waits for
	// the adoption rather than being refused. A bound that fires is an
	// ERROR, answered with the standing still not_yet_adopted.
	AwaitAdopted(ctx context.Context, ws ids.WorkspaceID) (deployapi.Standing, error)
	// Created records that THIS daemon minted the workspace (a create's
	// registration): it is owned here from that moment, so no standing a
	// rollout derives ever answers it not_yet_adopted on its own daemon.
	Created(ws ids.WorkspaceID)
	// ServingClaimed records that a registration claimed WS's serving row for
	// this daemon, which releases a restart hold a daemon that served it
	// before left on it (strandedholds.go). A failure is recorded here.
	ServingClaimed(ctx context.Context, ws ids.WorkspaceID)
}

// Watcher is what the fleet and its verbs call of a session's watcher
// (sessionwatcher.Watcher).
type Watcher interface {
	// mainWatch bounds a turn this daemon hands the session.
	mainWatch
	// AbandonRefusedAsk settles, as abandoned, the ask of KIND under ID when
	// the feed still stands it, because the shim refused an answer to it
	// `no_open_ask`: no gate holds it. It reports whether a standing ask was
	// settled (askreconcile.go).
	AbandonRefusedAsk(kind sessionapi.AskKind, id string) bool
	// Connected reports whether the daemon-to-shim link is serving.
	Connected() bool
	// LiveWork is the current live-work set.
	LiveWork() sessionapi.LiveWorkSet
	// Pointers is how far this watcher was brought on each watch: the newest
	// pointer it was served and the write mark beside it (Held). It is what a
	// SUCCESSOR watcher of the same conversation resumes from
	// (ResumeFrom), and it stays readable after Close for exactly that reason.
	Pointers() sessionapi.Pointers
	// NoteHistoryLoaded is told every history page a READER'S REQUEST loaded
	// through ReadHistory for one agent (nil: the main agent), and whether it
	// was that agent's NEWEST page. Watches replay no history, so a loaded page
	// is the views' one statement of the conversation before this daemon's
	// streams: it names the main agent when nothing has, tells the footer a
	// turn has already run, and — a newest page only — gives an agent the
	// daemon held no pointer of the pointer its next open catches up from.
	NoteHistoryLoaded(agent *conversationv1.AgentId, page *conversationv1.HistoryPage, newest bool)
	// TurnInFlight reports the open turn, nil when none is.
	TurnInFlight() *ids.TurnID
	// TurnOpened answers a channel closed once a turn is in flight, at once
	// when one already is: what a caller that must not wait out a turn waits
	// on beside its own answer.
	TurnOpened() <-chan struct{}
	// Free reports freeness: no turn in flight, an empty live-work set, an
	// idle vendor, and no standing statement of the shim's that work is live
	// in it (ShimLive). Never judged except while holding the workspace's
	// lease.
	Free() bool
	// TurnMayRun reports whether a turn runs in the session, or may: one is
	// in flight, one failed with a retry still to come, the shim states one,
	// or the session facts are not in yet. Live detached work alone is no
	// turn, which is where it parts from Free.
	TurnMayRun() bool
	// StandDownAsked marks that an unforced stand-down is about to be asked
	// of the shim, whose refusal OnStandDownRefusedLive may hand over much
	// later: what the shim states in between is newer than that refusal.
	StandDownAsked()
	// AwaitFree blocks until the workspace is free, or until ctx ends. It is
	// driven by the stream edges — OnTurnEnded and OnLiveWorkChanged — so a
	// lease holder waits on an EVENT rather than on a poll. A watcher closed
	// under a standing wait answers ErrWatcherClosed.
	AwaitFree(ctx context.Context) error
	// AwaitTurnEnd blocks until the named turn ends and reports how. A turn
	// that ended just before the call is answered from the watcher's memory of
	// recently closed turns, so the caller cannot miss the edge it submitted.
	// A watcher closed under the wait, or before it, answers
	// ErrClosedBeforeTurn when it never had the turn in hand (no caller
	// recorded it going to the shim through this watcher, or its start failed,
	// and no stream or session fact named it), so the turn may yet run on the session's next
	// watcher; otherwise it answers ErrWatcherClosed. ErrClosedBeforeTurn
	// wraps ErrWatcherClosed.
	AwaitTurnEnd(ctx context.Context, turn ids.TurnID) (promptstate.TurnClose, error)
	// AwaitTurnSettled blocks until the WORK the named turn was opened for
	// ends, and reports how its last turn closed. It is AwaitTurnEnd for every
	// turn but one that failed with a retry Zettel promised
	// (conversation.v1.AgentFailure.retry_promised): that failure ends
	// nothing, and the wait goes on to the turn that ends next on the session,
	// which continues the work, or to the chain's abandonment
	// (conversation.v1.SessionVendorErrorRetryAbandoned), which ends it with
	// the failure. A watcher closed under a chain still awaiting its next turn
	// answers ErrWatcherClosed.
	AwaitTurnSettled(ctx context.Context, turn ids.TurnID) (promptstate.TurnClose, error)
	// AwaitSessionFacts blocks until the session facts have been taken up
	// (StartSession's answer, or an adopted shim's re-announcement), so a
	// caller adopting a shim mid-work reads its turn in flight rather than
	// the nil before the facts. A watcher closed first answers
	// ErrWatcherClosed.
	AwaitSessionFacts(ctx context.Context) error
	// SessionFactsIn reports, without waiting, whether the session facts have
	// been taken up. Until they are, TurnInFlight answers nil for a turn an
	// adopted shim may be running, so "no turn runs" cannot be read from it.
	SessionFactsIn() bool
	// SessionEnding records that THIS DAEMON is ending the session, before the
	// verb that ends it is dispatched.
	//
	// The shim closes its standing streams as the session goes, and a watcher
	// that has not been told reads the daemon's own act as a transport fault:
	// it records a severing at ERROR, marks the link degraded, and redials
	// watches at a shim the same call is about to stop. Only the caller knows
	// the difference, so only the caller can say.
	SessionEnding(reason string)
	// LetGo records that the watched shim handed its running session on
	// (shim.v1 DetachSession's success). Every watch on it closes and none
	// opens; the turn in flight, the live work and every standing wait stay as
	// they are, because the work still runs. The caller hangs up on the shim
	// only after this returns, so its exit is never read as the session's end.
	// Exactly one of TakeUp and Lost follows, unless the watcher closes first.
	LetGo()
	// TakeUp has this watcher watch client, the shim that attached to the
	// session LetGo let go. Every watch opens on it, catching up from the
	// newest pointer it was served, as after a broken link. A watcher closed
	// meanwhile answers ErrWatcherClosed.
	TakeUp(client ShimClient) error
	// Lost records that the session LetGo let go could not be taken over, so
	// its work ended with the shim: the session departs as one whose shim died
	// on its own, and the turn in flight ends as cut.
	Lost(reason string)
	// Close tears down every watch this workspace owns.
	Close() error
}

// ShimClient is one shim connection. Every verb is mutex-guarded by the internal
// occupancy guard; lease POLICY is this package's, not the client's. It lists
// what this package calls itself: what it hands a client to asks for the rest
// of what it needs of one.
type ShimClient interface {
	shimclientSender
	shimclientEffort
	shimclientRemoteControl
	sessionRollBacker
	peerDeliveryResolver
	vendorTaskResolver
	// StartSession starts or resumes the session. Session facts travel only
	// here.
	StartSession(ctx context.Context, req *shimv1.StartSessionRequest) (*shimv1.StartSessionResponse, error)
	// SummarizeConversation summarizes a conversation of the workspace before
	// StartSession: compacts the one the start resumes, or summarizes another
	// for the daemon to carry into it. Its own call, so the start's bound
	// never covers a summarizer.
	SummarizeConversation(ctx context.Context, req *shimv1.SummarizeConversationRequest) (*shimv1.SummarizeConversationResponse, error)
	// WatchSession opens the session frame stream. Its first diagnostics push
	// is the readiness signal, healthy or not. The FRAME is handed on whole:
	// a frame is either a SessionUpdate or the landing-7 re-announcement of
	// the session's own SessionStarted, and the consumer tells them apart.
	WatchSession(ctx context.Context) (Stream[*shimv1.WatchSessionResponse], error)
	// SetSessionAutoCompaction turns the session's own compaction of a full
	// context on or off, from now on.
	SetSessionAutoCompaction(ctx context.Context, req *shimv1.SetSessionAutoCompactionRequest) (*shimv1.SetSessionAutoCompactionResponse, error)
	// Hibernate stands the session down for the idle sweep. It is NOT used by
	// the relaunch engine, which kills gracefully instead.
	Hibernate(ctx context.Context, req *shimv1.HibernateRequest) (*shimv1.HibernateResponse, error)
	// SendKeepalive asks the session for one keep-alive now. The daemon drives
	// every keep-alive through it; the shim runs no cadence of its own.
	SendKeepalive(ctx context.Context, req *shimv1.SendKeepaliveRequest) (*shimv1.SendKeepaliveResponse, error)
	// RetryVendorErrorNow asks the session for its scheduled vendor-error
	// retry at once (the user pressed RET in an empty composer).
	RetryVendorErrorNow(ctx context.Context, req *shimv1.RetryVendorErrorNowRequest) (*shimv1.RetryVendorErrorNowResponse, error)
	// NetworkChanged tells the shim this machine's network changed, so
	// whatever waits on the API is probed now (netwatch).
	NetworkChanged(ctx context.Context, req *shimv1.NetworkChangedRequest) (*shimv1.NetworkChangedResponse, error)
	// KillSession ends the session, gracefully unless forced.
	KillSession(ctx context.Context, req *shimv1.KillSessionRequest) (*shimv1.KillSessionResponse, error)
	// UpdateAgent delivers an answer, a consent, a prompt or a stop to an
	// agent.
	UpdateAgent(ctx context.Context, req *shimv1.UpdateAgentRequest) (*shimv1.UpdateAgentResponse, error)
	// StopBash stops one detached shell.
	StopBash(ctx context.Context, req *shimv1.StopBashRequest) (*shimv1.StopBashResponse, error)
	// ReadTranscripts lists every vendor conversation filed under the shim's
	// own working directory, read from the transcripts' own lines. It starts
	// no query and makes no model call.
	ReadTranscripts(ctx context.Context, req *shimv1.ReadTranscriptsRequest) (*shimv1.ReadTranscriptsResponse, error)
	// GetForkPoint asks a PARENT's shim where a fork of its conversation would
	// end if taken now, and how the parent's stored rows are bounded to it.
	GetForkPoint(ctx context.Context, req *shimv1.GetForkPointRequest) (*shimv1.GetForkPointResponse, error)
	// ForkSession makes a CHILD's shim's conversation a vendor fork of its
	// parent's, before any session starts on it.
	ForkSession(ctx context.Context, req *shimv1.ForkSessionRequest) (*shimv1.ForkSessionResponse, error)
	// Occupy takes the in-memory occupancy guard that backs WSM's lease row,
	// returning the release function. It refuses while another holder has it.
	Occupy(holder string) (release func(), err error)
	// Reaped answers the decoded exit WITHOUT consuming Exited, whose channel
	// carries exactly one value and is therefore owned by a single waiter. A
	// second party that needs the exit code as EVIDENCE — the watcher raising
	// the session's shim_died fault — reads it here instead of racing that
	// waiter for the value.
	Reaped() (shimapi.ExitInfo, bool)
	// StandingDown answers whether a KillSession or a DetachSession has been
	// asked of this shim.
	//
	// IT IS THE ONE PLACE THE DAEMON'S OWN TEARDOWN IS RECORDED, and every
	// route to ending a session -- `Fleet.KillSession`, the verbs' kill and
	// nuke, the rollout's stand-down, the drain's sweep -- reaches the shim
	// through `KillSession` above, which latches it before the verb goes. A
	// consumer that reads it therefore cannot be bypassed by a caller that
	// forgot to announce the teardown out of band; a caller that forgot is
	// exactly how a deliberate stand-down came to be recorded as a transport
	// fault.
	//
	// The latch is one-way once ordered: a shim that ended its session is
	// never asked to un-end it, and a revival is a new process with a new
	// client. A KillSession or DetachSession the shim REFUSED leaves the latch as it was.
	StandingDown() bool
	// StandDown ARMS the latch for a teardown this daemon is ordering, and
	// answers whether it was armed.
	//
	// It exists because the ask does not always reach the shim: a
	// `KillSession` that never answers is escalated to a process stop by the
	// daemon itself, and the escalation is the ordered teardown. Arming it
	// here, BEFORE the escalation, is what lets the exit watcher, the redialer
	// and the adopted-death witness read that departure as ordinary rather
	// than as a shim that died on its own.
	//
	// A DETACHED CLIENT ARMS NOTHING and answers false: that process belongs
	// to the successor daemon, so this daemon is ordering no teardown of it.
	// The latch is one-way, so arming an already-armed client is a no-op.
	StandDown() bool
	// Kill stops the process, recording who asked and why. ctx bounds the
	// call's WAITS -- the SIGTERM grace and the wait for the exit decode --
	// and never the reap itself, which runs on the client's own goroutine. A
	// ctx that ends inside the grace ESCALATES to the SIGKILL rather than
	// leaving a signalled process standing, and says so in its error.
	Kill(ctx context.Context, attr shimapi.KillAttribution) error
	// Detach stops supervising while LEAVING THE PROCESS RUNNING — the
	// handover's per-workspace transfer.
	Detach()
	// PID is the supervised process's pid.
	PID() int
}

// Supervisor brings shim processes up and adopts surviving ones.
type Supervisor interface {
	// Spawn starts a shim, dials it, and returns once WatchSession is
	// connected and the shim has pushed its first diagnostics arm. An
	// UNHEALTHY arm is an ANSWER and completes the bring-up; its faults reach
	// the workspace health path through the watcher the caller then attaches.
	// A dead process ends bring-up at once with its exit decoding and stderr
	// ring, never a timeout.
	Spawn(ctx context.Context, spec ShimSpec) (ShimClient, error)
	// Adopt dials a shim that is already running — a crash boot's surviving
	// process, or a handover's transferred one — and supervises it without
	// spawning. In-flight work survives; a surviving shim is never
	// killed-and-restarted. The workspace dir is required because every
	// record an adopted client writes is workspace-bound (a global write would
	// be the invariant violation) and because the adopted-death witness is
	// keyed on the workspace's kernel lock.
	Adopt(ctx context.Context, ws ids.WorkspaceID, workspaceDir string, udsPath string) (ShimClient, error)
	// SpawnedFor answers whether this supervisor still owns a shim it
	// STARTED for that workspace, with its pid. The bring-up's adoption path
	// reads it before it adopts: a shim this daemon spawned and still
	// supervises must never become a SECOND client of the same process.
	SpawnedFor(ws ids.WorkspaceID) (int, bool)
	// StandingDown answers the latch. A bring-up reads it before it spawns:
	// a daemon that is leaving must not start a process nothing will be left
	// to stop.
	StandingDown() bool
}

// Stream is one server stream of a shim (shimclient.Stream, an alias of the
// same two methods, which is how a connection's streams are this package's
// too). Recv returns io.EOF only on a producer-side end.
type Stream[T any] = interface {
	// Recv blocks for the next frame.
	Recv() (T, error)
	// Close ends the stream from this side.
	Close()
}

// ShimSpec is everything a spawn needs. It is shimclient.Spec field for field,
// which cmd/zettel converts it to, so the two cannot differ and still build.
type ShimSpec struct {
	// WorkspaceID identifies the workspace the shim serves.
	WorkspaceID ids.WorkspaceID
	// WorkspaceDir is the spawned process's cwd.
	WorkspaceDir string
	// UDSPath is the --listen socket.
	UDSPath string
	// StoreSocket is the --store-socket path.
	StoreSocket string
	// ConfigDir is CLAUDE_CONFIG_DIR: the account root.
	ConfigDir string
	// ShimBuildSHA is SHIM_BUILD_SHA.
	ShimBuildSHA string
	// NodeBin is the node binary.
	NodeBin string
	// MainJS is agent-shim/claude/shim/dist/main.js.
	MainJS string
	// Fake adds --fake. The spawn is ALSO forced fake when ForbidVendor is
	// set or when this daemon's own contracts forbid vendor calls: under the
	// guard a real-vendor shim is not something the daemon may start, and
	// forcing the fake is how a guarded run still creates and forks
	// workspaces instead of being refused (see `fakeMode`).
	Fake bool
	// LogSink is the already-open shim log sink passed as fd 3. It is NEVER a
	// pipe to the daemon's stderr.
	LogSink *os.File
	// LogWarningsSink is the already-open warnings twin of LogSink, passed
	// as fd 6: where the shim writes its warn and error records.
	LogWarningsSink *os.File
	// ForbidVendor sets ZETTEL_FORBID_VENDOR_CALLS=1 (tests). It also
	// forces the spawn into fake mode, because a child told the vendor is
	// forbidden must not be asked to reach it.
	ForbidVendor bool
	// StateDir is ZETTEL_STATE_DIR for the child: the ONE state root the
	// daemon, Emacs and the skills must all resolve. Empty inherits this
	// daemon's own, which is correct only when the daemon took its own from
	// the environment rather than from -state-dir.
	StateDir string
	// SessionID is ZETTEL_SESSION_ID, the host session identity, for LOG
	// CORRELATION only; session facts still travel exclusively in
	// StartSession. Empty omits it.
	SessionID string
	// Spawned is called with the child's identity (its pid and kernel start
	// stamp, startingshim.Identify) the INSTANT the fork returns,
	// synchronously, before the bring-up this Spawn then blocks on.
	//
	// IT IS THE ONLY MOMENT THAT WILL DO. Spawn does not return at the fork:
	// it returns once the shim has bound its socket, dialed and pushed its
	// first diagnostics -- ~110ms of Node startup on a healthy box -- and a
	// daemon killed inside that window leaves a shim that holds no lock, is
	// bound to nothing and is recorded nowhere. Its successor then reads "lock
	// free, socket absent", spawns a second shim onto the one session socket,
	// and that shim refuses the bind and dies. The callback is where the pid
	// is made DURABLE (wsm.SetSpawnedShim) so the successor can tell a
	// starting shim from no shim at all, and the stamp is what tells it that
	// shim from whatever process the kernel hands the pid to after it exits.
	//
	// It must not block on anything but a local write: the supervisor calls it
	// on the spawn's own goroutine, between the fork and the bring-up.
	Spawned func(spawn ids.ProcessIdentity)
}
