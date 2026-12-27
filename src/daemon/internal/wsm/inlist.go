package wsm

// inList is the parenthesized list of bind marks an IN clause takes for
// VALUES, and the values as its arguments: THE ONE SPELLING of a statement
// about several named rows. An empty list is a statement nothing satisfies,
// which every caller answers without asking the database, so
// placeholders refuses it.
func inList[T any](values []T) (string, []any) {
	marks := placeholders(len(values))
	args := make([]any, len(values))
	for i, value := range values {
		args[i] = value
	}
	return "(" + marks + ")", args
}
