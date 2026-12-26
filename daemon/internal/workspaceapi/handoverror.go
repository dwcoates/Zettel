package workspaceapi

import (
	"errors"
)

// StandingRefusal answers the serving standing a verb refused ERR on: its
// transferring_away and not_yet_adopted arms (verbs.owned), and false for any
// other error, a cancelled context among them. A caller that must tell a
// verb's refusal on the standing from every other failure asks here, so the
// arms it reads are the ones HandedOver reads.
func StandingRefusal(err error) (Standing, bool) {
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		return StandingOwned, false
	}
	switch refusal.Arm {
	case ArmTransferringAway:
		return StandingTransferringAway, true
	case ArmNotYetAdopted:
		return StandingNotYetAdopted, true
	}
	return StandingOwned, false
}
