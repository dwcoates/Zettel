package promptqueue

import "zettel/daemon/internal/ids"

// underway is a Submission on its way through the queue: what its sender asked
// for, and what brought the queue to deliver it now, which no sender says.
type underway struct {
	Submission

	// interjected reports a held prompt delivered because its verdict
	// interrupted the running turn: its StartTurn carries the interruption
	// note. Set by the delivery of a hold.
	interjected bool
	// fromHold reports a submission delivered from its standing hold, which
	// the shim call delivering it claims (shimCall.holds). Set by the
	// delivery of a hold.
	fromHold bool
	// fromWait reports a prompt delivered on arrival driven from its arrival
	// wait (arrival.go), whose wait its delivery ends. Set by the drive of a
	// wait.
	fromWait bool
	// gatePassSpent reports that the wait SUB was driven from has had its pass
	// of the cold gate (promptstate.ArrivalWait.GatePassSpent).
	gatePassSpent bool
}

// untimed answers SUB as whoever keeps it past Submit takes it: the judge, or
// the ledgers a shim call's settle reads. Its stages belong to the caller of
// Submit, whose answer they measure.
func (sub underway) untimed() underway {
	sub.Stages = nil
	return sub
}

// claims answers the standing holds a call delivering SUB claims: its own
// hold when it is delivered from one, none otherwise.
func (sub underway) claims() []ids.TurnID {
	if !sub.fromHold {
		return nil
	}
	return []ids.TurnID{sub.Turn}
}
