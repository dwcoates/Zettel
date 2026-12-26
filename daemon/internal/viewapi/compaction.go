package viewapi

// CompactionRequestLine is what the footer says the INSTANT a gate's answer is
// taken, before the daemon has dialed the shim at all. The owner's ruling of
// 2026-09-14 is that the request itself is a footer act: the click is
// acknowledged, then the phases refine it.
func CompactionRequestLine(choice, detail string) string {
	switch choice {
	case ChoiceCompact:
		if detail != "" {
			return "compaction requested (" + detail + ")"
		}
		return "compaction requested"
	case ChoiceClear:
		return "clearing the context and resuming the session…"
	case ChoicePay:
		return "resuming the session and paying for the cold read…"
	default:
		return "answering the cold gate…"
	}
}
