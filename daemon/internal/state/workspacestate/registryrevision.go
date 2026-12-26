package workspacestate

// RegistryStamp is where the registry stands in the state file, and whether
// another connection has written the file: two stamps of one handle compare.
type RegistryStamp struct {
	// Revision is the registry's revision: it moves with every write to it.
	Revision int64
	// Others is the mark of the file's other writers. While two stamps hold
	// one mark, every commit between them was this handle's own.
	Others OthersMark
}

// OthersMark is what a handle knows of the commits it did not make. Compare two
// for equality only.
//
// SQLite's data_version moves on a connection exactly when ANOTHER connection
// commits. It counts from that connection's own start, so it says nothing
// beside one read on a different connection: a promotion swaps the handle's
// connection and the pool may replace one, and the mark names which it was
// read on.
type OthersMark struct {
	Connection  any
	DataVersion int64
}
