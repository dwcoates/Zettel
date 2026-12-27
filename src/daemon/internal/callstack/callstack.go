// Package callstack names the functions a goroutine is running through, for a
// record that must say where it came from.
package callstack

import (
	"runtime"

	"zettel/logging/logsite"
)

// depth bounds the frames Outward names. The code a record is about is a few
// calls from the statement that writes it (a sink method, an apply closure, a
// logger lookup), and the names must reach past those to who sent the call.
const depth = 16

// Outward names the call stack it was called on, innermost first, leaving out
// the SKIP innermost functions: 0 starts at Outward's caller. Each function is
// normalized (logsite.NormalizeFunction), so a closure is named by the
// function it is written in, and a run of one function is named once.
func Outward(skip int) []string {
	var pcs [depth]uintptr
	// Skip runtime.Callers and Outward.
	n := runtime.Callers(skip+2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var out []string
	for {
		frame, more := frames.Next()
		if fn := logsite.NormalizeFunction(frame.Function); len(out) == 0 || out[len(out)-1] != fn {
			out = append(out, fn)
		}
		if !more {
			return out
		}
	}
}
