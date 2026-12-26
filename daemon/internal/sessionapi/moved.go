package sessionapi

import (
	"zettel/daemon/internal/failureclass"
)

type (
	FailureClass = failureclass.FailureClass
)

const (
	ExpectedStop  = failureclass.ExpectedStop
	NetworkFailed = failureclass.NetworkFailed
	NoFailure     = failureclass.NoFailure
	VendorBlocked = failureclass.VendorBlocked
	VendorFailed  = failureclass.VendorFailed
	ZettelFailed  = failureclass.ZettelFailed
)
