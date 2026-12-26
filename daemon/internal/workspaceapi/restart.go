package workspaceapi

// IdleRestart is what RestartWhenIdle did: ran the restart at once, or
// SCHEDULED it behind the work in flight it names.
type IdleRestart struct {
	// Scheduled reports that the restart was registered behind work in
	// flight; false means it ran at once and finished.
	Scheduled bool
	// TurnInFlight, DetachedWork and AlreadyPending are what a scheduled
	// restart waits on, as the bounce registry read it when it decided.
	TurnInFlight   bool
	DetachedWork   int
	AlreadyPending bool
}
