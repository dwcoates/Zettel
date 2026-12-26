package filestate

// ConnectionRole says whose connection an operation ran on.
type ConnectionRole string

// The roles.
const (
	// ConnectionReader is one of the reads' own connections.
	ConnectionReader ConnectionRole = "reader"
	// ConnectionWriter is the one connection writes queue for.
	ConnectionWriter ConnectionRole = "writer"
)
