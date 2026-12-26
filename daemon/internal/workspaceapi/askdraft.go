package workspaceapi

import (
	"strings"

	conversationv1 "zettel/proto/conversation/v1"
)

// DeniedByUser is a permission decision's deny arm carrying the user's reason:
// the one builder of the shape, for the card's deny button and a typed deny
// alike. A blank reason is no reason, and leaves the message UNSET.
func DeniedByUser(reason string) *conversationv1.AgentPermissionDecision_Denied {
	denied := &conversationv1.AgentPermissionDeniedByUser{}
	if strings.TrimSpace(reason) != "" {
		denied.Message = &reason
	}
	return &conversationv1.AgentPermissionDecision_Denied{Denied: denied}
}
