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
