package deployapi

// CycleOutcome is how one asked-for stand-down settled. A stand-down still
// pending (the session busy, the park deferred) has not settled.
type CycleOutcome struct {
	// Down reports that no shim serves the session once the attempt settled:
	// it was parked, or nothing served it.
	Down bool
	// Failed reports a read or a park that failed, rather than a rule that
	// kept the session up.
	Failed bool
	// Why is the attempt's account, as its record words it.
	Why string
}
