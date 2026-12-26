package merge

import (
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/mergelogs"
)

type (
	AbandonCause              = mergeapi.AbandonCause
	BatchRefusal              = mergeapi.BatchRefusal
	BatchStage                = mergeapi.BatchStage
	BatchStatus               = mergeapi.BatchStatus
	BatchingStatus            = mergeapi.BatchingStatus
	BriefLoader               = mergefacts.BriefLoader
	CheckStage                = mergeapi.CheckStage
	ContextOptimizationChange = mergeapi.ContextOptimizationChange
	Decision                  = mergeapi.Decision
	DeployCheckDecision       = mergeapi.DeployCheckDecision
	DeployJudgment            = mergeapi.DeployJudgment
	DeployProblem             = mergeapi.DeployProblem
	DeployRelease             = mergeapi.DeployRelease
	DeployReleaseKind         = mergeapi.DeployReleaseKind
	DirectLanding             = mergeapi.DirectLanding
	LandingsWindow            = mergeapi.LandingsWindow
	MergeMode                 = mergeapi.MergeMode
	MovePlace                 = mergeapi.MovePlace
	OffQueueMember            = mergeapi.OffQueueMember
	OwedDeployCheck           = mergeapi.OwedDeployCheck
	Pauser                    = mergeapi.Pauser
	ProductionChildRequest    = mergeapi.ProductionChildRequest
	ProductionDecisionRequest = mergeapi.ProductionDecisionRequest
	ProductionFinding         = mergeapi.ProductionFinding
	ProductionPaused          = mergeapi.ProductionPaused
	QueueMember               = mergeapi.QueueMember
	QueueOfferAnswer          = mergeapi.QueueOfferAnswer
	QueueRepair               = mergeapi.RepairSlot
	QueueSnapshot             = mergeapi.QueueSnapshot
	QueueStatus               = mergeapi.QueueStatus
	RefusalError              = mergeapi.RefusalError
	RefusedBatchMerge         = mergeapi.RefusedBatchMerge
	RepositoryScope           = mergeapi.RepositoryScope
	Request                   = mergeapi.Request
	Requester                 = mergeapi.Requester
	Requeue                   = mergeapi.Requeue
	Requeued                  = mergeapi.Requeued
	SummaryActive             = mergeapi.SummaryActive
	SummaryEntry              = mergeapi.SummaryEntry
	SummaryFacts              = mergeapi.SummaryFacts
	WaitElsewhere             = mergeapi.WaitElsewhere
	WaitingBatch              = mergeapi.WaitingBatch
)

