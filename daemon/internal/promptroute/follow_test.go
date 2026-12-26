package promptroute

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"syscall"
	"testing"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/ids"
)

// TestFollowMakesTheCallWhereItsWorkspaceIsServed: a call goes to one daemon
// after another as the workspace moves, and a move under way here is waited out.
func TestFollowMakesTheCallWhereItsWorkspaceIsServed(t *testing.T) {
	boom := errors.New("boom")
	refused := MovedAway(errors.New("transferring_away"))
	gone := fmt.Errorf("dial: %w", syscall.ECONNREFUSED)
	tests := []struct {
		name    string
		serving fakeServing
		// rows are what the serving row names at each read, the last one ever
		// after; empty names no other daemon.
		rows   []string
		rowErr error
		// answers are what each daemon asked answers, one a call, and nil after
		// the last.
		answers   map[string][]error
		wantAsked []string
		wantMoves int
		// wantSettles is how many moves' ends were waited out here.
		wantSettles int
		wantErr     []error
	}{
		{name: "served here", rows: []string{""}, wantAsked: []string{""}},
		{name: "served by an older daemon", serving: fakeServing{standing: deployapi.StandingNotYetAdopted}, rows: []string{"older"}, wantAsked: []string{"older"}},
		{name: "adopted here once the older daemon let it go", serving: fakeServing{standing: deployapi.StandingNotYetAdopted, adopted: deployapi.StandingOwned}, rows: []string{""}, wantAsked: []string{""}},
		{name: "handed on", serving: fakeServing{standing: deployapi.StandingTransferringAway, successor: "newer"}, rows: []string{""}, wantAsked: []string{"newer"}},
		{name: "moved while the call was on the way", serving: fakeServing{standing: deployapi.StandingTransferringAway}, rows: []string{"newer", "newest"},
			answers: map[string][]error{"newer": {refused}}, wantAsked: []string{"newer", "newest"}, wantMoves: 1},
		{name: "the daemon asked is gone and this one adopts it", serving: fakeServing{standing: deployapi.StandingNotYetAdopted, adopted: deployapi.StandingOwned}, rows: []string{"older", ""},
			answers: map[string][]error{"older": {gone}}, wantAsked: []string{"older", ""}, wantMoves: 1},
		{name: "no daemon asked serves it", serving: fakeServing{standing: deployapi.StandingTransferringAway, successor: "newer"}, rows: []string{""},
			answers: map[string][]error{"newer": {gone}}, wantAsked: []string{"newer"}, wantMoves: 1, wantErr: []error{ErrServedElsewhere, syscall.ECONNREFUSED}},
		{name: "the call's own failure", rows: []string{""}, answers: map[string][]error{"": {boom}}, wantAsked: []string{""}, wantErr: []error{boom}},
		{name: "refused here mid-move, and the move lands", serving: fakeServing{moveEnds: []func(*fakeServing){
			func(s *fakeServing) { s.standing, s.successor = deployapi.StandingTransferringAway, "newer" },
		}}, rows: []string{""}, answers: map[string][]error{"": {refused}}, wantAsked: []string{"", "newer"}, wantMoves: 1, wantSettles: 1},
		{name: "refused here mid-move, and the move is undone", serving: fakeServing{moveEnds: []func(*fakeServing){func(*fakeServing) {}}},
			rows: []string{""}, answers: map[string][]error{"": {refused}}, wantAsked: []string{"", ""}, wantSettles: 1},
		{name: "refused here again once the move was undone", rows: []string{""}, answers: map[string][]error{"": {refused, refused}},
			wantAsked: []string{"", ""}, wantMoves: 1, wantSettles: 1, wantErr: []error{ErrServedElsewhere}},
		{name: "refused here by this daemon's own queue, and the move lands", serving: fakeServing{moveEnds: []func(*fakeServing){
			func(s *fakeServing) { s.standing, s.successor = deployapi.StandingTransferringAway, "newer" },
		}}, rows: []string{""}, answers: map[string][]error{"": {bounce.ErrMovedAway}}, wantAsked: []string{"", "newer"}, wantMoves: 1, wantSettles: 1},
		{name: "a daemon already asked is not asked twice", serving: fakeServing{standing: deployapi.StandingTransferringAway}, rows: []string{"newer", "newest", "newer"},
			answers: map[string][]error{"newer": {refused}, "newest": {refused}}, wantAsked: []string{"newer", "newest"}, wantMoves: 2, wantErr: []error{ErrServedElsewhere}},
		{name: "refused here mid-move, and its end is never seen", serving: fakeServing{settleErr: boom},
			rows: []string{""}, answers: map[string][]error{"": {refused}}, wantAsked: []string{""}, wantMoves: 1, wantSettles: 1, wantErr: []error{ErrServedElsewhere, boom}},
		{name: "the other daemon refused it and nothing moved", serving: fakeServing{standing: deployapi.StandingTransferringAway}, rows: []string{"newer"},
			answers: map[string][]error{"newer": {refused}}, wantAsked: []string{"newer"}, wantMoves: 1, wantErr: []error{ErrServedElsewhere}},
		{name: "adopted by no daemon", serving: fakeServing{standing: deployapi.StandingNotYetAdopted, awaitErr: boom}, rows: []string{""}, wantErr: []error{ErrUnresolved, boom}},
		{name: "the serving row could not be read", serving: fakeServing{standing: deployapi.StandingNotYetAdopted}, rows: []string{""}, rowErr: boom, wantErr: []error{ErrUnresolved, boom}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			rows := tt.rows
			elsewhere := func(context.Context, ids.WorkspaceID) (string, bool, error) {
				row := rows[0]
				if len(rows) > 1 {
					rows = rows[1:]
				}
				return row, row != "", tt.rowErr
			}
			var asked []string
			moves := 0

			// Act
			err := Follow(context.Background(), &tt.serving, elsewhere, ws, func(address string) error {
				asked = append(asked, address)
				answers := tt.answers[address]
				if len(answers) == 0 {
					return nil
				}
				tt.answers[address] = answers[1:]
				return answers[0]
			}, func(error) { moves++ })

			// Assert
			if !slices.Equal(asked, tt.wantAsked) || moves != tt.wantMoves {
				t.Fatalf("asked = %q with %d moves, want %q with %d", asked, moves, tt.wantAsked, tt.wantMoves)
			}
			if tt.serving.settles != tt.wantSettles {
				t.Fatalf("waited out %d moves' ends, want %d", tt.serving.settles, tt.wantSettles)
			}
			if (err != nil) != (len(tt.wantErr) > 0) {
				t.Fatalf("Follow error = %v, want %v", err, tt.wantErr)
			}
			for _, want := range tt.wantErr {
				if !errors.Is(err, want) {
					t.Fatalf("Follow error = %v, want it to wrap %v", err, want)
				}
			}
		})
	}
}
