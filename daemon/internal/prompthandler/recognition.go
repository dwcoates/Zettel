package prompthandler

// Recognize reports what the daemon makes of a submission's text without acting
// on it, answering the recognition and the literal command as typed.
func (h *handler) Recognize(text string) (Recognition, string) {
	got := recognize(text)
	return got.Kind, got.Literal
}
