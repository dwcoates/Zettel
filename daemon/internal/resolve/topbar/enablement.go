package topbar

import (
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// THE ENABLEMENT CHIP IS A WORKSPACE FACT, as the remote-control chip is: the
// mark is the registry record's (workspacestate.Workspace.DisabledAt), so every
// strip draws it, shim or no shim. It rides the naming (Naming.Disabled), and a
// change is stated alone (SetDisabled) and publishes at once.

// The chip's hover text, one per state, composed by the daemon.
const (
	enabledTooltip  = "Workspace enabled · click to disable it: it accepts no prompts, and its session ends, a running turn included"
	disabledTooltip = "Workspace disabled: it accepts no prompts and runs no session · click to enable"
)

// SetDisabled replaces whether the workspace is disabled, leaving the rest of
// the naming as it is. Its sole producer is the workspace verbs, on every
// SetWorkspaceDisabled.
func (r *resolver) SetDisabled(ws ids.WorkspaceID, disabled bool) {
	r.mutate(ws, "daemon.topbar.set_disabled", "the topbar took whether the workspace is disabled",
		dlog.Context{"disabled": disabled},
		func(s *wsState) {
			s.naming.Disabled = disabled
		})
}

// enablementChip projects the mark onto the chip: the arm, and the hover text
// saying what a click does.
func enablementChip(disabled bool) *frontendv1.TopbarEnablement {
	if disabled {
		return &frontendv1.TopbarEnablement{
			State:   &frontendv1.TopbarEnablement_Disabled{Disabled: &frontendv1.TopbarEnablementDisabled{}},
			Tooltip: &frontendv1.TopbarEnablementTooltip{Text: disabledTooltip},
		}
	}
	return &frontendv1.TopbarEnablement{
		State:   &frontendv1.TopbarEnablement_Enabled{Enabled: &frontendv1.TopbarEnablementEnabled{}},
		Tooltip: &frontendv1.TopbarEnablementTooltip{Text: enabledTooltip},
	}
}
