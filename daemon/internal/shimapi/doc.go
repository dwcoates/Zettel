// Package shimapi is what a call to a shim answers with: why it failed, how the
// shim's process ended and who ended it, the state of the link to it, what its
// workspace lock reads, and how long a stop and an adoption of one may take.
//
// It is a contract: values and pure functions, and nothing that does I/O. The
// supervisor and the connection are internal/shimclient. It names no generated
// type of the shim's protocol: a component that calls a shim declares the calls it
// makes, in its own package.
package shimapi
