package displaystate

import (
	"slices"
)

// WHICH PANEL OF THE FOOTER A WORKSPACE'S READER LEFT OPEN
// (zettel.v1.SetFooterPanel). The page decides it and draws it; the daemon
// keeps it so the page's next load opens on it, whatever address that page has.

// FooterPanel is what a workspace's reader has open in the footer: one panel,
// or nothing. The zero value is a choice no page has ever told.
type FooterPanel string

// Every FooterPanel. The values are stored, so they never change.
const (
	// FooterPanelNeverTold is a workspace whose page has told nothing yet. It
	// is never recorded.
	FooterPanelNeverTold FooterPanel = ""
	// FooterPanelClosed is the section closed.
	FooterPanelClosed        FooterPanel = "closed"
	FooterPanelTokens        FooterPanel = "tokens"
	FooterPanelAgents        FooterPanel = "agents"
	FooterPanelTasks         FooterPanel = "tasks"
	FooterPanelShells        FooterPanel = "shells"
	FooterPanelMonitors      FooterPanel = "monitors"
	FooterPanelCrons         FooterPanel = "crons"
	FooterPanelChildren      FooterPanel = "children"
	FooterPanelSubscriptions FooterPanel = "subscriptions"
)

// FooterPanels is every choice a page can tell: closed, then each panel.
var FooterPanels = []FooterPanel{
	FooterPanelClosed, FooterPanelTokens, FooterPanelAgents, FooterPanelTasks, FooterPanelShells,
	FooterPanelMonitors, FooterPanelCrons, FooterPanelChildren, FooterPanelSubscriptions,
}

// Tellable reports whether P is a choice a page can tell.
func (p FooterPanel) Tellable() bool { return slices.Contains(FooterPanels, p) }
