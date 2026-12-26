package promptqueue

import (
	"context"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

func TestTheRedriveMarksAreReadAsTheyWereSet(t *testing.T) {
	tests := []struct {
		name     string
		ctx      context.Context
		want     bool
		wantHeld bool
	}{
		{name: "an unmarked submission", ctx: context.Background()},
		{name: "a re-driven submission", ctx: WithRedrive(context.Background()), want: true},
		{name: "a held prompt's re-drive", ctx: WithHeldRedrive(context.Background()), want: true, wantHeld: true},
		{name: "a submission a re-driven one makes", ctx: WithoutRedrive(WithRedrive(context.Background()))},
		{name: "a submission a held prompt's re-drive makes", ctx: WithoutRedrive(WithHeldRedrive(context.Background()))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, held := IsRedrive(tc.ctx), IsHeldRedrive(tc.ctx)

			// Assert
			if got != tc.want || held != tc.wantHeld {
				t.Fatalf("IsRedrive, IsHeldRedrive = %v, %v, want %v, %v", got, held, tc.want, tc.wantHeld)
			}
		})
	}
}

func TestRefusalLevelRecordsAtTheArmsLevelOrDebugForARedrive(t *testing.T) {
	tests := []struct {
		name      string
		ctx       context.Context
		wantLevel string
	}{
		{name: "a live caller's refusal keeps the arm's level", ctx: context.Background(), wantLevel: "warn"},
		{name: "a re-driven refusal is debug", ctx: WithRedrive(context.Background()), wantLevel: "debug"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()

			// Act
			log.Log(refusalLevel(tc.ctx, dlog.LevelWarn), "daemon.promptqueue.submit", logsite.Msg("refused"), nil)

			// Assert
			records := log.Records()
			if len(records) != 1 || records[0].Level != tc.wantLevel {
				t.Fatalf("records = %+v, want one at %s", records, tc.wantLevel)
			}
		})
	}
}
