package failureclass

// FailureClass is what a turn-ending agent failure means for the workspace's
// status: which rung it leaves the workspace on, and how its turn end reads.
type FailureClass int

// The failure classes.
const (
	// NoFailure is a turn that did not fail.
	NoFailure FailureClass = iota
	// VendorBlocked is the vendor or the account refusing the session until
	// something outside it is resolved: drawn `vendor_blocked` on the roster
	// and `vendor_fault` with the block's own step (auth, usage limit,
	// billing, vendor error) on the footer, both turquoise.
	VendorBlocked
	// VendorFailed is a turn the vendor ENDED OR REFUSED for a reason that
	// does not block the session: a transient api error, a token or turn
	// ceiling, a refusal, an execution error, every other abnormal end the
	// run reported. Its turn raises a VENDOR TURN FAULT (ResolveTurnFault).
	VendorFailed
	// ZettelFailed is a turn Zettel's own machinery ended: the vendor
	// query died under it. Its turn raises a ZETTEL TURN FAULT.
	ZettelFailed
	// NetworkFailed is a turn whose request never reached the API: the
	// connection failed below any answer (conversation.v1.ApiUnreachable).
	// Its turn raises a NETWORK TURN FAULT, which puts nothing on the status:
	// the session's own network fault, stood from the same failure, carries
	// it and clears the moment the API answers again.
	NetworkFailed
	// ExpectedStop is a stop someone configured or asked for, awaiting the
	// user: a turn end on the idle rung, drawn exactly as a completion
	// (`done`, green) and never as a failure.
	ExpectedStop
)

// String names a class, for the record.
func (c FailureClass) String() string {
	switch c {
	case NoFailure:
		return "none"
	case VendorBlocked:
		return "vendor_blocked"
	case VendorFailed:
		return "vendor_failed"
	case ZettelFailed:
		return "zettel_failed"
	case NetworkFailed:
		return "network_failed"
	case ExpectedStop:
		return "expected_stop"
	default:
		return "unknown"
	}
}
