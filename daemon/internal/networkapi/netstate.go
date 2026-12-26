package networkapi

// Evidence names what decided a failure was the network's.
type Evidence string

const (
	// EvidenceFaultOpen is a network_unreachable fault standing when the
	// failure was classified.
	EvidenceFaultOpen Evidence = "network_fault_open"
	// EvidenceCLIWords is the failure's own account naming a network failure.
	EvidenceCLIWords Evidence = "cli_words"
	// EvidenceReachabilityCheck is the daemon's own probe failing to reach
	// the API.
	EvidenceReachabilityCheck Evidence = "reachability_check"
	// EvidenceOutageStanding is an outage already standing when the work was
	// about to start (Standing): nothing was tried against the network.
	EvidenceOutageStanding Evidence = "outage_standing"
)
