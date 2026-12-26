package shimclient

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
)

func TestOnlyNetworkFaults(t *testing.T) {
	network := &conversationv1.SessionFault{Kind: &conversationv1.SessionFault_NetworkUnreachable{NetworkUnreachable: &conversationv1.SessionFaultNetworkUnreachable{}}}
	store := &conversationv1.SessionFault{Kind: &conversationv1.SessionFault_StoreUnreachable{StoreUnreachable: &conversationv1.SessionFaultStoreUnreachable{}}}
	tests := []struct {
		name   string
		faults []*conversationv1.SessionFault
		want   bool
	}{
		{name: "no faults", want: false},
		{name: "a network fault alone", faults: []*conversationv1.SessionFault{network}, want: true},
		{name: "a network fault beside a store fault", faults: []*conversationv1.SessionFault{network, store}, want: false},
		{name: "a store fault alone", faults: []*conversationv1.SessionFault{store}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := onlyNetworkFaults(tt.faults)

			// Assert
			if got != tt.want {
				t.Fatalf("onlyNetworkFaults = %v, want %v", got, tt.want)
			}
		})
	}
}
