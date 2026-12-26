// Package selection holds the checks that a change to any file selects every suite
// that reads it, which the merge gate's narrowed runs rest on, and the scan
// that pins the rule beneath them: a system's integration tests run that
// system alone.
package selection
