package sessionapi

import (
	"errors"
	"fmt"
	"testing"

	"zettel/daemon/internal/shimapi"
)

func TestIsStandDownNamesEveryStopThisDaemonOrdered(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "a stand-down the supervisor ordered", err: fmt.Errorf("start: %w", shimapi.ErrStandDownOrdered), want: true},
		{name: "a spawn refused while standing down", err: fmt.Errorf("start: %w", shimapi.ErrStandingDown), want: true},
		{name: "a workspace no longer served here", err: fmt.Errorf("start: %w", ErrNotServed), want: true},
		{name: "a shim that would not spawn", err: errors.New("the shim would not spawn"), want: false},
		{name: "no error", err: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act, Assert
			if got := IsStandDown(tt.err); got != tt.want {
				t.Fatalf("IsStandDown(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