const (
	ArmAlreadyLanded              = mergeapi.ArmAlreadyLanded
	ArmAlreadyMerging             = mergeapi.ArmAlreadyMerging
	ArmAlreadyPaused              = mergeapi.ArmAlreadyPaused
	ArmAlreadyQueued              = mergeapi.ArmAlreadyQueued
	ArmAmbiguousName              = mergeapi.ArmAmbiguousName
	ArmBatchRefused               = mergeapi.ArmBatchRefused
	ArmBranchGone                 = mergeapi.ArmBranchGone
	ArmChildRefused               = mergeapi.ArmChildRefused
	ArmColdGated                  = mergeapi.ArmColdGated
	ArmDeployConfigInvalid        = mergeapi.ArmDeployConfigInvalid
	ArmDeploysAlreadyHeld         = mergeapi.ArmDeploysAlreadyHeld
	ArmDeploysNotHeld             = mergeapi.ArmDeploysNotHeld
	ArmIndexOutOfRange            = mergeapi.ArmIndexOutOfRange
	ArmMergeOffQueue              = mergeapi.ArmMergeOffQueue
	ArmMoveBlocked                = mergeapi.ArmMoveBlocked
	ArmNoBranchCheckedOut         = mergeapi.ArmNoBranchCheckedOut
	ArmNoDeployConfig             = mergeapi.ArmNoDeployConfig
	ArmNoEscalationHeld           = mergeapi.ArmNoEscalationHeld
	ArmNoLayoutFacts              = mergeapi.ArmNoLayoutFacts
	ArmNoOfferStanding            = mergeapi.ArmNoOfferStanding
	ArmNoProductionCheckOwed      = mergeapi.ArmNoProductionCheckOwed
	ArmNoRepairTurn               = mergeapi.ArmNoRepairTurn
	ArmNoSuchQueuedMerge          = mergeapi.ArmNoSuchQueuedMerge
	ArmNotFoldable                = mergeapi.ArmNotFoldable
	ArmNotMergeQueueLead          = mergeapi.ArmNotMergeQueueLead
	ArmNotMergeTab                = mergeapi.ArmNotMergeTab
	ArmNotPaused                  = mergeapi.ArmNotPaused
	ArmNotRepositoryLead          = mergeapi.ArmNotRepositoryLead
	ArmNotSubscribed              = mergeapi.ArmNotSubscribed
	ArmPlacementBehindNotInLine   = mergeapi.ArmPlacementBehindNotInLine
	ArmProblemsRecurring          = mergeapi.ArmProblemsRecurring
	ArmProblemsUnowned            = mergeapi.ArmProblemsUnowned
	ArmProductionChecksOff        = mergeapi.ArmProductionChecksOff
	ArmProductionPaused           = mergeapi.ArmProductionPaused
	ArmRemediationBoundReached    = mergeapi.ArmRemediationBoundReached
	ArmRequesterMayNotLand        = mergeapi.ArmRequesterMayNotLand
	ArmSiteOwned                  = mergeapi.ArmSiteOwned
	ArmStillQueued                = mergeapi.ArmStillQueued
	ArmSubscriberClosed           = mergeapi.ArmSubscriberClosed
	ArmUnknownDeploy              = mergeapi.ArmUnknownDeploy
	ArmUnknownMerge               = mergeapi.ArmUnknownMerge
	ArmUnknownMergeTestLog        = mergeapi.ArmUnknownMergeTestLog
	ArmUnknownRaceFinding         = mergeapi.ArmUnknownRaceFinding
	ArmUnknownRepository          = mergeapi.ArmUnknownRepository
	ArmVersionIncrementRequired   = mergeapi.ArmVersionIncrementRequired
	ArmVersionIncrementUnexpected = mergeapi.ArmVersionIncrementUnexpected
	ArmWorkspaceClosed            = mergeapi.ArmWorkspaceClosed
	BatchFixingTests              = mergeapi.BatchStageFixingTests
	BatchLanded                   = mergeapi.BatchStageLanded
	BatchRebasing                 = mergeapi.BatchStageRebasing
	BatchRefusalField             = mergeapi.BatchRefusalField
	BatchResolvingConflicts       = mergeapi.BatchStageResolvingConflicts
	BatchTesting                  = mergeapi.BatchStageTesting
	BatchWaiting                  = mergeapi.BatchStageWaiting
	CauseAgentGaveUp              = mergeapi.CauseAgentGaveUp
	CauseAheadDidNotLand          = mergeapi.CauseAheadDidNotLand
	CauseBackloggedAtColdGate     = mergeapi.CauseBackloggedAtColdGate
	CauseBatchDropped             = mergeapi.CauseBatchDropped
	CauseBatchEnded               = mergeapi.CauseBatchEnded
	CauseBatchMoved               = mergeapi.CauseBatchMoved
	CauseColdGate                 = mergeapi.CauseColdGate
	CauseColdGateAnswerFailed     = mergeapi.CauseColdGateAnswerFailed
	CauseDaemonShutdown           = mergeapi.CauseDaemonShutdown
	CauseDisabled                 = mergeapi.CauseDisabled
	CauseForcedFinish             = mergeapi.CauseForcedFinish
	CauseInBatch                  = mergeapi.CauseInBatch
	CausePromptStepAside          = mergeapi.CausePromptStepAside
	CauseUserDequeue              = mergeapi.CauseUserDequeue
	CauseUserDrop                 = mergeapi.CauseUserDrop
	CauseWorkspaceClosed          = mergeapi.CauseWorkspaceClosed
	CheckAssessing                = mergeapi.CheckAssessing
	CheckEscalated                = mergeapi.CheckEscalated
	CheckFixing                   = mergeapi.CheckFixing
	CheckRollingOut               = mergeapi.CheckRollingOut
	DeployCheckApprove            = mergeapi.DeployCheckApprove
	DeployCheckDispatch           = mergeapi.DeployCheckDispatch
	DeployCheckEscalate           = mergeapi.DeployCheckEscalate
	HeadNice                      = mergeapi.HeadNice
	LeadNice                      = mergeapi.LeadNice
	MergeModeInPlace              = mergeapi.MergeModeInPlace
	MergeModeOneShot              = mergeapi.MergeModeOneShot
	QueueOfferCancel              = mergeapi.QueueOfferCancel
	QueueOfferEvict               = mergeapi.QueueOfferEvict
	QueueOfferPrioritize          = mergeapi.QueueOfferPrioritize
	ReleaseNoDeployHook           = mergeapi.ReleaseNoDeployHook
	ReleaseNothingSkipped         = mergeapi.ReleaseNothingSkipped
	ReleasePromptNotRun           = mergeapi.ReleasePromptNotRun
	ReleaseScriptFailed           = mergeapi.ReleaseScriptFailed
	ReleaseScriptRan              = mergeapi.ReleaseScriptRan
	RepairAwaitingFixingTests     = mergeapi.RepairAwaitingFixingTests
	RepairFixingTests             = mergeapi.RepairFixingTests
	RepairNice                    = mergeapi.RepairNice
	RepairNone                    = mergeapi.RepairNone
	RepairResolvingConflicts      = mergeapi.RepairResolvingConflicts
	RequestedByAgent              = mergeapi.RequestedByAgent
	RequestedByUser               = mergeapi.RequestedByUser
	TestRunMarkerEnv              = mergeapi.TestRunMarkerEnv
	TestRunnerDoesNotCompile      = mergeapi.TestRunnerDoesNotCompile
	TestUngovernedEnv             = mergeapi.TestUngovernedEnv
	UngovernedNice                = mergeapi.UngovernedNice
	causeEnqueueFailed            = mergeapi.CauseEnqueueFailed
	causeFailed                   = mergeapi.CauseFailed
	causeFinishFailed             = mergeapi.CauseFinishFailed
	causeRestartFailed            = mergeapi.CauseRestartFailed
	testNicenessEnv               = mergeapi.TestNicenessEnv
)

