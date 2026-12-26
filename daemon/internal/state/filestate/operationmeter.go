package filestate

// OperationKind says what an operation does to the state database.
type OperationKind string

// The kinds.
const (
	// OperationRead only reads (store.read).
	OperationRead OperationKind = "read"
	// OperationWrite runs in one write transaction (store.write).
	OperationWrite OperationKind = "write"
)

// OperationUse is what an operation does and whose connection it runs on.
type OperationUse struct {
	Kind OperationKind
	Conn ConnectionRole
}

// OperationUses is every use there is: a write runs on the writer's connection
// alone.
var OperationUses = []OperationUse{
	{OperationRead, ConnectionReader},
	{OperationRead, ConnectionWriter},
	{OperationWrite, ConnectionWriter},
}
