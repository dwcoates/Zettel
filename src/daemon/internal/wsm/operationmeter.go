package wsm

import "time"

// OperationMeter counts what every operation of the state database costs. The
// daemon's is runtimemetrics.Surface.
//
// It is called once or twice per operation, on the caller's own goroutine and
// after the connection is given back, so an implementation takes no lock and
// does no I/O.
//
// An operation nested in another is not observed: its time is the outer one's.
// OP is one of a closed set, the operation names this package's sources spell
// (TestEveryStateOperationNameIsWrittenInTheSource, reposcans/daemonrules).
type OperationMeter interface {
	// ObserveStateWait counts one wait for a connection, whether it ended
	// with the connection or with the caller giving up.
	ObserveStateWait(op string, use OperationUse, waited time.Duration)
	// ObserveStateHold counts one run of an operation, which held its
	// connection for HELD.
	ObserveStateHold(op string, use OperationUse, held time.Duration)
}

// WithOperationMeter counts every operation of the handle on METER. Without
// it nothing is counted.
func WithOperationMeter(meter OperationMeter) Option {
	return func(s *store) {
		s.conns.meter, s.readerConns.meter = meter, meter
	}
}
