package footer

import (
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	"zettel/daemon/internal/viewapi"
)

type (
	MergeFacts      = mergefacts.MergeFacts
	MergeFailedArea = mergefacts.MergeFailedArea
	MergeStep       = mergefacts.MergeStep
	TurnSpent       = mergeapi.TurnSpent
)

const (
	FailedConflicts        = mergefacts.FailedConflicts
	FailedHook             = mergefacts.FailedHook
	FailedOther            = mergefacts.FailedOther
	FailedTests            = mergefacts.FailedTests
	StepAwaitingFree       = mergefacts.StepAwaitingFree
	StepAwaitingTurn       = mergefacts.StepAwaitingTurn
	StepCommitting         = mergefacts.StepCommitting
	StepConflictResolution = mergefacts.StepConflictResolution
	StepDeploying          = mergefacts.StepDeploying
	StepDeployingFix       = mergefacts.StepDeployingFix
	StepEnqueued           = mergefacts.StepEnqueued
	StepFinishing          = mergefacts.StepFinishing
	StepFixing             = mergefacts.StepFixing
	StepGithubMergeQueue   = mergefacts.StepGithubMergeQueue
	StepPostDeploy         = mergefacts.StepPostDeploy
	StepPreDeploy          = mergefacts.StepPreDeploy
	StepRebasing           = mergefacts.StepRebasing
	StepTesting            = mergefacts.StepTesting
	StepTestingFix         = mergefacts.StepTestingFix
)

type (
	Fault         = viewapi.Fault
	FinishBlocked = viewapi.FinishBlocked
)

type (
	ColdGate        = viewapi.FooterColdGate
	ColdGateAnswer  = viewapi.ColdGateAnswer
	OpenChild       = viewapi.OpenChild
	SessionAct      = viewapi.SessionAct
	StartFailed     = viewapi.StartFailed
	Submission      = viewapi.FooterSubmission
	SubmissionStage = viewapi.SubmissionStage
	TurnStarted     = viewapi.TurnStarted
)

const (
	ActClear           = viewapi.ActClear
	ActCompact         = viewapi.ActCompact
	ActPrompt          = viewapi.ActPrompt
	ChoiceClear        = viewapi.ChoiceClear
	ChoiceCompact      = viewapi.ChoiceCompact
	ChoicePay          = viewapi.ChoicePay
	StageAfterToolCall = viewapi.StageAfterToolCall
	StageClassifying   = viewapi.StageClassifying
	StageCoalesced     = viewapi.StageCoalesced
	StageHeld          = viewapi.StageHeld
	StageInterjecting  = viewapi.StageInterjecting
)

var (
	CompactionRequestLine = viewapi.CompactionRequestLine
	StatusWords           = viewapi.StatusWords
	statusName            = viewapi.FooterStatusName
	statusStep            = viewapi.FooterStatusStep
	substatusName         = viewapi.FooterSubstatusName
)
