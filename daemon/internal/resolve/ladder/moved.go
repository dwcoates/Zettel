package ladder

import (
	"zettel/daemon/internal/sessionapi"
)

type (
	FailureClass = sessionapi.FailureClass
)

const (
	ExpectedStop  = sessionapi.ExpectedStop
	NetworkFailed = sessionapi.NetworkFailed
	NoFailure     = sessionapi.NoFailure
	VendorBlocked = sessionapi.VendorBlocked
	VendorFailed  = sessionapi.VendorFailed
	ZettelFailed  = sessionapi.ZettelFailed
)
