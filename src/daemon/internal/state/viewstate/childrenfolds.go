package viewstate

// OpenedFold is one fold an expand opened: the stamp kind and target the
// user's open of it is recorded under (AttentionKind).
type OpenedFold struct {
	Kind   AttentionKind
	Target string
}
