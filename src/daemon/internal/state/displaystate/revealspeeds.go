package displaystate

import (
	"math"
)

// RevealKind is which kind of streamed block a speed window measures. Prose
// and thinking are kept apart because they stream at different speeds.
type RevealKind string

// The two block kinds, spelled as a reveal_block_speeds row stores them.
const (
	RevealKindProse    RevealKind = "prose"
	RevealKindThinking RevealKind = "thinking"
)

// Valid reports whether k is one of the two kinds.
func (k RevealKind) Valid() bool {
	return k == RevealKindProse || k == RevealKindThinking
}

// RevealSpeedWindow is one model's window of block speeds for one block kind.
type RevealSpeedWindow struct {
	// Model is the model id the blocks streamed under.
	Model string
	// Kind is the block kind the speeds were measured in.
	Kind RevealKind
	// CharsPerSecond are the blocks' arrival speeds, oldest first.
	CharsPerSecond []float64
}

// ValidRevealSpeed reports whether v is a block speed: a positive finite
// chars/sec. The one test every holder of a speed applies (the pacer on
// Observe, this store on write and on read).
func ValidRevealSpeed(v float64) bool {
	return v > 0 && !math.IsInf(v, 0)
}
