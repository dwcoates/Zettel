package footer

import (
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/viewapi"
)

type (
	MergeFacts      = mergeapi.MergeFacts
	MergeFailedArea = mergeapi.MergeFailedArea
	MergeStep       = mergeapi.MergeStep
	TurnSpent       = mergeapi.TurnSpent
)

const (
	FailedConflicts        = mergeapi.FailedConflicts
	FailedHook             = mergeapi.FailedHook
	FailedOther            = mergeapi.FailedOther
	FailedTests            = mergeapi.FailedTests
	StepAwaitingFree       = mergeapi.StepAwaitingFree
	StepAwaitingTurn       = mergeapi.StepAwaitingTurn
	StepCommitting         = mergeapi.StepCommitting
	StepConflictResolution = mergeapi.StepConflictResolution
	StepDeploying          = mergeapi.StepDeploying
	StepDeployingFix       = mergeapi.StepDeployingFix
	StepEnqueued           = mergeapi.StepEnqueued
	StepFinishing          = mergeapi.StepFinishing
	StepFixing             = mergeapi.StepFixing
	StepGithubMergeQueue   = mergeapi.StepGithubMergeQueue
	StepPostDeploy         = mergeapi.StepPostDeploy
	StepPreDeploy          = mergeapi.StepPreDeploy
	StepRebasing           = mergeapi.StepRebasing
	StepTesting            = mergeapi.StepTesting
	StepTestingFix         = mergeapi.StepTestingFix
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
