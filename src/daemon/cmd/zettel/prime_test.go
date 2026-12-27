package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestPrimeRunsItsStepsInOrder pins what a client can receive before it asks
// for anything: a schedule and a text zoom that outlived a bounce are stated
// again, and a failed step ends the priming with its own error.
func TestPrimeRunsItsStepsInOrder(t *testing.T) {
	const whole = "version registry queued_creates standing_drain feed_scale=1.25 sidebar_scale=0.75 persistent_wifi"
	tests := []struct {
		name    string
		joining bool
		fails   string
		want    string
	}{
		{name: "a fresh boot states everything", want: whole},
		{name: "a joining successor leaves the queued creates to its takeover", joining: true,
			want: strings.Replace(whole, "queued_creates ", "", 1)},
		{name: "an unpublished registry", fails: "registry", want: "version registry"},
		{name: "queued creates that cannot be taken up", fails: "queued_creates", want: "version registry queued_creates"},
		{name: "a standing drain that cannot be announced", fails: "standing_drain", want: "version registry queued_creates standing_drain"},
		{name: "an unreadable feed zoom", fails: "read_feed_scale", want: "version registry queued_creates standing_drain"},
		{name: "an unreadable sidebar zoom", fails: "read_sidebar_scale", want: "version registry queued_creates standing_drain feed_scale=1.25"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			failure := errors.New("refused")
			var ran []string
			fail := func(name string) error {
				if name == tt.fails {
					return failure
				}
				return nil
			}
			step := func(name string) func(context.Context) error {
				return func(context.Context) error {
					ran = append(ran, name)
					return fail(name)
				}
			}
			seed := func(name string) func(float64) {
				return func(scale float64) { ran = append(ran, fmt.Sprintf("%s=%v", name, scale)) }
			}
			steps := primeSteps{
				Joining:              tt.joining,
				Version:              func(context.Context) { ran = append(ran, "version") },
				Registry:             step("registry"),
				QueuedCreates:        step("queued_creates"),
				StandingDrain:        step("standing_drain"),
				FeedTextScale:        func(context.Context) (float64, error) { return 1.25, fail("read_feed_scale") },
				SeedFeedTextScale:    seed("feed_scale"),
				SidebarTextScale:     func(context.Context) (float64, error) { return 0.75, fail("read_sidebar_scale") },
				SeedSidebarTextScale: seed("sidebar_scale"),
				PersistentWifi:       func() { ran = append(ran, "persistent_wifi") },
			}

			// Act
			err := prime(context.Background(), steps)

			// Assert
			if got := strings.Join(ran, " "); got != tt.want {
				t.Fatalf("ran %q, want %q", got, tt.want)
			}
			if failed := tt.fails != ""; failed != errors.Is(err, failure) || (!failed && err != nil) {
				t.Fatalf("prime = %v, want the failed step's own error: %v", err, failed)
			}
		})
	}
}
