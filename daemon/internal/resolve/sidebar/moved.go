package sidebar

import (
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/sidebarapi"
)

type (
	BatchStep        = mergeapi.BatchStep
	DeployCheckHold  = mergeapi.DeployCheckHold
	Fold             = sidebarapi.Fold
	FoldedBy         = sidebarapi.FoldedBy
	GithubQueueEntry = mergeapi.GithubQueueEntry
	LandedMerge      = mergeapi.LandedMerge
	MediationStage   = mergeapi.MediationStage
	MergeQueue       = mergeapi.MergeQueue
	OffQueueEntry    = mergeapi.OffQueueEntry
	QueueDeployCheck = mergeapi.QueueDeployCheck
	QueueEntry       = mergeapi.QueueEntry
	QueueRepair      = mergeapi.QueueRepair
)

const (
	BatchFixingTests              = mergeapi.BatchFixingTests
	BatchLanded                   = mergeapi.BatchLanded
	BatchNone                     = mergeapi.BatchNone
	BatchRebasing                 = mergeapi.BatchRebasing
	BatchResolvingConflicts       = mergeapi.BatchResolvingConflicts
	BatchRunning                  = mergeapi.BatchRunning
	BatchWaiting                  = mergeapi.BatchWaiting
	FoldedByParent                = sidebarapi.FoldedByParent
	FoldedByRepository            = sidebarapi.FoldedByRepository
	FoldedBySubsection            = sidebarapi.FoldedBySubsection
	MediationChecking             = mergeapi.MediationChecking
	MediationEscalated            = mergeapi.MediationEscalated
	MediationFixing               = mergeapi.MediationFixing
	MediationTesting              = mergeapi.MediationTesting
	MediationWaiting              = mergeapi.MediationWaiting
	QueueRepairFixingTests        = mergeapi.QueueRepairFixingTests
	QueueRepairNone               = mergeapi.QueueRepairNone
	QueueRepairResolvingConflicts = mergeapi.QueueRepairResolvingConflicts
	QueueRepairWaiting            = mergeapi.QueueRepairWaiting
)

type (
	ArrangedEntry          = sidebarapi.ArrangedEntry
	ArrangedRepository     = sidebarapi.ArrangedRepository
	ArrangedSubsection     = sidebarapi.ArrangedSubsection
	ArrangedWorkspace      = sidebarapi.ArrangedWorkspace
	MergedOrder            = sidebarapi.MergedOrder
	MergedPage             = sidebarapi.MergedPage
	MergedPageQuery        = sidebarapi.MergedPageQuery
	RecencyReach           = sidebarapi.RecencyReach
	UnknownRepositoryError = sidebarapi.UnknownRepositoryError
)

const (
	MergedByCreation = sidebarapi.MergedByCreation
	MergedByMerge    = sidebarapi.MergedByMerge
)

var (
	ErrMergedNotReady = sidebarapi.ErrMergedNotReady
	ErrNoEmacsStream  = sidebarapi.ErrNoEmacsStream
)

type (
	Landing      = sidebarapi.Landing
	Mark         = sidebarapi.Mark
	Registry     = sidebarapi.Registry
	ResultReadBy = sidebarapi.ResultReadBy
	SelectStamp  = sidebarapi.SelectStamp
	Tab          = sidebarapi.Tab
	VendorStart  = sidebarapi.VendorStart
)

const (
	LandedByAncestor    = sidebarapi.LandedByAncestor
	LandedByMain        = sidebarapi.LandedByMain
	LandedByNeighbour   = sidebarapi.LandedByNeighbour
	LandedByRecency     = sidebarapi.LandedByRecency
	LandedByRepository  = sidebarapi.LandedByRepository
	LandedBySubsection  = sidebarapi.LandedBySubsection
	ReadByInteraction   = sidebarapi.ReadByInteraction
	VendorStartNone     = sidebarapi.VendorStartNone
	VendorStartRetrying = sidebarapi.VendorStartRetrying
	VendorStartStopped  = sidebarapi.VendorStartStopped
)

var (
	LandingTarget    = sidebarapi.LandingTarget
	ResultReadersAll = sidebarapi.ResultReadersAll
)
