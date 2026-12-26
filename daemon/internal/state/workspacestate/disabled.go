package workspacestate

// Disabled reports whether the workspace is disabled: it accepts no prompt
// and runs no session until it is enabled (zettel.v1.SetWorkspaceDisabled).
func (w Workspace) Disabled() bool { return w.DisabledAt != nil }
