package mergefacts

import (
	"fmt"
	"time"
	"zettel/daemon/internal/mergerecord"

	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/ids"
)

// MergeFacts is what the merge orchestrator tells the footer and the sidebar
// about a workspace's merge. The footer and the roster read the SAME value, so
// the two can never disagree about a merge; the roster reads State alone.
//
// A MERGE RUNS IN THE WORKSPACE THAT ASKED FOR IT, so these are the requesting
// workspace's facts, and nothing about a merge is told before the turn that
// asked for it has ended: the first State a workspace is ever given is
// "queued" (or later).
type MergeFacts struct {
	// State names the merge's standing: "none", "queued", "merging",
	// "failed", "merged".
	State string
	// QueuedAt is when the merge joined its repository's queue: the queue
	// entry's durable EnqueuedAt, so a restart does not move it. Set for
	// "queued" and "merging" alike, and zero otherwise. The roster's
	// when-column counts a sync merge from it (MergeStartedAt).
	QueuedAt time.Time
	// Step is the merging substatus: the step the merge is on. Set for
	// "queued" (always StepEnqueued) and "merging"; empty otherwise.
	Step MergeStep
	// Held says the step stands still: the merge is suspended at it, or its
	// queue holds every merge in it (frontend.v1.FooterStatusMerging.held).
	// It is the merge's one view's hold, which the bubble and the roster draw
	// too (merge.viewOf), and is never set by a step.
	Held bool
	// QueuePlace and QueueWaiting are "enqueued k/n": this merge's 1-based
	// place among the merges WAITING in its repository's queue (the one being
	// worked on is not counted) and how many are waiting, this one included.
	QueuePlace   int
	QueueWaiting int
	// GithubPlace and GithubTotal are "GitHub queue k/n": the owned pull
	// request's 1-based place in its GitHub merge queue and the queue's
	// length. Set for StepGithubMergeQueue alone.
	GithubPlace int
	GithubTotal int
	// Ahead is "awaiting turn": how many deploys queued ahead of this one
	// still have their one-at-a-time stages to run. Set for StepAwaitingTurn
	// alone.
	Ahead int
	// Replayed and Total are "rebasing k/n": commits replayed onto the
	// target's tip, and commits to replay in all.
	Replayed int
	Total    int
	// Attempt and MaxAttempts are "fixing attempt x/y". MaxAttempts is the
	// merge's ONE fix bound, the same one that decides failure.
	Attempt     int
	MaxAttempts int
	// FailedArea is WHERE a failed merge failed, the merge_failed substatus;
	// empty for any other state.
	FailedArea MergeFailedArea
	// Line is the step's own activity line, nil when none stands. The
	// orchestrator composes it; its arm is the step it narrates.
	Line *frontendv1.FooterStatusActivityMergeStep
	// Record is the merge's one record as projected when these facts were
	// handed to the surfaces (internal/mergerecord), nil when the workspace
	// has none. Every status a surface draws is read from it.
	Record *frontendv1.MergeRecord
	// DeployPending marks a landing whose deploy has not ended: the record
	// stays on deploying until it does.
	DeployPending bool
	// LineAt is when Line began standing.
	LineAt time.Time
	// Detail is the evidence a failed or landed merge carries.
	Detail string
	// AwaitOther is the workspace a StepAwaitingFree merge waits on when it is
	// NOT the requester (the one whose worktree it rebases in), empty when it
	// waits on the requester itself; AwaitOtherName is its name, as drawn.
	// What either one runs is read from the footer's own state of it, so the
	// counts are always the watcher's live-work set and turn now.
	AwaitOther     ids.WorkspaceID
	AwaitOtherName string
}

// MergeStep is a merge's step, the merging substatus, spelled as the
// FooterStatusMerging.substatus arm that draws it.
type MergeStep string

