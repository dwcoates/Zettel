package viewapi

import (
	"context"
	"errors"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/linkstate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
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

// TopbarAccount is the topbar's account cell: which root the session spends as, and
// the whole set it may switch to.
//
// THE OPTIONS ARE NOT DERIVED FROM THE EMAIL. The cell's click is a dropdown
// of the login options (owner ruling, 2026-09-13), and the resolver renders
// exactly what it was handed — a cell whose options the daemon forgot draws
// the empty reveal that ruling was about, and it draws it loudly rather than
// inventing a one-row list from the current root.
type TopbarAccount struct {
	// Email is the CURRENT root's signed-in address, empty when it is logged
	// out.
	Email string
	// Options is every root the daemon knows, in the account package's order.
	Options []TopbarAccountOption
	// ConfigDir is the root the session spends as: the LOGIN whose default
	// model the selector marks, and the key SetLoginDefaultModel moves it by.
	ConfigDir string
	// DefaultModel is that login's default model (AgentModel.name): the
	// model a new session on it starts under when nobody names one. Never
	// empty, because every login has one.
	DefaultModel string
}

// TopbarAccountOption is one root the session may switch to.
type TopbarAccountOption struct {
	// ConfigDir is the root's path — the echo token SelectAccount takes back.
	ConfigDir string
	// Email is that root's signed-in address, empty when it is logged out.
	Email string
	// Current marks the root the session spends as right now.
	Current bool
}

// TopbarNaming is the workspace's name line and session line, from WSM.
type TopbarNaming struct {
	// Name is the workspace's registry name, which the topbar draws on its own
	// line beneath the summary (TopbarWorkspaceName). It is never composed
	// into the title.
	Name string
	// NamePrefix is the marks drawn before the name (TopbarWorkspaceName.prefix),
	// decided by nameprefix.Of, the one decision the sidebar row wears too. Nil
	// when the name wears none.
	NamePrefix *frontendv1.WorkspaceNamePrefix
	// ConfigDir is the account root this session spends from — the middle
	// field of the session line. A daemon fact (the repo-under-root rule
	// determines it), so it rides the naming rather than any vendor frame.
	ConfigDir string
	// RemoteControl is the workspace's effective remote-control mode
	// (sessionstate.RemoteControl.On), which the remote-control chip draws. A daemon
	// fact too, and riding the naming makes the chip as ready as the strip
	// (remotecontrol.go).
	RemoteControl bool
	// Disabled is whether the workspace is disabled, which the enablement
	// chip draws (enablement.go).
	Disabled bool
	// QueueBypass is the workspace's queue-bypass chip standing, which the
	// chip draws (queuebypass.go). The zero value is a chip not offered.
	QueueBypass QueueBypass
	// ProductionChecks is the workspace's repository's production-check
	// standing, which the production-checks chip draws (productionchecks.go).
	// The zero value draws no chip.
	ProductionChecks ProductionChecks
}

// ProductionChecks is one repository's production-check standing as a
// workspace's chip draws it, resolved by the workspace verbs.
type ProductionChecks struct {
	// On reports that the repository turns production checks on, the only
	// repository that draws the chip.
	On bool
	// Paused reports that the checks are paused.
	Paused bool
	// Lead names the repository's lead, empty while none
	// is made yet.
	Lead string
	// Repository and RepositoryDir are the repository a click acts on.
	Repository    ids.RepoID
	RepositoryDir string
}

// QueueBypass is one workspace's queue-bypass chip, resolved by the
// workspace verbs.
type QueueBypass struct {
	// Offered reports that the workspace's session spends as a personal
	// account, the only kind that draws the chip.
	Offered bool
	// Holds reports that this workspace holds its repository's mode.
	Holds bool
	// HeldBy names the sibling holding the mode, empty when none does.
	HeldBy string
	// Offers are the contexts the off chip's menu offers, in display order,
	// as the workspace verbs decide them (workspace.QueueBypassContext.Proto):
	// the two main-context ones always, and the two existing ones while a
	// bypass conversation is parked. Empty while the mode is held.
	Offers []*frontendv1.TopbarQueueBypassContext
}

// TopbarColdGate is the standing cold-context gate as the topbar states it. It is
// the footer's ColdGate fact seen from this strip: the footer says the
// composer is owned, and this says the whole session-scoped half of the topbar
// is not there to be drawn.
type TopbarColdGate struct {
	// Standing reports whether a gate is open.
	Standing bool
	// ContextTokens is what the cold read would re-read at full price, as the
	// shim's SessionCold stated it. Read only while Standing.
	ContextTokens int64
}

// TopbarLink is one link the summary's menu shows.
type TopbarLink struct {
	// Label is the agent's label for it, drawn as the menu row's text.
	Label string
	// URL is the absolute http or https url a pick opens.
	URL string
	// Owned is whether the workspace's work made what the link points at.
	Owned bool
	// State is how the GitHub pull request the url names stands, as the
	// pull-request watcher last read it; empty for any other url and for a
	// pull request not yet read. A menu row draws it as its badge.
	State linkstate.PullRequestState
	// Title is the title GitHub gives the pull request the url names; empty
	// for any other url and for a pull request not yet read. It replaces
	// Label as the row's text.
	Title string
	// Subscribed is whether the workspace is told about the link's updates
	// (linkstate.WorkspaceLink.Subscribed). A menu row draws it as its
	// "subscribed" badge.
	Subscribed bool
}

// ClosedChild is one child of a parent that is not open, as the summary's
// click menu draws it.
type ClosedChild struct {
	// Ref is the child, echoed on a click that selects (and reopens) it.
	Ref *workspacev1.WorkspaceRef
	// Name is the child's workspace name.
	Name string
	// ShortSummary is the child's short summary, empty when it never set one.
	ShortSummary string
	// Merged reports that the child landed; it closed without landing
	// otherwise.
	Merged bool
}
