package mergeapi

import (
	"zettel/daemon/internal/mergefacts"
)

type (
	BriefLoader     = mergefacts.BriefLoader
	MergeFacts      = mergefacts.MergeFacts
	MergeFailedArea = mergefacts.MergeFailedArea
	MergeStep       = mergefacts.MergeStep
	Originator      = mergefacts.Originator
)

const (
	FailedConflicts           = mergefacts.FailedConflicts
	FailedHook                = mergefacts.FailedHook
	FailedOther               = mergefacts.FailedOther
	FailedTests               = mergefacts.FailedTests
	OriginatorEmojiAck        = mergefacts.OriginatorEmojiAck
	OriginatorUserOrWorkspace = mergefacts.OriginatorUserOrWorkspace
	StepAwaitingFree          = mergefacts.StepAwaitingFree
	StepAwaitingTurn          = mergefacts.StepAwaitingTurn
	StepCommitting            = mergefacts.StepCommitting
	StepConflictResolution    = mergefacts.StepConflictResolution
	StepDeploying             = mergefacts.StepDeploying
	StepDeployingFix          = mergefacts.StepDeployingFix
	StepEnqueued              = mergefacts.StepEnqueued
	StepFinishing             = mergefacts.StepFinishing
	StepFixing                = mergefacts.StepFixing
	StepGithubMergeQueue      = mergefacts.StepGithubMergeQueue
	StepPostDeploy            = mergefacts.StepPostDeploy
	StepPreDeploy             = mergefacts.StepPreDeploy
	StepRebasing              = mergefacts.StepRebasing
	StepTesting               = mergefacts.StepTesting
	StepTestingFix            = mergefacts.StepTestingFix
)
