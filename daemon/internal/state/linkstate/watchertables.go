package linkstate

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/slacklink"
	"zettel/daemon/internal/watchkeys"
)

// THE WATCHER'S FORMER TABLES (watcherservice.go). Every table below lives in
// the Watcher service's own file now; this layout keeps the ones of the same
// names add-only, as the history a fresh file and every migration still
// create, and no build writes them. The Watcher's first boot imported their
// rows (watcherstore/import.go). What remains here besides is what the daemon
// itself still names: the keys (watchkeys) and a Slack link's subscription,
// read through the attach.

// PullRequestKey names one pull request on github.com (watchkeys).
type PullRequestKey = watchkeys.PullRequestKey

// ParsePullRequestKey reads a key spelled `owner/repo#number` (watchkeys).
func ParsePullRequestKey(text string) (PullRequestKey, error) {
	return watchkeys.ParsePullRequestKey(text)
}

// PullRequestEnd is how a followed pull request ended (watchkeys).
type PullRequestEnd = watchkeys.PullRequestEnd

// PullRequestState is how a pull request stands on GitHub (watchkeys).
type PullRequestState = watchkeys.PullRequestState

// The states. The zero value is a state never read.
const (
	PullRequestStateDraft  = watchkeys.PullRequestStateDraft
	PullRequestStateOpen   = watchkeys.PullRequestStateOpen
	PullRequestStateMerged = watchkeys.PullRequestStateMerged
	PullRequestStateClosed = watchkeys.PullRequestStateClosed
)

// GithubMergeQueueKey names one repository branch's merge queue on
// github.com (watchkeys).
type GithubMergeQueueKey = watchkeys.GithubMergeQueueKey

// GithubWorkflowRunKey names one GitHub Actions workflow run (watchkeys).
type GithubWorkflowRunKey = watchkeys.GithubWorkflowRunKey

// SlackThreadKey names one Slack thread: its channel and root timestamp
// (watchkeys).
type SlackThreadKey = watchkeys.SlackThreadKey

// SlackThreadMode is what a workspace subscribed to a Slack thread may do in
// it (watchkeys): what a create subscribes its workspace in.
type SlackThreadMode = watchkeys.SlackThreadMode

// The modes.
const (
	SlackThreadModeListen   = watchkeys.SlackThreadModeListen
	SlackThreadModeRespond  = watchkeys.SlackThreadModeRespond
	SlackThreadModeInteract = watchkeys.SlackThreadModeInteract
)

// SlackThreadSubscription is one workspace's subscription to one Slack
// thread, as the daemon reads it through the attach: which thread, and the
// link it was taken through.
type SlackThreadSubscription struct {
	Subscriber ids.WorkspaceID
	Thread     SlackThreadKey
	URL        string
}

// FindSlackThreadSubscription answers the subscription of SUBS that follows
// the thread THREAD names (watchkeys.SlackThreadNamed, the one rule the
// Watcher's verbs find a subscription by too).
func FindSlackThreadSubscription(subs []SlackThreadSubscription, thread slacklink.Thread) (SlackThreadSubscription, bool) {
	for _, sub := range subs {
		if watchkeys.SlackThreadNamed(sub.Thread, sub.URL, thread) {
			return sub, true
		}
	}
	return SlackThreadSubscription{}, false
}
