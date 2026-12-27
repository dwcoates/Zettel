package netstate

import (
	"zettel/daemon/internal/networkapi"
)

type (
	Evidence = networkapi.Evidence
)

const (
	EvidenceCLIWords          = networkapi.EvidenceCLIWords
	EvidenceFaultOpen         = networkapi.EvidenceFaultOpen
	EvidenceOutageStanding    = networkapi.EvidenceOutageStanding
	EvidenceReachabilityCheck = networkapi.EvidenceReachabilityCheck
)
