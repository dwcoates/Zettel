package sessionstate

import (
	conversationv1 "zettel/proto/conversation/v1"
)

// ColdGateRecord is one workspace's recorded cold gate.
type ColdGateRecord struct {
	// VendorSessionID is the conversation the gate stands on.
	VendorSessionID string
	// Cold is the shim's judgment of the conversation's cost.
	Cold *conversationv1.SessionCold
	// ConfigDir is the account root the parked conversation spends from.
	ConfigDir string
}
