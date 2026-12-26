package viewapi

import (
	"context"
	"errors"
	"time"

	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// The typed refusals the read side answers with. Each is a fact about the
// REQUEST, never about the feed's contents: an empty feed is a page, not an
// error.
//
// THE SERVER MAPS THESE ONTO THE LANDED ERROR ARMS, one for one, and this is
// the one place the mapping is written down:
//
//	ErrUnknownFeed  → OpenFeedError.feed_not_in_workspace /
//	                  GetFeedPageError.feed_not_in_workspace
//	ErrUnknownToken → WatchFeed's transport refusal (the token names no feed
//	                  this daemon minted, so no page-level arm applies)
//	ErrTokenExpired → the same, with the reader expected to re-open the feed
//	ErrTargetNotFound     → LoadFeedThroughError.not_found
//	ErrHistoryUnavailable → LoadFeedThroughError.history_unavailable; OpenFeed
//	                        and GetFeedPage have no arm for it and answer a
//	                        transport error (book.go)
//	ErrReleased → a transport error, on every read (release.go): the workspace
//	              is another daemon's
//
// `feed_undecodable` is deliberately NOT produced here: the server decodes a
// FeedId before it reaches this package, so a value that does not decode never
// becomes a resolver call.
var (
	// ErrUnknownToken is a watch token this resolver never minted, or one
	// minted for another workspace or feed.
	ErrUnknownToken = errors.New("feed: unknown watch token")
	// ErrTokenExpired is a token whose pinned start has fallen out of the
	// feed's retained publication log, so the never-miss guarantee cannot be
	// honored. The reader re-opens the feed.
	ErrTokenExpired = errors.New("feed: watch token's pinned start is no longer retained")
	// ErrUnknownFeed is a feed this workspace does not own.
	ErrUnknownFeed = errors.New("feed: unknown feed for this workspace")
)

// Tail is one feed's live publication stream, pinned to the token OpenFeed
// minted. It is publish's guarantee in the feed's spelling: the reader misses
// no publication between the page (and, on the root feed, the held section)
// it was served and the first publication it streams.
type Tail interface {
	// Publications yields every publication for this feed from the pinned
	// start, in order — row upserts and removals, and on the root feed the held
	// section's changes — closing only when ctx is cancelled. The reader acks
	// each publication once it has written it: until then it counts as work
	// in flight (internal/inflight).
	Publications(ctx context.Context) (<-chan Publication, func())
	// Token is the watch token this tail answers to.
	Token() *zettelv1.FeedWatchToken
}

// FinishBlocked is why a close was refused: a close requires quiet, and the
// refusal MANIFESTS IN THE FOOTER rather than only in the rpc's answer.
type FinishBlocked struct {
	// Reason names what is not quiet: "turn_in_flight", "live_work",
	// "merge_queued", "lease_held", or, for a standing close
	// request alone, "open_children".
	Reason string
	// Detail is the human-readable sentence the footer draws. It is also the
	// `summary` WorkspaceFinishBlocked carries: ONE composed sentence, so a
	// caller with no footer reads exactly what the footer's activity line
	// shows (landing 7).
	Detail string
	// The evidence the quiet check computed, whole, so the refusal states it
	// rather than only naming the first blocker it hit. Every field is filled
	// on every blocker.
	TurnInFlight bool
	// LiveWork counts the detached agents and shells still live.
	LiveWork uint32
	// MergeQueued reports a merge that still owes this workspace work.
	MergeQueued bool
	// LeaseHolder names the occupant whose lease holds the workspace ("" when
	// none): a shim relaunch, a stand-down, a merge, or the daemon's drain. A
	// finish never acts beside one; it waits for the lease's release.
	LeaseHolder string
	// Standing marks the workspace's standing close request waiting on what
	// blocks it (zettel.v1.CloseWorkspaceRequest.stand), drawn as the
	// closing status's `waiting` step, rather than a one-time close refused.
	// A standing close yields to a turn in flight and to a wait on the user,
	// which the footer draws instead while they last.
	Standing bool
}

// Fault is one standing daemon fault, as the footer draws it. The daemon's
// health package decides which cell a kind claims (THE FAULT PARTITION, stated
// in internal/health/footer.go and normatively in footer.proto); the resolver
// takes the verdict and draws it, deriving nothing.
type Fault struct {
	// ID is the fault record's id; CloseFault retracts it by this.
	ID string
	// Kind is the fault kind, spelled as the daemon's fault vocabulary spells
	// it.
	Kind string
	// Status is the footer status the fault CLAIMS: "disconnected", "blocked",
	// or EMPTY for a non-escalating fault, which leaves the strip exactly as
	// it stands and is recorded.
	Status string
	// SubStatus is the bucket within that status, empty when Status is.
	SubStatus string
	// Cause is why the status stands, the one fixed plain English sentence the
	// activity cell draws (health.FaultCell.Cause). Never empty for a fault
	// that claims a status.
	Cause string
	// Detail is the fault's own account, for the record. Empty is legal.
	Detail string
	// At is when the fault began standing.
	At time.Time
}

// StatusFacts are the session facts the /status panel splices beside the
// daemon's own version. Each is stated exactly as the session stated it; an
// EMPTY value is a fact the session has not stated, and the panel OMITS its
// row rather than drawing a blank one.
type StatusFacts struct {
	// Account is the logged-in email, empty when the config root is logged out.
	Account string
	// Model is the effective model, the vendor's own spelling.
	Model string
	// PermissionMode is the mode in force, in its wire spelling.
	PermissionMode string
}

// ImageResolver turns a record's image reference — a host path or a URL — into
// a `src` a webview can load, plus the alt text. That resolution is the
// daemon's and never the client's, and it is injected because how a host path
// becomes a fetchable URL is the server's business rather than this package's.
type ImageResolver func(*conversationv1.ImageBlock) (src string, alt string, err error)
