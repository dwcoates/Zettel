package viewstate

import (
	"zettel/daemon/internal/state/displaystate"
	"zettel/daemon/internal/state/faultstate"
)

type (
	ComposerMention       = displaystate.ComposerMention
	ComposerMentionKind   = displaystate.ComposerMentionKind
	ComposerSelection     = displaystate.ComposerSelection
	ComposerSelectionKind = displaystate.ComposerSelectionKind
	DurableFeedRow        = displaystate.DurableFeedRow
	Fault                 = faultstate.Fault
	FaultMatch            = faultstate.FaultMatch
	FaultScope            = faultstate.FaultScope
	FooterPanel           = displaystate.FooterPanel
	RevealKind            = displaystate.RevealKind
	RevealSpeedWindow     = displaystate.RevealSpeedWindow
	SelectionWrite        = displaystate.SelectionWrite
	TreeWrapRangeError    = displaystate.TreeWrapRangeError
)

const (
	ComposerMentionCommand     = displaystate.ComposerMentionCommand
	ComposerMentionWorkspace   = displaystate.ComposerMentionWorkspace
	ComposerSelectionChannel   = displaystate.ComposerSelectionChannel
	ComposerSelectionCommand   = displaystate.ComposerSelectionCommand
	ComposerSelectionWorkspace = displaystate.ComposerSelectionWorkspace
	DefaultFeedTextScale       = displaystate.DefaultFeedTextScale
	DefaultSidebarTextScale    = displaystate.DefaultSidebarTextScale
	FooterPanelAgents          = displaystate.FooterPanelAgents
	FooterPanelChildren        = displaystate.FooterPanelChildren
	FooterPanelClosed          = displaystate.FooterPanelClosed
	FooterPanelCrons           = displaystate.FooterPanelCrons
	FooterPanelMonitors        = displaystate.FooterPanelMonitors
	FooterPanelNeverTold       = displaystate.FooterPanelNeverTold
	FooterPanelShells          = displaystate.FooterPanelShells
	FooterPanelSubscriptions   = displaystate.FooterPanelSubscriptions
	FooterPanelTasks           = displaystate.FooterPanelTasks
	FooterPanelTokens          = displaystate.FooterPanelTokens
	MaxTreeWrapColumns         = displaystate.MaxTreeWrapColumns
	MinTreeWrapColumns         = displaystate.MinTreeWrapColumns
	RevealKindProse            = displaystate.RevealKindProse
	RevealKindThinking         = displaystate.RevealKindThinking
	SelectKeepingHistory       = displaystate.SelectKeepingHistory
	SelectRecording            = displaystate.SelectRecording
)

var (
	FooterPanels     = displaystate.FooterPanels
	ValidRevealSpeed = displaystate.ValidRevealSpeed
)