// The merge steps, in the order a merge goes through them.
const (
	// StepAwaitingFree is a merge that holds the workspace and waits for it
	// to fall free before it starts (owner ruling, 2026-10-08): its bubble is
	// not placed until it starts, so nothing lands in the feed after it.
	StepAwaitingFree MergeStep = "awaiting_free"
	// StepFinishing is a deploy running its workspace's finish hooks
	// (repoconfig.v1.LifecycleConfig.finish): after the turn that asked for
	// it ended, before it is put in line.
	StepFinishing          MergeStep = "finishing"
	StepEnqueued           MergeStep = "enqueued"
	StepPreDeploy          MergeStep = "pre_deploy"
	StepRebasing           MergeStep = "rebasing"
	StepConflictResolution MergeStep = "conflict_resolution"
	StepTesting            MergeStep = "testing"
	StepFixing             MergeStep = "fixing"
	StepCommitting         MergeStep = "committing"
	StepDeploying          MergeStep = "deploying"
	StepPostDeploy         MergeStep = "post_deploy"
	// StepAwaitingTurn is a deploy that finished its concurrent stages
	// (repoconfig.v1.LifecycleConfig.concurrent) and waits for the deploys queued
	// ahead of it to finish their one-at-a-time stages.
	StepAwaitingTurn MergeStep = "awaiting_turn"
	// StepGithubMergeQueue is no merge the orchestrator runs: the workspace's
	// owned pull request stands in its GitHub merge queue, and GitHub lands it
	// (GithubDeployment). GithubPlace and GithubTotal carry its place.
	StepGithubMergeQueue MergeStep = "github_merge_queue"
	// StepTestingFix and StepDeployingFix are no queue's merge: the
	// repository's merge queue lead finished its fix, which runs its gate and
	// lands directly, then deploys, while the lead stands by with its
	// session ended (merge.remediationfinish.go).
	StepTestingFix   MergeStep = "testing_fix"
	StepDeployingFix MergeStep = "deploying_fix"
)

// Words is the step's word, the merge record's own (mergerecord.WordOf), for
// a reader that holds a step and no record. A merge that stands on no step yet
// (the zero step, a run before its first) has no word.
func (s MergeStep) Words() string {
	if s == "" {
		return ""
	}
	return mergerecord.WordOf(s.RecordStep())
}

// RecordStep is the merge record's step for the merging step S.
func (s MergeStep) RecordStep() mergerecord.Step {
	switch s {
	case StepAwaitingFree, StepEnqueued:
		return mergerecord.StepWaiting
	case StepFinishing:
		return mergerecord.StepFinishing
	case StepPreDeploy:
		return mergerecord.StepPreDeploy
	case StepRebasing:
		return mergerecord.StepRebasing
	case StepConflictResolution:
		return mergerecord.StepResolvingConflicts
	case StepTesting, StepTestingFix:
		return mergerecord.StepTestRun
	case StepFixing:
		return mergerecord.StepFixing
	case StepCommitting:
		return mergerecord.StepCommitting
	case StepAwaitingTurn, StepDeploying, StepDeployingFix:
		return mergerecord.StepDeploying
	case StepPostDeploy:
		return mergerecord.StepPostDeploy
	case StepGithubMergeQueue:
		return mergerecord.StepGithubQueue
	}
	panic(fmt.Sprintf("mergefacts: the merging step %q has no record step", s))
}

// MergeFailedArea is where a failed merge failed, spelled as the
// FooterStatusMergeFailed.substatus arm that draws it.
type MergeFailedArea string

// The failure areas.
const (
	// FailedConflicts is a conflict resolution that gave up; the rebase is
	// left in progress where it stopped.
	FailedConflicts MergeFailedArea = "conflicts"
	// FailedTests is the last fixing attempt leaving suites failing.
	FailedTests MergeFailedArea = "tests"
	// FailedOther is any other step failing.
	FailedOther MergeFailedArea = "other"
	// FailedHook is a hook of any stage failing; the workspace is prompted to
	// investigate it.
	FailedHook MergeFailedArea = "hook"
)

// BriefLoader loads one brief by name and splices its values, at use time. It
// composes rather than returning the parsed brief because a brief is never
// worth having half-composed: the two steps fail for the same reason and the
// caller reacts the same way to either.
type BriefLoader func(name string, values map[string]string) (string, error)
