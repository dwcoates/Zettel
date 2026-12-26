package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
)

func TestEldersOfReadsWhatTheLookFound(t *testing.T) {
	tests := []struct {
		name string
		// living and lookErr are what the look answers.
		living  []string
		lookErr error
		// address and addressErr are what naming the newest answers.
		address     string
		addressErr  error
		wantJoins   bool
		wantAddress string
		wantErrors  []string
	}{
		{name: "no other daemon runs, so this one is proven the last"},
		{name: "an older daemon runs, and is joined at its own address", living: []string{"elder"}, address: "127.0.0.1:5000",
			wantJoins: true, wantAddress: "127.0.0.1:5000"},
		{name: "an older daemon that records no address is joined with none, which is no fault", living: []string{"elder"}, addressErr: daemonaddr.ErrNoInstanceAddress,
			wantJoins: true},
		{name: "an older daemon whose address cannot be read is joined with none", living: []string{"elder"}, addressErr: errors.New("permission denied"),
			wantJoins: true, wantErrors: []string{"the older daemons' private addresses could not be read, so no call can be sent on to one"}},
		{name: "a look that failed proves nothing", lookErr: errors.New("the locks could not be listed"),
			wantJoins: true, wantErrors: []string{"could not read which other daemons run on this state root; this one boots beside them, and what only the last daemon may do waits"}},
		{name: "a look that failed still joins the daemon it did find", living: []string{"elder"}, lookErr: errors.New("a lock could not be probed"), address: "127.0.0.1:5000",
			wantJoins: true, wantAddress: "127.0.0.1:5000", wantErrors: []string{"could not read which other daemons run on this state root; this one boots beside them, and what only the last daemon may do waits"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			found := lastdaemontest.Prover(t, "self", lastdaemontest.Locks{
				LivingFunc: func() ([]string, error) { return tt.living, tt.lookErr },
			}).Look(context.Background(), lastdaemontest.StampedFile{})
			var asked []string
			newest := func(instances []string) (string, error) {
				asked = instances
				return tt.address, tt.addressErr
			}

			// Act
			got := eldersOf(found, newest, log)

			// Assert
			if got.joins() != tt.wantJoins || got.Beside != tt.wantJoins || got.Incumbent != tt.wantAddress {
				t.Fatalf("elders = %+v (joins %v), want joins and beside %v at %q", got, got.joins(), tt.wantJoins, tt.wantAddress)
			}
			if !slices.Equal(asked, tt.living) {
				t.Fatalf("the newest was asked of %v, want %v", asked, tt.living)
			}
			if errs := errorMessages(log); !slices.Equal(errs, tt.wantErrors) {
				t.Fatalf("ERROR records = %q, want %q", errs, tt.wantErrors)
			}
		})
	}
}

// errorMessages answers the message of every ERROR record LOG holds.
func errorMessages(log *dlog.TestLogger) []string {
	var out []string
	for _, r := range log.Records() {
		if r.Level == dlog.LevelError {
			out = append(out, r.Message)
		}
	}
	return out
}

// aloneRecords is a state client that counts each statement that its daemon is
// alone.
type aloneRecords struct{ said int }

func (a *aloneRecords) RecordAlone(context.Context, lastdaemon.Last) error {
	a.said++
	return nil
}

func TestStateAloneSaysSoOnAProofOnly(t *testing.T) {
	tests := []struct {
		name string
		last func(t *testing.T) lastdaemon.Last
		// wantSaid is how often the state database is told.
		wantSaid int
	}{
		{name: "a proven last daemon says it", last: provenLast, wantSaid: 1},
		{name: "a daemon that joins says nothing", last: func(*testing.T) lastdaemon.Last { return lastdaemon.Last{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()
			db := &aloneRecords{}

			// Act
			stateAlone(context.Background(), db, tt.last(t), log)

			// Assert
			if records := log.Records(); db.said != tt.wantSaid || len(records) != 0 {
				t.Fatalf("the state database was told %d times with records %+v, want %d and none", db.said, records, tt.wantSaid)
			}
		})
	}
}

func provenLast(t *testing.T) lastdaemon.Last { return lastdaemontest.Last(t, "self") }
