// Package mergestepword is THE ONE TABLE of the words a merge step is drawn
// in. The merge bubble's tab labels (internal/merge) read it, so a step is
// drawn in one word (owner ruling, 2026-11-27; a child's footer row no longer
// draws a status word, owner request, 2026-12-02).
package mergestepword

import (
	"zettel/daemon/internal/mergeapi"
)

// words is every merge step's drawn word. A merge that has not started,
// whether it waits in line, for its workspace to fall free, for the deploys
// ahead or in its GitHub merge queue, is waiting its turn.
var words = map[mergeapi.MergeStep]string{
	mergeapi.StepAwaitingFree:       "waiting",
	mergeapi.StepFinishing:          "finishing",
	mergeapi.StepEnqueued:           "waiting",
	mergeapi.StepPreDeploy:          "pre-deploy",
	mergeapi.StepRebasing:           "rebasing",
	mergeapi.StepConflictResolution: "resolving conflicts",
	mergeapi.StepTesting:            "testing",
	mergeapi.StepFixing:             "fixing tests",
	mergeapi.StepCommitting:         "committing",
	mergeapi.StepDeploying:          "deploying",
	mergeapi.StepPostDeploy:         "post-deploy",
	mergeapi.StepAwaitingTurn:       "waiting",
	mergeapi.StepGithubMergeQueue:   "waiting",
	mergeapi.StepTestingFix:         "testing",
	mergeapi.StepDeployingFix:       "deploying",
}

// Of is STEP's drawn word. Every step a merge stands on is in the table, so
// a step outside it is a bug, and panics.
func Of(step mergeapi.MergeStep) string {
	word, ok := words[step]
	if !ok {
		panic("mergestepword: no word for merge step " + string(step))
	}
	return word
}

// queueWords is the label each step a merge at active work stands on is
// drawn in on its row in the merge queue's space (frontend.v1.RosterRowQueueWord):
// one word (owner ruling A9), but for the two repairs, which say what they
// repair (owner ruling, 2026-12-25), and how far along the merge's steps it
// stands: the queue draws the member furthest along highest (ruling A15).
// A merge in a GitHub merge queue never stands in Zettel's queue, so its
// step has no queue word.
var queueWords = map[mergeapi.MergeStep]QueueWord{
	mergeapi.StepAwaitingFree:       {Text: "finishing", Progress: 1},
	mergeapi.StepFinishing:          {Text: "finishing", Progress: 1},
	mergeapi.StepEnqueued:           {Text: "rebasing", Progress: 2},
	mergeapi.StepRebasing:           {Text: "rebasing", Progress: 2},
	mergeapi.StepConflictResolution: {Text: "resolving conflicts", Progress: 2},
	mergeapi.StepPreDeploy:          {Text: "building", Progress: 3},
	mergeapi.StepTesting:            {Text: "testing", Progress: 4},
	mergeapi.StepTestingFix:         {Text: "testing", Progress: 4},
	mergeapi.StepFixing:             {Text: "fixing tests", Progress: 4},
	mergeapi.StepCommitting:         {Text: "committing", Progress: 5},
	mergeapi.StepAwaitingTurn:       {Text: "deploying", Progress: 6},
	mergeapi.StepDeploying:          {Text: "deploying", Progress: 6},
	mergeapi.StepDeployingFix:       {Text: "deploying", Progress: 6},
	mergeapi.StepPostDeploy:         {Text: "deploying", Progress: 6},
}

// QueueWord is a merge queue member's word and how far along its steps it
// stands.
type QueueWord struct {
	// Text is the label, lower case.
	Text string
	// Progress orders the members at active work: higher is further along.
	Progress int
}

// QueueWordFor is STEP's word in the merge queue's space, and whether it has
// one: false for a step a merge in Zettel's queue never stands on, for a
// reader that holds the step of a merge which may stand in a GitHub merge
// queue instead.
func QueueWordFor(step mergeapi.MergeStep) (QueueWord, bool) {
	word, ok := queueWords[step]
	return word, ok
}

// QueueWordOf is STEP's word in the merge queue's space. A step a merge in
// Zettel's queue never stands on is a bug, and panics.
func QueueWordOf(step mergeapi.MergeStep) QueueWord {
	word, ok := QueueWordFor(step)
	if !ok {
		panic("mergestepword: no queue word for merge step " + string(step))
	}
	return word
}
