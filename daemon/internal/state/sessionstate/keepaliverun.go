package sessionstate

// KeepaliveRunTokens is what a keep-alive run spent, by token kind.
type KeepaliveRunTokens struct {
	Uncached, CacheRead, Write5m, Write1h, Output uint64
}

func (t KeepaliveRunTokens) Values() []any {
	return []any{t.Uncached, t.CacheRead, t.Write5m, t.Write1h, t.Output}
}

// KeepaliveRunEnd is how a keep-alive run ended.
type KeepaliveRunEnd string

// The ends of a keep-alive run.
const (
	// KeepaliveRunResumed is a run a turn ended: the workspace worked again.
	KeepaliveRunResumed KeepaliveRunEnd = "resumed"
	// KeepaliveRunCapped is a run its break-even ended (cachelapse.KeepaliveRunCap).
	KeepaliveRunCapped KeepaliveRunEnd = "run_cap"
	// KeepaliveRunClosed is a run whose workspace closed with no turn after it.
	KeepaliveRunClosed KeepaliveRunEnd = "closed"
)

// KeepaliveRunEnding is the moment EndKeepaliveRun is asked at.
type KeepaliveRunEnding int

// The moments a run's end is asked at.
const (
	// RunEndingBeat is a keep-alive about to be counted: a run a turn ended
	// since is recorded before the beat starts a new one.
	RunEndingBeat KeepaliveRunEnding = iota + 1
	// RunEndingTurnClosed is a turn's close recorded.
	RunEndingTurnClosed
	// RunEndingCap is the run reaching its break-even.
	RunEndingCap
	// RunEndingClosure is the workspace closing or reopening.
	RunEndingClosure
)

// KeepaliveRun is one ended keep-alive run.
type KeepaliveRun struct {
	Beats int
	Spent KeepaliveRunTokens
	End   KeepaliveRunEnd
}