var (
	ErrTestServiceRestart = mergeapi.ErrTestServiceRestart
	LeadTestArgv          = mergeapi.LeadTestArgv
	OffQueueCause         = mergeapi.OffQueueCause
	Refused               = mergeapi.Refused
	RepairTestArgv        = mergeapi.RepairTestArgv
	TestCommandFor        = mergeapi.TestCommandFor
	UngovernedTestArgv    = mergeapi.UngovernedTestArgv
	abandonSummaries      = mergeapi.AbandonSummaries
	offQueueCauses        = mergeapi.OffQueueCauses
	runningSummaries      = mergeapi.RunningSummaries
)

type (
	Ending             = mergeapi.Ending
	EndingKind         = mergeapi.EndingKind
	GithubDeployment   = mergeapi.GithubDeployment
	HookScriptRunner   = mergelogs.HookScriptRunner
	KeptRun            = mergelogs.KeptRun
	LandingDeploy      = mergeapi.LandingDeploy
	ProductionStanding = mergeapi.ProductionStanding
	QueueChange        = mergeapi.QueueChange
	QueueChangeKind    = mergeapi.QueueChangeKind
)

const (
	EndingAbandoned      = mergeapi.EndingAbandoned
	EndingFailed         = mergeapi.EndingFailed
	EndingLanded         = mergeapi.EndingLanded
	LandingDeployOwed    = mergeapi.LandingDeployOwed
	LandingHoldUnread    = mergeapi.LandingHoldUnread
	LandingNotDeployed   = mergeapi.LandingNotDeployed
	LandingRolloutsHeld  = mergeapi.LandingRolloutsHeld
	QueueChangeDequeued  = mergeapi.QueueChangeDequeued
	QueueChangeEnqueued  = mergeapi.QueueChangeEnqueued
	QueueChangeFailed    = mergeapi.QueueChangeFailed
	QueueChangeLanded    = mergeapi.QueueChangeLanded
	QueueChangePaused    = mergeapi.QueueChangePaused
	QueueChangeReordered = mergeapi.QueueChangeReordered
	QueueChangeRequeued  = mergeapi.QueueChangeRequeued
	QueueChangeResumed   = mergeapi.QueueChangeResumed
	QueueChangeStarted   = mergeapi.QueueChangeStarted
	QueueChangeStepped   = mergeapi.QueueChangeStepped
	keptScriptGrace      = mergelogs.KeptScriptGrace
)

var (
	IsLog            = mergelogs.IsLog
	LifecycleLogPath = mergelogs.LifecycleLogPath
	LogsDir          = mergelogs.LogsDir
	RunKeptScript    = mergelogs.RunKeptScript
	createLog        = mergelogs.CreateLog
	openLogAt        = mergelogs.OpenLogAt
	writeLog         = mergelogs.WriteLog
	writeLogAt       = mergelogs.WriteLogAt
)
