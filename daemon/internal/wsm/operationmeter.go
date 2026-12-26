package wsm

import "time"

// OperationKind says what an operation does to the state database.
type OperationKind string

// The kinds.
const (
	// OperationRead only reads (store.read).
	OperationRead OperationKind = "read"
	// OperationWrite runs in one write transaction (store.write).
	OperationWrite OperationKind = "write"
)

// OperationUse is what an operation does and whose connection it runs on.
type OperationUse struct {
	Kind OperationKind
	Conn ConnectionRole
}

// OperationUses is every use there is: a write runs on the writer's connection
// alone.
var OperationUses = []OperationUse{
	{OperationRead, ConnectionReader},
	{OperationRead, ConnectionWriter},
	{OperationWrite, ConnectionWriter},
}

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
