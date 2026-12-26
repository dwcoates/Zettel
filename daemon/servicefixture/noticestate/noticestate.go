// Package noticestate re-exports what a service's tests take from the daemon's
// noticestate package. Only tests import it.
package noticestate

import src "zettel/daemon/internal/state/noticestate"

type (
	WorkspaceSubscription = src.WorkspaceSubscription
)

var (
	AllWorkspaceEvents = src.AllWorkspaceEvents
)
