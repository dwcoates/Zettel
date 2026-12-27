package filestate

// StoredRowMoves is how far this daemon's background moves of the stored rows
// have come (MoveStoredRows). Until they are over, much of the file's live data
// may be about to go.
type StoredRowMoves int32

const (
	// StoredRowsMoving says a move has not ended, or none has begun.
	StoredRowsMoving StoredRowMoves = iota
	// StoredRowsMoved says every move ended with every row in its newest form but
	// those it had to refuse, which no later pass of this daemon tries again.
	StoredRowsMoved
	// StoredRowMoveFailed says a move ended early; the next daemon goes on with
	// it.
	StoredRowMoveFailed
)
