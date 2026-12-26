package prompthandler

import (
	"testing"

	"zettel/daemon/internal/state/promptstate"
	zettelv1 "zettel/proto/zettel/v1"
)

func TestDeliveryOfMapsEveryValue(t *testing.T) {
	deferred := zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_DEFERRED
	now := zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_NOW
	unspecified := zettelv1.SubmitPromptDelivery_SUBMIT_PROMPT_DELIVERY_UNSPECIFIED
	unknown := zettelv1.SubmitPromptDelivery(99)
	tests := []struct {
		name    string
		in      *zettelv1.SubmitPromptDelivery
		want    promptstate.Delivery
		wantErr bool
	}{
		{name: "an absent delivery is ordinary", in: nil, want: promptstate.DeliveryOrdinary},
		{name: "DEFERRED is deferred", in: &deferred, want: promptstate.DeliveryDeferred},
		{name: "NOW is now", in: &now, want: promptstate.DeliveryNow},
		{name: "UNSPECIFIED is never sent", in: &unspecified, wantErr: true},
		{name: "an unknown value is never read as ordinary", in: &unknown, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := DeliveryOf(tc.in)

			// Assert
			if (err != nil) != tc.wantErr {
				t.Fatalf("DeliveryOf error = %v, want error %v", err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Fatalf("DeliveryOf = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDeliveryToWireIsDeliveryOfsInverse(t *testing.T) {
	tests := []struct {
		name    string
		in      promptstate.Delivery
		wantErr bool
	}{
		{name: "ordinary", in: promptstate.DeliveryOrdinary},
		{name: "deferred", in: promptstate.DeliveryDeferred},
		{name: "now", in: promptstate.DeliveryNow},
		{name: "a delivery with no spelling is an error", in: promptstate.Delivery(99), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			wire, err := DeliveryToWire(tc.in)

			// Assert
			if tc.wantErr {
				if err == nil {
					t.Fatalf("DeliveryToWire = %v, want an error", wire)
				}
				return
			}
			if err != nil {
				t.Fatalf("DeliveryToWire: %v", err)
			}
			if back, err := DeliveryOf(wire); err != nil || back != tc.in {
				t.Fatalf("DeliveryOf(DeliveryToWire) = %v, %v; want %v", back, err, tc.in)
			}
		})
	}
}
