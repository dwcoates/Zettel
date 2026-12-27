package sessionstate

import (
	conversationv1 "zettel/proto/conversation/v1"
)

// Selections is a workspace's last-known topbar controls. An empty string, or
// an UNSPECIFIED effort, is a control never known for the workspace.
type Selections struct {
	// Model is the last model in force.
	Model string
	// PermissionMode is the last permission mode in force.
	PermissionMode string
	// Effort is the effort the user last picked.
	Effort conversationv1.AgentEffortLevel
}
