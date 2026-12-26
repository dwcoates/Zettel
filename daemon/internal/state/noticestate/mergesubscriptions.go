package noticestate

import (
	"errors"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// EveryRepository is the scope of a subscription to every repository's merge
// queue: MergeQueueSubscription.Repo when the subscription names none.
const EveryRepository mergestate.RepoKey = ""

// MergeQueueSubscription is one workspace's subscription to one scope's merge
// queue changes.
type MergeQueueSubscription struct {
	// Subscriber is the workspace whose agent is told.
	Subscriber ids.WorkspaceID
	// Repo is the queue subscribed to, by its queue key; EveryRepository
	// subscribes to every repository's queue.
	Repo mergestate.RepoKey
	// SubscribedAt is when the subscription was taken, or last taken again.
	SubscribedAt time.Time
}

// ErrSubscriberClosed is a subscription refused because its subscriber is
// closed: a close is what ends a subscription, so one taken while closed
// would never end.
var ErrSubscriberClosed = errors.New("wsm: a closed workspace cannot subscribe")
