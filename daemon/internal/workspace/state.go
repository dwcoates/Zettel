package workspace

import (
	"context"
	"time"

	"zettel/daemon/internal/state/displaystate"
	"zettel/daemon/internal/state/faultstate"
	"zettel/daemon/internal/state/rowvalues"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/watchkeys"
)

// State is the daemon's durable state as the workspace verbs and sessions read
// and write it. The state client is one (internal/wsm, whose DB says what each
// method promises).
type State interface {
	bridgeSessions
	health.FaultStore

	RegisterWorkspace(ctx context.Context, dir string, facts workspacestate.RegisterFacts) (workspacestate.Workspace, bool, error)
	RegisterThread(ctx context.Context, dir string, name string) (workspacestate.Workspace, error)
	Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	FileIntoSpace(ctx context.Context, ws ids.WorkspaceID, filing workspacestate.Filing) (ids.WorkspaceID, error)
	WorkspaceByDir(ctx context.Context, dir string) (workspacestate.Workspace, error)
	ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error)
	RefuseTemporary(dir string) error
	ListRepositories(ctx context.Context) ([]workspacestate.Repository, error)
	SetRepositoryFolded(ctx context.Context, id ids.RepoID, folded bool) error
	SetSubsectionFolded(ctx context.Context, id ids.SubsectionID, folded bool) error
	SetChildrenFolded(ctx context.Context, id ids.WorkspaceID, folded bool) error
	ExpandChildrenWithAncestry(ctx context.Context, id ids.WorkspaceID) ([]viewstate.OpenedFold, error)
	MarkFinished(ctx context.Context, id ids.WorkspaceID, finish workspacestate.Finish) error
	FinishDeparentingChildren(ctx context.Context, id ids.WorkspaceID, finish workspacestate.Finish) ([]workspacestate.FamilyRef, error)
	OwePurge(ctx context.Context, id ids.WorkspaceID, at time.Time) error
	OwePlacementNote(ctx context.Context, id ids.WorkspaceID, at time.Time) error
	TakeOwedPlacementNote(ctx context.Context, id ids.WorkspaceID) (bool, error)
	RequireOpenParent(ctx context.Context, parent ids.WorkspaceID) error
	RefuseFamilyFinish(ctx context.Context, id ids.WorkspaceID, policy workspacestate.ChildrenPolicy) error
	OpenChildren(ctx context.Context, parent ids.WorkspaceID) ([]workspacestate.FamilyRef, error)
	Reopen(ctx context.Context, id ids.WorkspaceID, serving ids.InstanceID) error
	Select(ctx context.Context, id ids.WorkspaceID, write displaystate.SelectionWrite, narrowed *ids.WorkspaceID, at time.Time) (viewstate.Selection, error)
	Current(ctx context.Context) (*ids.WorkspaceID, error)
	SetPriority(ctx context.Context, id ids.WorkspaceID, p *watchkeys.Priority) error
	SetDisabled(ctx context.Context, id ids.WorkspaceID, disabled bool, at time.Time) error
	HideFamily(ctx context.Context, root ids.WorkspaceID, at time.Time) ([]ids.WorkspaceID, error)
	ShowFamily(ctx context.Context, root ids.WorkspaceID) ([]ids.WorkspaceID, error)
	SetParent(ctx context.Context, id ids.WorkspaceID, retarget workspacestate.Retarget) (workspacestate.ParentChange, error)
	RestoreParent(ctx context.Context, change workspacestate.ParentChange) (stale bool, err error)
	SwapPlaces(ctx context.Context, ws ids.WorkspaceID, target ids.WorkspaceID) error
	MoveWorkspace(ctx context.Context, ws ids.WorkspaceID, target ids.WorkspaceID) error
	ReadArrangement(ctx context.Context) (viewstate.Arrangement, error)
	InOneRead(ctx context.Context, fn func(context.Context) error) error
	CreateSubsection(ctx context.Context, repo ids.RepoID, name string) (workspacestate.Subsection, error)
	CreateAgentSubsection(ctx context.Context, creator ids.WorkspaceID, name string, members []ids.WorkspaceID) (workspacestate.Subsection, error)
	RenameSubsection(ctx context.Context, id ids.SubsectionID, name string) error
	DeleteSubsection(ctx context.Context, id ids.SubsectionID) error
	MoveSubsection(ctx context.Context, id ids.SubsectionID, to viewstate.Anchor) error
	MoveRepository(ctx context.Context, id ids.RepoID, before *ids.RepoID) error
	MoveRepositoryBlock(ctx context.Context, parent ids.WorkspaceID, repo ids.RepoID, before *ids.RepoID) error
	MoveChild(ctx context.Context, ws ids.WorkspaceID, before *ids.WorkspaceID) error
	PlaceWorkspaces(ctx context.Context, ws []ids.WorkspaceID, into *ids.SubsectionID, at viewstate.Anchor) error
	PlaceWorkspacesByAgent(ctx context.Context, ws []ids.WorkspaceID, into *ids.SubsectionID, at viewstate.Anchor) error
	SetAttention(ctx context.Context, id ids.WorkspaceID, on bool) error
	SetInteractedAt(ctx context.Context, id ids.WorkspaceID, at time.Time) error
	SetMergedAt(ctx context.Context, id ids.WorkspaceID, at time.Time, commits *uint32) error
	Forget(ctx context.Context, id ids.WorkspaceID) (workspacestate.ForgetReport, error)
	ForgetRepository(ctx context.Context, id ids.RepoID) (workspacestate.RetireReport, error)
	PutCreationJob(ctx context.Context, job workspacestate.CreationJob) error
	DeleteCreationJob(ctx context.Context, id ids.WorkspaceID) error
	CreationJob(ctx context.Context, id ids.WorkspaceID) (workspacestate.CreationJob, bool, error)
	PutSession(ctx context.Context, s sessionstate.Session) error
	Session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, bool, error)
	Sessions(ctx context.Context) ([]sessionstate.Session, error)
	SetSessionTerminal(ctx context.Context, id ids.WorkspaceID, t sessionstate.SessionTerminal) error
	ParkSession(ctx context.Context, id ids.WorkspaceID, detail string, at time.Time) error
	RetireParkInRemoteControl(ctx context.Context, id ids.WorkspaceID) (bool, error)
	SetVendorSessionID(ctx context.Context, id ids.WorkspaceID, vendorSessionID string) (string, error)
	FreshConversationAnnounced(ctx context.Context, id ids.WorkspaceID, vendorSessionID string) (bool, error)
	SetSessionModel(ctx context.Context, id ids.WorkspaceID, model string) error
	ClearSessionTerminal(ctx context.Context, id ids.WorkspaceID) error
	SetSpawnedShim(ctx context.Context, id ids.WorkspaceID, spawn *ids.ProcessIdentity) error
	RetireSpawnedShim(ctx context.Context, id ids.WorkspaceID, spawn ids.ProcessIdentity) (bool, error)
	AcquireLease(ctx context.Context, id ids.WorkspaceID, holder sessionstate.LeaseHolder, policy sessionstate.LeasePolicy) (sessionstate.Lease, error)
	ReleaseLease(ctx context.Context, leaseID ids.LeaseID) error
	Lease(ctx context.Context, id ids.WorkspaceID) (sessionstate.Lease, bool, error)
	HeldPromptByTurn(ctx context.Context, turn ids.TurnID) (promptstate.HeldPrompt, bool, error)
	HeldPrompts(ctx context.Context, id ids.WorkspaceID) ([]promptstate.HeldPrompt, error)
	PutTurn(ctx context.Context, t promptstate.Turn) error
	OpenTurns(ctx context.Context, id ids.WorkspaceID) ([]promptstate.Turn, error)
	HasTurns(ctx context.Context, id ids.WorkspaceID) (bool, error)
	HasTurnOfOrigin(ctx context.Context, id ids.WorkspaceID, origin string) (bool, error)
	RecentConversationPrompts(ctx context.Context, id ids.WorkspaceID, limit int) ([]promptstate.ConversationPrompt, error)
	BindSession(ctx context.Context, sess sessionstate.Session, owed *rowvalues.OwedStartWork) error
	BindSessionToOwnFork(ctx context.Context, sess sessionstate.Session, parentVendorSessionID string, owed *rowvalues.OwedStartWork) error
	OwedStartWork(ctx context.Context, id ids.WorkspaceID) (rowvalues.OwedStartWork, bool, error)
	SettleOwedStartWork(ctx context.Context, id ids.WorkspaceID, summary string) error
	PutPendingFork(ctx context.Context, fork sessionstate.PendingFork) error
	PendingFork(ctx context.Context, id ids.WorkspaceID) (sessionstate.PendingFork, bool, error)
	ResolveFork(ctx context.Context, vendorSessionID string, lineage sessionstate.ForkLineage) error
	Lineage(ctx context.Context, id ids.WorkspaceID) ([]sessionstate.ForkLineage, error)
	OweResumption(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, at time.Time) error
	ClaimIdempotencyKey(ctx context.Context, id ids.WorkspaceID, key string, turn ids.TurnID) (promptstate.IdempotencyClaim, error)
	AcceptIdempotencyKey(ctx context.Context, id ids.WorkspaceID, key string, turn ids.TurnID) error
	SubmissionAccepted(ctx context.Context, id ids.WorkspaceID, key string) (bool, error)
	SubmissionClaimed(ctx context.Context, id ids.WorkspaceID, key string) (bool, error)
	CreateTask(ctx context.Context, title string) (workspacestate.Task, error)
	UpdateTask(ctx context.Context, id ids.TaskID, change workspacestate.TaskChange) error
	Tasks(ctx context.Context) ([]workspacestate.Task, error)
	SetMergedSectionFolded(ctx context.Context, folded bool) error
	SetBacklogFolded(ctx context.Context, folded bool) error
	SetOpenSectionFolded(ctx context.Context, folded bool) error
	SetShownSection(ctx context.Context, section viewstate.ShownSection) error
	SetSectionHeights(ctx context.Context, changes []viewstate.SectionHeightChange) error
	SidebarView(ctx context.Context) (viewstate.SidebarView, error)
	AssignWorkspaceTask(ctx context.Context, id ids.WorkspaceID, task *ids.TaskID) error
	WorkspaceSummaryOf(ctx context.Context, id ids.WorkspaceID) (workspacestate.WorkspaceSummary, bool, error)
	WorkspaceActivityOf(ctx context.Context, id ids.WorkspaceID) (string, bool, error)
	PutColdReadPayment(ctx context.Context, id ids.WorkspaceID, p sessionstate.ColdReadPayment) error
	DropColdReadPayment(ctx context.Context, id ids.WorkspaceID) error
	ColdReadPaymentOf(ctx context.Context, id ids.WorkspaceID) (sessionstate.ColdReadPayment, bool, error)
	OffQueueMergeOf(ctx context.Context, id ids.WorkspaceID) (mergestate.OffQueueMerge, bool, error)
	AllMergeQueues(ctx context.Context) (map[mergestate.RepoKey][]mergestate.MergeQueueEntry, error)
	SetAutoCompactionOff(ctx context.Context, ws ids.WorkspaceID, off bool) (bool, error)
	OweCompaction(ctx context.Context, ws ids.WorkspaceID) (bool, error)
	BindNewConversation(ctx context.Context, id ids.WorkspaceID, at time.Time) error
	RequestFinish(ctx context.Context, id ids.WorkspaceID, request workspacestate.FinishRequest) error
	WithdrawFinishRequest(ctx context.Context, id ids.WorkspaceID) (bool, error)
	FinishRequests(ctx context.Context) ([]ids.WorkspaceID, error)
	RefusePlacement(ctx context.Context, repoDir string, p workspacestate.RegisterPlacement, parent *ids.WorkspaceID) error
	IsIntake(ctx context.Context, id ids.WorkspaceID) (bool, error)
	CardAddressees(ctx context.Context, card workspacestate.IntakeCard) (workspacestate.CardAddressees, error)
	SetAwaiting(ctx context.Context, id ids.WorkspaceID, awaited *ids.WorkspaceID) error
	ColdGate(ctx context.Context, id ids.WorkspaceID) (sessionstate.ColdGateRecord, bool, error)
	SetColdGate(ctx context.Context, id ids.WorkspaceID, rec sessionstate.ColdGateRecord) error
	ClearColdGate(ctx context.Context, id ids.WorkspaceID) (bool, error)
	WorkspaceSelections(ctx context.Context, id ids.WorkspaceID) (sessionstate.Selections, bool, error)
	RemoteControl(ctx context.Context, id ids.WorkspaceID) (sessionstate.RemoteControl, error)
	RemoteControlsOf(ctx context.Context, ids []ids.WorkspaceID) (map[ids.WorkspaceID]sessionstate.RemoteControl, error)
	SetRemoteControlMode(ctx context.Context, id ids.WorkspaceID, change sessionstate.RemoteControlChange) (bool, error)
	SetTreeWrapColumns(ctx context.Context, id ids.WorkspaceID, columns *uint32) error
	QueueBypass(ctx context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error)
	QueueBypassesOf(ctx context.Context, ids []ids.WorkspaceID) (map[ids.WorkspaceID]sessionstate.QueueBypass, error)
	TakeQueueBypass(ctx context.Context, id ids.WorkspaceID, at time.Time) error
	ReleaseQueueBypass(ctx context.Context, id ids.WorkspaceID) error
	SwapParkedConversation(ctx context.Context, id ids.WorkspaceID, steppedOut string, at time.Time, resumesParked bool) error
	AccountModelCatalog(ctx context.Context, configDir string) (*conversationv1.ModelCatalog, bool, error)
	WorkspaceBook(ctx context.Context, id ids.WorkspaceID) (string, bool, error)
	SetWorkspaceBook(ctx context.Context, id ids.WorkspaceID, book string) error
	WorkspaceLinks(ctx context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error)
	WorkspaceLinksOf(ctx context.Context, ids []ids.WorkspaceID) (map[ids.WorkspaceID][]linkstate.WorkspaceLink, error)
	SetWorkspaceLink(ctx context.Context, id ids.WorkspaceID, set linkstate.LinkSet) ([]linkstate.WorkspaceLink, error)
	RelabelWorkspaceLinks(ctx context.Context, id ids.WorkspaceID, labels []linkstate.LinkLabel) ([]linkstate.WorkspaceLink, error)
	TitleWorkspaceLinks(ctx context.Context, id ids.WorkspaceID, adds []linkstate.LinkAdd, retitles []linkstate.LinkRetitle) (linkstate.Titled, error)
	RemoveWorkspaceLink(ctx context.Context, id ids.WorkspaceID, url string) ([]linkstate.WorkspaceLink, error)
	ShowWorkspaceLinks(ctx context.Context, id ids.WorkspaceID, urls []string) ([]linkstate.WorkspaceLink, error)
	ClearWorkspaceLinks(ctx context.Context, id ids.WorkspaceID) error
	ServiceRequestWorkspace(ctx context.Context, service string, request string) (ids.WorkspaceID, bool, error)
	ServiceRequestOf(ctx context.Context, service string, ws ids.WorkspaceID) (linkstate.ServiceRequest, bool, error)
	ClaimServiceRequest(ctx context.Context, service string, request string, ws ids.WorkspaceID) (bool, error)
	PutServiceRequest(ctx context.Context, service string, request string, ws ids.WorkspaceID) error
	SetWorkspaceSlackOrigin(ctx context.Context, id ids.WorkspaceID, url string) error
	PutQueuedCreate(ctx context.Context, q mergestate.QueuedCreate) error
	QueuedCreates(ctx context.Context) ([]mergestate.QueuedCreate, error)
	DeleteQueuedCreate(ctx context.Context, key string) error
	SetName(ctx context.Context, id ids.WorkspaceID, name string) error
	Rename(ctx context.Context, id ids.WorkspaceID, name string, to *workspacestate.MoveTarget) error
	OwedMoveOf(ctx context.Context, id ids.WorkspaceID) (workspacestate.OwedMove, bool, error)
	OwedMoves(ctx context.Context) ([]workspacestate.OwedMove, error)
	MarkMoving(ctx context.Context, id ids.WorkspaceID) (bool, error)
	CompleteMove(ctx context.Context, id ids.WorkspaceID) (workspacestate.OwedMove, bool, error)
	SetOneShot(ctx context.Context, id ids.WorkspaceID, oneShot bool) error
	WorkspaceSubscribers(ctx context.Context, followed ids.WorkspaceID) ([]noticestate.WorkspaceSubscription, error)
	StampUserAttention(ctx context.Context, kind viewstate.AttentionKind, target string, at time.Time) error
	OpenFault(ctx context.Context, f faultstate.Fault) (ids.FaultID, error)
	PutAccountDefaultModel(ctx context.Context, configDir string, model string) error
	AccountDefaultModel(ctx context.Context, configDir string) (string, bool, error)
	RolledBackTurns(ctx context.Context, id ids.WorkspaceID) ([]ids.TurnID, error)
	Turn(ctx context.Context, id ids.WorkspaceID, turn ids.TurnID) (promptstate.Turn, error)
	ClaimServing(ctx context.Context, id ids.WorkspaceID, daemon ids.InstanceID) error
	Serving(ctx context.Context, id ids.WorkspaceID) (*ids.InstanceID, error)
}
