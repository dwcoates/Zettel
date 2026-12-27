package merge

import (
	"context"
	"time"

	"zettel/daemon/internal/mergerecord"
	"zettel/daemon/internal/state/displaystate"
	frontendv1 "zettel/proto/frontend/v1"
	testrunv1 "zettel/proto/testrun/v1"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/shared/ids"
)

// State is the daemon's durable state as the merge queue reads and writes it:
// the queues, the ledger and the deploy checks, and the workspaces, sessions and
// turns they move. The state client is one (internal/wsm, whose DB says what each
// method promises).
type State interface {
	linkReads
	sourceReads

	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	WorkspaceHeadsOf(ctx context.Context, ids []ids.WorkspaceID) (map[ids.WorkspaceID]workspacestate.WorkspaceHead, error)
	WorkspaceByDir(ctx context.Context, dir string) (workspacestate.Workspace, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
	MarkFinished(ctx context.Context, id ids.WorkspaceID, finish workspacestate.Finish) error
	RequireNoOpenChildren(ctx context.Context, ids ...ids.WorkspaceID) error
	RequireOpenLandingTarget(ctx context.Context, id ids.WorkspaceID) error
	SetMergedAt(ctx context.Context, id ids.WorkspaceID, at time.Time, commits *uint32) error
	CreationJobsOf(ctx context.Context, ids []ids.WorkspaceID) (map[ids.WorkspaceID]workspacestate.CreationJob, error)
	Session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, bool, error)
	HoldMergeRestoreModel(ctx context.Context, id ids.WorkspaceID, model string) error
	MergeRestoreModel(ctx context.Context, id ids.WorkspaceID) (string, bool, error)
	ClearMergeRestoreModel(ctx context.Context, id ids.WorkspaceID) error
	MergeSwitchedModel(ctx context.Context, id ids.WorkspaceID) (bool, error)
	AcquireLeaseAs(ctx context.Context, id ids.WorkspaceID, lease ids.LeaseID, holder sessionstate.LeaseHolder, policy sessionstate.LeasePolicy) (sessionstate.Lease, error)
	ReleaseLease(ctx context.Context, leaseID ids.LeaseID) error
	Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error)
	HeldPromptByTurn(ctx context.Context, turn ids.TurnID) (promptstate.HeldPrompt, bool, error)
	HeldPrompts(ctx context.Context, id ids.WorkspaceID) ([]promptstate.HeldPrompt, error)
	TurnCloses(ctx context.Context, id ids.WorkspaceID, turns []ids.TurnID) (map[ids.TurnID]promptstate.RecordedClose, error)
	RecordedTurns(ctx context.Context, id ids.WorkspaceID, turns []ids.TurnID) (map[ids.TurnID]bool, error)
	OpenTurns(ctx context.Context, id ids.WorkspaceID) ([]promptstate.Turn, error)
	AllDisplacedTurns(ctx context.Context) ([]promptstate.Turn, error)
	RecordUndeployedLanding(ctx context.Context, landing deploystate.UndeployedLanding) error
	RecordMergeLanding(ctx context.Context, landing mergestate.MergeLanding) (bool, error)
	MergeLandingsIn(ctx context.Context, repo mergestate.RepoKey, since time.Time, until time.Time) ([]mergestate.MergeLanding, time.Time, error)
	TakeUnjudgedMergeLandings(ctx context.Context, repo mergestate.RepoKey, until time.Time, at time.Time) ([]mergestate.MergeLanding, error)
	UnjudgedLandingOf(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID) (bool, error)
	OpenMergeLedger(ctx context.Context, id ids.WorkspaceID, lease ids.LeaseID) error
	HoldMergeRound(ctx context.Context, lease ids.LeaseID, at *time.Time) (bool, error)
	HeldMergeRounds(ctx context.Context) (map[ids.LeaseID]time.Time, error)
	RecordTabInterval(ctx context.Context, lease ids.LeaseID, interval sessionstate.TabInterval) error
	MergeLedger(ctx context.Context, id ids.WorkspaceID) ([]mergestate.MergeLedgerEntry, error)
	MergeLedgerWorkspace(ctx context.Context, lease ids.LeaseID) (ids.WorkspaceID, error)
	AppendMergeRecordEvent(ctx context.Context, id string, event mergerecord.Event) error
	MergeRecordHistory(ctx context.Context, id string) (mergerecord.History, error)
	LiveMergeRecords(ctx context.Context) ([]string, error)
	PutMergeProgress(ctx context.Context, p mergestate.MergeProgress) error
	MergeProgressOf(ctx context.Context, id ids.WorkspaceID) (mergestate.MergeProgress, bool, error)
	SweepOrphanedMergeState(ctx context.Context, at time.Time) (mergestate.OrphanedMergeState, error)
	DropMergeProgress(ctx context.Context, lease ids.LeaseID) (bool, error)
	WorkspaceSummaryOf(ctx context.Context, id ids.WorkspaceID) (workspacestate.WorkspaceSummary, bool, error)
	RecordTestCases(ctx context.Context, id ids.WorkspaceID, cases []*testrunv1.TestSelection, at int64) error
	AdoptMergeLease(ctx context.Context, id ids.WorkspaceID, lease ids.LeaseID) (sessionstate.Lease, error)
	RequestMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, source mergestate.MergeSource, at time.Time) error
	RequestOneShotMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, source mergestate.MergeSource, at time.Time) error
	QueueMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, ledger ids.LeaseID) (int, error)
	StepAsideMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, aside mergestate.MergeAside) (mergestate.MergeSlot, error)
	ReturnRemediatedMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, lease ids.LeaseID, workedOn []ids.WorkspaceID) (mergestate.MergeReturn, error)
	RecordResolvedRebase(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, resolved mergestate.ResolvedRebase) error
	ClearResolvedRebase(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID) (bool, error)
	DeclareAlreadyLanded(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, reason string) error
	DeclareDroppedCommit(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, commit string, reason string) error
	MoveMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, move mergestate.MergeMove) (mergestate.MergeMoveOutcome, error)
	MoveMergeTo(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, anchor ids.WorkspaceID, side mergestate.MergeSide) (bool, error)
	PlaceMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, place mergestate.MergePlace) (bool, error)
	PrioritizeMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID) (bool, error)
	AdmitMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID) error
	ReturnAdmittedMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, ledger ids.LeaseID) error
	SetMergeColdGated(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID) (bool, error)
	ClearMergeColdGated(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, workedOn []ids.WorkspaceID) (bool, error)
	RequeueAdmittedMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, lease ids.LeaseID, ledger ids.LeaseID, coldGated bool) error
	RemoveMergeQueueEntry(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, cause string) error
	LeaveQueueDeploying(ctx context.Context, m deploystate.DeployingMerge, cause string) (*deploystate.DeployingMerge, error)
	RequeuePausedMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, lease ids.LeaseID, ledger ids.LeaseID) error
	DropAdmittedMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, lease ids.LeaseID, cause string) error
	OffQueueMerges(ctx context.Context) ([]mergestate.OffQueueMerge, error)
	OffQueueMergeOf(ctx context.Context, id ids.WorkspaceID) (mergestate.OffQueueMerge, bool, error)
	MergesNamed(ctx context.Context, name string) (mergestate.NamedMerges, error)
	RequeueOffQueueMerge(ctx context.Context, repo mergestate.RepoKey, id ids.WorkspaceID, place mergestate.RequeuePlacement, model string, at time.Time) (mergestate.MergeSource, error)
	DiscardOffQueueMerge(ctx context.Context, id ids.WorkspaceID) error
	MergeQueue(ctx context.Context, repo mergestate.RepoKey) ([]mergestate.MergeQueueEntry, error)
	AllMergeQueues(ctx context.Context) (map[mergestate.RepoKey][]mergestate.MergeQueueEntry, error)
	SetMergeQueuePaused(ctx context.Context, repo mergestate.RepoKey, pause *mergestate.MergeQueuePause) error
	MergeQueuePaused(ctx context.Context, repo mergestate.RepoKey) (bool, error)
	MergeQueuePause(ctx context.Context, repo mergestate.RepoKey) (*mergestate.MergeQueuePause, error)
	SetDeployHold(ctx context.Context, repo mergestate.RepoKey, held bool, at time.Time) error
	RecordDeploySkip(ctx context.Context, repo mergestate.RepoKey) error
	DeployHoldOf(ctx context.Context, repo mergestate.RepoKey) (deploystate.DeployHold, error)
	SetQueueContextOptimization(ctx context.Context, repo mergestate.RepoKey, to mergestate.QueueContextOptimization) error
	QueueContextOptimizationOf(ctx context.Context, repo mergestate.RepoKey) (mergestate.QueueContextOptimization, error)
	QueueBatchingOf(ctx context.Context, repo mergestate.RepoKey) (mergestate.QueueBatching, error)
	UpdateQueueBatching(ctx context.Context, repo mergestate.RepoKey, at time.Time, change func(*mergestate.QueueBatching) error) (mergestate.QueueBatching, error)
	QueueDrainOwed(ctx context.Context, repo mergestate.RepoKey) (bool, error)
	ClearQueueDrainOwed(ctx context.Context, repo mergestate.RepoKey) error
	OweDeployCheck(ctx context.Context, repo mergestate.RepoKey, at time.Time, version string) (*deploystate.ReplacedDeployCheck, error)
	DeployingMergeOf(ctx context.Context, repo mergestate.RepoKey) (*deploystate.DeployingMerge, error)
	MergeQueueDeployingOf(ctx context.Context, repo mergestate.RepoKey) (deploystate.MergeQueueDeploying, error)
	EndDeployingMerge(ctx context.Context, repo mergestate.RepoKey, from deploystate.DeployingStage) (*deploystate.DeployingMerge, error)
	UncheckedDeployingMerges(ctx context.Context) ([]deploystate.DeployingMerge, error)
	DeployCheckOf(ctx context.Context, repo mergestate.RepoKey) (*deploystate.DeployCheck, error)
	MarkDeployCheckPrompted(ctx context.Context, repo mergestate.RepoKey, owed time.Time, at time.Time, turn ids.TurnID) (bool, error)
	MarkDeployCheckResumed(ctx context.Context, repo mergestate.RepoKey, owed time.Time, turn ids.TurnID) (bool, error)
	EscalateDeployCheck(ctx context.Context, repo mergestate.RepoKey, owed time.Time, brief string) (bool, error)
	MarkEscalationTold(ctx context.Context, repo mergestate.RepoKey, owed time.Time) (bool, error)
	ReleaseDeployCheck(ctx context.Context, repo mergestate.RepoKey, owed time.Time) (deploystate.DeployCheckRelease, error)
	DispatchDeployCheck(ctx context.Context, repo mergestate.RepoKey, owed time.Time, at time.Time, turn deploystate.FixerTurn) (bool, error)
	DeployProblems(ctx context.Context, repo mergestate.RepoKey) ([]deploystate.DeployProblem, error)
	TakeOnDeployProblems(ctx context.Context, repo mergestate.RepoKey, keys []deploystate.ProblemKey, findings string, at time.Time) error
	FixDeployProblems(ctx context.Context, repo mergestate.RepoKey, at time.Time) (int, error)
	RecordGateFailures(ctx context.Context, repo mergestate.RepoKey, failures []deploystate.GateTestFailure) error
	PromoteRaces(ctx context.Context, repo mergestate.RepoKey, passes []deploystate.TestPass) (deploystate.RacePromotions, error)
	UnpromotedGateFailures(ctx context.Context, repo mergestate.RepoKey, merge string, failed []deploystate.TestPass) ([]deploystate.RaceFindingRef, error)
	RaceFindings(ctx context.Context, repo mergestate.RepoKey) ([]deploystate.RaceFinding, error)
	CheckRaceFindings(ctx context.Context, repo mergestate.RepoKey, refs []deploystate.RaceFindingRef) error
	TakeOnRaceFindings(ctx context.Context, repo mergestate.RepoKey, refs []deploystate.RaceFindingRef, at time.Time) error
	CloseRaceFindings(ctx context.Context, repo mergestate.RepoKey, refs []deploystate.RaceFindingRef, at time.Time) error
	FixRaceFindings(ctx context.Context, repo mergestate.RepoKey, at time.Time) (int, error)
	IgnoredRecordKinds(ctx context.Context) ([]deploystate.IgnoredRecordKind, error)
	IgnoreRecordKind(ctx context.Context, k deploystate.IgnoredRecordKind) error
	UnignoreRecordKind(ctx context.Context, operation string, messageContains string) (bool, error)
	RecordLogSiteMark(ctx context.Context, now func() time.Time) (time.Time, error)
	CheckedThrough(ctx context.Context, repo mergestate.RepoKey) (time.Time, bool, error)
	RecordDeployCheckWindow(ctx context.Context, repo mergestate.RepoKey, owed time.Time, w deploystate.CheckWindow) (bool, error)
	DeployCheckWindowOf(ctx context.Context, repo mergestate.RepoKey) (deploystate.CheckWindow, bool, error)
	LeadOf(ctx context.Context, kind workspacestate.SpaceKind, repo ids.RepoID) (workspacestate.Lead, bool, error)
	LeadRepoOf(ctx context.Context, kind workspacestate.SpaceKind, ws ids.WorkspaceID) (ids.RepoID, bool, error)
	RecordMergeQueueLead(ctx context.Context, key mergestate.RepoKey, ws ids.WorkspaceID) error
	MarkLeadBriefed(ctx context.Context, kind workspacestate.SpaceKind, repo ids.RepoID) error
	OweProductionCheck(ctx context.Context, repo mergestate.RepoKey, at time.Time, version string) (deploystate.ProductionCheck, deploystate.ProductionOwing, error)
	PauseProduction(ctx context.Context, repo mergestate.RepoKey, at time.Time) ([]deploystate.ProductionCheck, error)
	ResumeProduction(ctx context.Context, repo mergestate.RepoKey, at time.Time) error
	ProductionPauseOf(ctx context.Context, repo mergestate.RepoKey) (deploystate.ProductionPause, error)
	DropProductionCheck(ctx context.Context, repo mergestate.RepoKey, at time.Time) (bool, error)
	MarkProductionChecksDue(ctx context.Context, repo mergestate.RepoKey, at time.Time) (int, error)
	ProductionCheckOf(ctx context.Context, repo mergestate.RepoKey) (*deploystate.ProductionCheck, error)
	PreviousProductionSpan(ctx context.Context, repo mergestate.RepoKey, until time.Time) (deploystate.ProductionCheck, bool, error)
	MarkProductionCheckPrompted(ctx context.Context, repo mergestate.RepoKey, until time.Time, at time.Time, turn ids.TurnID) (bool, error)
	RetellProductionCheck(ctx context.Context, repo mergestate.RepoKey, until time.Time) (bool, error)
	MarkProductionCheckResumed(ctx context.Context, repo mergestate.RepoKey, until time.Time, turn ids.TurnID) (bool, error)
	DecideProductionCheck(ctx context.Context, repo mergestate.RepoKey, until time.Time, at time.Time, decision deploystate.ProductionDecision, summary string, children []deploystate.ProductionChild) error
	RecordApprovedProductionChildren(ctx context.Context, repo mergestate.RepoKey, at time.Time, children []deploystate.ProductionChild) error
	OwnedSites(ctx context.Context, repo mergestate.RepoKey) (map[string]ids.WorkspaceID, error)
	FixedSites(ctx context.Context, repo mergestate.RepoKey) ([]deploystate.FixedSite, error)
	ProductionChildOf(ctx context.Context, ws ids.WorkspaceID) (deploystate.ProductionChild, bool, error)
	ProductionChildrenOf(ctx context.Context, repo mergestate.RepoKey) ([]deploystate.ProductionChild, error)
	ProductionChildrenOpenSince(ctx context.Context, repo mergestate.RepoKey, since time.Time) ([]deploystate.ProductionChild, error)
	FoldProductionChild(ctx context.Context, folded ids.WorkspaceID, surviving ids.WorkspaceID, at time.Time) error
	EndProductionChild(ctx context.Context, ws ids.WorkspaceID, how deploystate.ProductionChildEnding, at time.Time) (bool, error)
	RecordDeployCheckEnding(ctx context.Context, repo mergestate.RepoKey, owed time.Time, ending deploystate.DeployEnding) (bool, error)
	OwedDeployCheckStart(ctx context.Context, repo mergestate.RepoKey) (time.Time, bool, error)
	BeginRemediationFinish(ctx context.Context, f deploystate.RemediationFinish) (deploystate.RemediationFinish, error)
	SendRemediationBack(ctx context.Context, ws ids.WorkspaceID, from deploystate.RemediationStep, turn deploystate.FixerTurn, at time.Time) (moved bool, watched bool, err error)
	RemediationFinishOf(ctx context.Context, ws ids.WorkspaceID) (*deploystate.RemediationFinish, error)
	RemediationFinishes(ctx context.Context) ([]deploystate.RemediationFinish, error)
	EndRemediationFinish(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	EndStoppedRemediationFinish(ctx context.Context, ws ids.WorkspaceID, sentBack ids.TurnID) (bool, error)
	DeployCheckHoldOf(ctx context.Context, repo mergestate.RepoKey) (deploystate.DeployCheckHold, error)
	PassRemediationGate(ctx context.Context, ws ids.WorkspaceID, head string, at time.Time) (bool, error)
	RecordRemediationLanded(ctx context.Context, ws ids.WorkspaceID, head string, paths []string, at time.Time) (bool, error)
	EndRemediationFinishesOf(ctx context.Context, repo mergestate.RepoKey) (int, error)
	SubscribeMergeQueue(ctx context.Context, sub noticestate.MergeQueueSubscription) (bool, error)
	UnsubscribeMergeQueue(ctx context.Context, subscriber ids.WorkspaceID, repo mergestate.RepoKey) (bool, error)
	ColdGate(ctx context.Context, id ids.WorkspaceID) (sessionstate.ColdGateRecord, bool, error)
	QueueBypass(ctx context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error)
	WorkspaceLinksOf(ctx context.Context, ids []ids.WorkspaceID) (map[ids.WorkspaceID][]linkstate.WorkspaceLink, error)
	WorkspaceSlackOrigin(ctx context.Context, id ids.WorkspaceID) (string, bool, error)
	WorkspaceOriginator(ctx context.Context, id ids.WorkspaceID) (string, bool, error)
	PutFinishProgress(ctx context.Context, id ids.WorkspaceID, progress workspacestate.FinishProgress) error
	WorkspaceFinishProgress(ctx context.Context, id ids.WorkspaceID) (workspacestate.FinishProgress, bool, error)
	ClearFinishProgress(ctx context.Context, id ids.WorkspaceID) error
	MatchDurableFeedRows(ctx context.Context, scope []ids.WorkspaceID, match func(ids.WorkspaceID, string) bool) ([]displaystate.DurableFeedRow, error)
	PutMergeTestsRunOutput(ctx context.Context, id ids.WorkspaceID, rowID string, output *frontendv1.FeedMergeTestsRunPaintedOutput) (stored bool, err error)
}
