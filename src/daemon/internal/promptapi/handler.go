package promptapi

import (
	"fmt"
)

// RecognitionName renders a recognition for a log record.
func RecognitionName(r Recognition) string {
	switch r {
	case RecognizedNone:
		return "prompt"
	case RecognizedPanel:
		return "panel"
	case RecognizedRefused:
		return "refused"
	case RecognizedAct:
		return "session_act"
	case RecognizedAskAnswer:
		return "ask_answer"
	default:
		return fmt.Sprintf("recognition(%d)", r)
	}
}
