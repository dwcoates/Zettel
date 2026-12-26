package deployapi

import (
	"errors"
	"fmt"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/ids"
	zettelv1 "zettel/proto/zettel/v1"
)

// Component is a deployable part of the stack.
type Component string

// The components, in the order a deploy reports them.
const (
	ComponentStore   Component = "store"
	ComponentSidecar Component = "sidecar"
	ComponentLearn   Component = "learn"
	ComponentTests   Component = "tests"
	// ComponentPersistentWifi is the persistent-wifi service, which holds
	// the persistent-wifi mode.
	ComponentPersistentWifi Component = "persistent-wifi"
	// ComponentWatcher is the Watcher service, which follows pull requests,
	// GitHub merge queues and workflow runs, and Slack threads.
	ComponentWatcher Component = "watcher"
	// ComponentLogin is the Login service, which holds the vendor's login
	// terminal per account root.
	ComponentLogin Component = "login"
	// ComponentChessboard is the chess board service, which builds and runs
	// the CEE CLI webapp for the feed's chess boards.
	ComponentChessboard Component = "chessboard"
	// ComponentNewsDigest is the news digest service, which makes and stands
	// the daily Claude news digest.
	ComponentNewsDigest Component = "news-digest"
	// ComponentResources is the Resource Manager service, which measures
	// every Zettel process and runs the storage sweep and the worktree
	// reaper.
	ComponentResources Component = "resources"
	// ComponentLauncher is the launcher, Zettel.app, which posts every macOS
	// desktop banner.
	ComponentLauncher Component = "launcher"
	ComponentElisp    Component = "elisp"
	ComponentDaemon   Component = "daemon"
	ComponentShim     Component = "shim"
	ComponentWebapp   Component = "webapp"
)

// Arm names a component on the wire.
func (c Component) Arm() zettelv1.DeployComponent {
	switch c {
	case ComponentDaemon:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_DAEMON
	case ComponentShim:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_SHIM
	case ComponentWebapp:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_WEBAPP
	case ComponentStore:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_STORE
	case ComponentSidecar:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_SIDECAR
	case ComponentElisp:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_ELISP
	case ComponentLearn:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_LEARN
	case ComponentTests:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_TESTS
	case ComponentPersistentWifi:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_PERSISTENT_WIFI
	case ComponentWatcher:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_WATCHER
	case ComponentLogin:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_LOGIN
	case ComponentChessboard:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_CHESSBOARD
	case ComponentNewsDigest:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_NEWS_DIGEST
	case ComponentResources:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_RESOURCES
	case ComponentLauncher:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_LAUNCHER
	default:
		return zettelv1.DeployComponent_DEPLOY_COMPONENT_UNSPECIFIED
	}
}

// OutcomeKind is what a deploy decided for one component.
type OutcomeKind string

// The decisions.
const (
	UpToDate            OutcomeKind = "up_to_date"
	Restarted           OutcomeKind = "restarted"
	HandingOver         OutcomeKind = "handing_over"
	ShimsBouncing       OutcomeKind = "shims"
	ReloadPushed        OutcomeKind = "reload_pushed"
	DeferredToSuccessor OutcomeKind = "deferred_to_successor"
	// NoEditor is the elisp of a deploy that found no Emacs connected: no
	// editor was compared with the fresh build, so it is never UpToDate. The
	// next Emacs to connect is decided by ElispVerdict.
	NoEditor OutcomeKind = "no_editor"
	// RestartingAcrossLayout is a stale daemon whose fresh build changes the
	// state layout by a BREAKING step: it is rolled out stop-then-start
	// (rollout.Controller.Restart), never handed over, because a joining
	// successor carries an older layout forward by additive steps alone
	// (wsm.OpenJoining).
	RestartingAcrossLayout OutcomeKind = "restarting_across_layout"
)

// Outcome is one component's decision.
type Outcome struct {
	Component Component
	// Build is the fresh build's content hash.
	Build string
	Kind  OutcomeKind
	// Handover is set for HandingOver and RestartingAcrossLayout.
	Handover HandoverAcceptance
	// Layouts is set for RestartingAcrossLayout: the running and the fresh
	// state layout.
	Layouts LayoutChange
	// Shims is set for ShimsBouncing: one entry per stale shim.
	Shims []ShimBounce
	// Recipients is set for ReloadPushed.
	Recipients int
}

// LayoutChange is the state layout a running daemon writes and the one its
// fresh build writes.
type LayoutChange struct {
	Running, Fresh int
}

// ShimBounce is one stale shim and the registry's decision for it.
type ShimBounce struct {
	Workspace ids.WorkspaceID
	Decision  bounce.Decision
}

// Result is a whole deploy's decisions, one per component.
type Result struct {
	Outcomes []Outcome
}

// ErrAlreadyDeploying refuses a deploy asked for while one runs.
var ErrAlreadyDeploying = errors.New("deploy: a deploy is already running")

// ServiceRestartFailed is a launchd service that did not come back onto the
// fresh build. Its artifacts ARE installed.
type ServiceRestartFailed struct {
	Component Component
	Detail    string
}

func (e *ServiceRestartFailed) Error() string {
	return fmt.Sprintf("deploy: restart the %s: %s", e.Component, e.Detail)
}

// EmacsClient is one open Emacs WatchDaemon stream and the elisp it reported.
type EmacsClient struct {
	ID    string
	Build string
}

// The triggers of an elisp decision, recorded on every one (elispStale).
const (
	// ElispOnConnect is an Emacs WatchDaemon stream connecting.
	ElispOnConnect = "connect"
	// ElispOnDeploy is a deploy that changed the checkout without moving the
	// daemon, deciding every Emacs stream already standing.
	ElispOnDeploy = "deploy"
)

// ElispVerdict is one connecting Emacs stream's elisp decision.
type ElispVerdict struct {
	// Fresh is the checkout's elisp build the stream's was compared with.
	Fresh string
	// ModuleRoot is the checkout the fresh elisp is loaded from.
	ModuleRoot string
	// Stale is whether the stream runs other elisp than Fresh, and must
	// reload before it is served anything else.
	Stale bool
}
