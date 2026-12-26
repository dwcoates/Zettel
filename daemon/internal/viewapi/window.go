package viewapi

import (
	"fmt"
)

// WindowFill is TOKENS over WINDOW, clamped to [0, 1]: the ONE fill every
// surface that colors a token figure by how full the window is takes (the
// context chip, the cold gate's figure, the footer's cold-gate line). A
// window that is not positive is a caller's bug (contextWindow never answers
// one) and panics rather than dividing by it.
func WindowFill(tokens, window int64) float64 {
	if window <= 0 {
		panic(fmt.Sprintf("topbar.WindowFill: window %d is not positive", window))
	}
	fill := float64(tokens) / float64(window)
	return min(max(fill, 0), 1)
}
