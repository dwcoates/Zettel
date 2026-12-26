// Package watcherstore re-exports what the daemon's tests take from the service's
// watcherstore package. Only tests import it.
package watcherstore

import src "zettel/services/watcher/internal/watcherstore"

type (
	Life                    = src.Life
	PullRequestAdvance      = src.PullRequestAdvance
	PullRequestEnd          = src.PullRequestEnd
	PullRequestSubscription = src.PullRequestSubscription
	SlackThreadKey          = src.SlackThreadKey
	SlackThreadSubscription = src.SlackThreadSubscription
	Store                   = src.Store
)

const (
	PullRequestOriginRequested = src.PullRequestOriginRequested
	PullRequestStateMerged     = src.PullRequestStateMerged
	PullRequestStateOpen       = src.PullRequestStateOpen
	SlackThreadModeListen      = src.SlackThreadModeListen
	SlackThreadOriginRequested = src.SlackThreadOriginRequested
	SlackThreadSourceEchoPipe  = src.SlackThreadSourceEchoPipe
)

var (
	AllPullRequestEvents = src.AllPullRequestEvents
	Open                 = src.Open
)
