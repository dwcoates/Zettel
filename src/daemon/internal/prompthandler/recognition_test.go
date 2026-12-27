package prompthandler

import (
	"testing"
)

func TestRecognizeIsExposedOnTheHandler(t *testing.T) {
	// Arrange
	h := newHarness(t)
	// Act
	kind, literal := h.h.Recognize("/help")
	// Assert
	if kind != RecognizedRefused || literal != "/help" {
		t.Fatalf("Recognize = (%s, %q), want the refusal and the literal", recognitionName(kind), literal)
	}
}
