package deploy

import (
	"zettel/daemon/internal/deployapi"
)

type (
	BuildFailed          = deployapi.BuildFailed
	Component            = deployapi.Component
	ElispVerdict         = deployapi.ElispVerdict
	EmacsClient          = deployapi.EmacsClient
	InstallFailed        = deployapi.InstallFailed
	LayoutChange         = deployapi.LayoutChange
	Outcome              = deployapi.Outcome
	OutcomeKind          = deployapi.OutcomeKind
	Result               = deployapi.Result
	ServiceRestartFailed = deployapi.ServiceRestartFailed
	ShimBounce           = deployapi.ShimBounce
)

const (
	ComponentChessboard      = deployapi.ComponentChessboard
	ComponentDaemon          = deployapi.ComponentDaemon
	ComponentElisp           = deployapi.ComponentElisp
	ComponentLauncher        = deployapi.ComponentLauncher
	ComponentLearn           = deployapi.ComponentLearn
	ComponentLogin           = deployapi.ComponentLogin
	ComponentNewsDigest      = deployapi.ComponentNewsDigest
	ComponentPersistentWifi  = deployapi.ComponentPersistentWifi
	ComponentResources       = deployapi.ComponentResources
	ComponentShim            = deployapi.ComponentShim
	ComponentSidecar         = deployapi.ComponentSidecar
	ComponentStore           = deployapi.ComponentStore
	ComponentTests           = deployapi.ComponentTests
	ComponentWatcher         = deployapi.ComponentWatcher
	ComponentWebapp          = deployapi.ComponentWebapp
	DeferredToSuccessor      = deployapi.DeferredToSuccessor
	ElispOnConnect           = deployapi.ElispOnConnect
	ElispOnDeploy            = deployapi.ElispOnDeploy
	HandingOver              = deployapi.HandingOver
	NoEditor                 = deployapi.NoEditor
	ReloadPushed             = deployapi.ReloadPushed
	Restarted                = deployapi.Restarted
	RestartingAcrossLayout   = deployapi.RestartingAcrossLayout
	ShimsBouncing            = deployapi.ShimsBouncing
	UpToDate                 = deployapi.UpToDate
	WebhostEdgeEmacsAttached = deployapi.WebhostEdgeEmacsAttached
	WebhostEdgeHostAttached  = deployapi.WebhostEdgeHostAttached
)

var (
	ErrAlreadyDeploying = deployapi.ErrAlreadyDeploying
)
