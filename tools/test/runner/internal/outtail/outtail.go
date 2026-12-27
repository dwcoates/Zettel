// Package outtail is the one bounded tail of a process's output that testrun
// quotes: a failed unit's event, and a module build's compiler output.
package outtail

// Bytes bounds a tail.
const Bytes = 4000

// Of is the end of output, at most Bytes, cut at a line start where one falls
// inside the window.
func Of(output []byte) string { return lastBytes(output, Bytes) }

// lastBytes is the end of output, at most n bytes, cut at a line start where
// one falls inside the window.
func lastBytes(output []byte, n int) string {
	if len(output) <= n {
		return string(output)
	}
	cut := output[len(output)-n:]
	for i, b := range cut {
		if b == '\n' && i+1 < len(cut) {
			return string(cut[i+1:])
		}
	}
	return string(cut)
}
