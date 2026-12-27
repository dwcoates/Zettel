package clock

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPauseEndsWithItsPeriodOrItsContext(t *testing.T) {
	tests := []struct {
		name   string
		period time.Duration
		cut    bool
	}{
		{name: "a period that passes", period: time.Nanosecond},
		{name: "a context that ends first", period: time.Hour, cut: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.cut {
				cancel()
			}

			// Act
			err := Pause(ctx, tt.period)

			// Assert
			if errors.Is(err, context.Canceled) != tt.cut || (!tt.cut && err != nil) {
				t.Fatalf("Pause = %v, want a cut %v", err, tt.cut)
			}
		})
	}
}
