package sessionstate

import (
	"time"
)

// ColdReadPayment is the one cold read a workspace's user agreed to pay for.
type ColdReadPayment struct {
	// VendorSessionID is the conversation whose context is re-read. Never
	// empty.
	VendorSessionID string
	// LastRequestAtMs is when that conversation's last request was made, in
	// unix millis, as the shim stated it on the gate (conversation.v1
	// SessionCold.last_request_at_ms). Never negative.
	LastRequestAtMs int64
	// Model is the model the read is priced for (conversation.v1
	// SessionCold.requested_model), empty when the shim named none.
	Model string
	// PaidAt is when the user paid.
	PaidAt time.Time
}
