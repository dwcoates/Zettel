package deployapi

import (
	"fmt"

	"google.golang.org/protobuf/encoding/protojson"

	zettelv1 "zettel/proto/zettel/v1"
)

// EncodeReason renders a typed DrainReason for the WSM row. The reason is
// stored WHOLE rather than as an arm name, because DrainReasonOperator carries
// a note that an arm name alone would drop — and a drain banner that lost the
// operator's own sentence across a restart would be a different fact.
func EncodeReason(reason *zettelv1.DrainReason) (string, error) {
	if reason == nil || reason.GetKind() == nil {
		return "", fmt.Errorf("drain: a drain reason states its arm")
	}
	if op := reason.GetOperator(); op != nil && op.GetNote() == "" {
		return "", fmt.Errorf("drain: an operator drain reason states a non-blank note")
	}
	out, err := protojson.Marshal(reason)
	if err != nil {
		return "", fmt.Errorf("drain: encode the drain reason: %w", err)
	}
	return string(out), nil
}

// DecodeReason reads back what EncodeReason wrote. A row that will not decode
// is an error rather than an untyped fallback: the banner names the arm, and a
// guessed arm would name the wrong one.
func DecodeReason(stored string) (*zettelv1.DrainReason, error) {
	var reason zettelv1.DrainReason
	if err := protojson.Unmarshal([]byte(stored), &reason); err != nil {
		return nil, fmt.Errorf("drain: decode the stored drain reason %q: %w", stored, err)
	}
	if reason.GetKind() == nil {
		return nil, fmt.Errorf("drain: the stored drain reason %q names no arm", stored)
	}
	return &reason, nil
}
