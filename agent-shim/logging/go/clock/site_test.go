package clock_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock"
)

func TestTheSiteIsWhoCalledTheClock(t *testing.T) {
	tests := []struct {
		name string
		arm  func(clock.Source)
	}{
		{"After", func(c clock.Source) { c.After(0) }},
		{"NewTimer", func(c clock.Source) { c.NewTimer(0) }},
		{"AfterFunc", func(c clock.Source) { c.AfterFunc(0, func() {}) }},
		{"NewTicker", func(c clock.Source) { t.Cleanup(c.NewTicker(time.Millisecond).Stop) }},
		{"WithTimeout", func(c clock.Source) {
			_, cancel := c.WithTimeout(context.Background(), 0)
			t.Cleanup(cancel)
		}},
		{"WithDeadline", func(c clock.Source) {
			_, cancel := c.WithDeadline(context.Background(), time.Now())
			t.Cleanup(cancel)
		}},
		{"Repeat", func(c clock.Source) {
			ctx, cancel := context.WithCancel(context.Background())
			clock.Repeat(ctx, c, 0, time.Hour, func(context.Context) { cancel() })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			sites := clock.SitesUnderCensus(t)

			// Act.
			tt.arm(clock.System{})

			// Assert.
			if got := <-sites; !strings.HasPrefix(got, testSite) {
				t.Fatalf("site = %q, want this test", got)
			}
		})
	}
}

// testSite begins the name of every function literal of the test above.
const testSite = "zettel/logging/clock_test.TestTheSiteIsWhoCalledTheClock"
