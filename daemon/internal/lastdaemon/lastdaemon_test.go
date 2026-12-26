package lastdaemon_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
)

// realProver is the production prover of daemon "self" on a state root of its
// own, and the address path its life locks lie beside.
func realProver(t *testing.T) (*lastdaemon.Prover, string, *[]daemonaddr.Death) {
	t.Helper()
	addrPath := filepath.Join(t.TempDir(), "daemon.addr")
	var deaths []daemonaddr.Death
	p, err := lastdaemon.New(addrPath, "self", func(d daemonaddr.Death) { deaths = append(deaths, d) })
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	life, err := daemonaddr.HoldLife(addrPath, "self", time.Unix(1, 0))
	if err != nil {
		t.Fatalf("HoldLife(self): %v", err)
	}
	t.Cleanup(func() {
		if err := life.Release(); err != nil {
			t.Errorf("Release(self): %v", err)
		}
	})
	return p, addrPath, &deaths
}

func TestARealElderIsFoundUntilItEnds(t *testing.T) {
	// Arrange: this daemon and an older one, both holding their life locks.
	p, addrPath, _ := realProver(t)
	elder, err := daemonaddr.HoldLife(addrPath, "elder", time.Unix(1, 0))
	if err != nil {
		t.Fatalf("HoldLife(elder): %v", err)
	}

	// Act: a look and a question while it runs, then both once it has ended.
	found := p.Look(context.Background(), lastdaemontest.StampedFile{})
	_, runningErr := p.Ended("elder")
	if err := elder.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	last, awaitErr := found.AwaitLast(context.Background())
	ended, endedErr := p.Ended("elder")
	after := p.Look(context.Background(), lastdaemontest.StampedFile{})

	// Assert
	if found.Err() != nil || !slices.Equal(found.Living(), []string{"elder"}) || found.Last().Proven() {
		t.Fatalf("the look found %v, %v, proven %v; want the elder and no proof", found.Living(), found.Err(), found.Last().Proven())
	}
	if !errors.Is(runningErr, lastdaemon.ErrStillRunning) {
		t.Fatalf("Ended while it ran = %v, want ErrStillRunning", runningErr)
	}
	if awaitErr != nil || last.Instance() != "self" || endedErr != nil || ended.Instance() != "elder" || !after.Last().Proven() {
		t.Fatalf("once it ended: AwaitLast = %+v, %v; Ended = %+v, %v; a new look proven %v; want every proof", last, awaitErr, ended, endedErr, after.Last().Proven())
	}
}

// A LOCK THAT CANNOT BE READ IS NO PROOF, for either question.
func TestAnUnreadableLifeLockProvesNothing(t *testing.T) {
	// Arrange: the elder's lock stands and cannot be opened.
	p, addrPath, deaths := realProver(t)
	if err := os.WriteFile(daemonaddr.LifePath(addrPath, "elder"), []byte("pid=1\n"), 0o000); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Act
	found := p.Look(context.Background(), lastdaemontest.StampedFile{})
	ended, err := p.Ended("elder")

	// Assert
	if found.Err() == nil || found.Last().Proven() {
		t.Fatalf("the look answered %v, proven %v; want an error and no proof", found.Err(), found.Last().Proven())
	}
	if err == nil || errors.Is(err, lastdaemon.ErrStillRunning) || ended.Proven() {
		t.Fatalf("Ended = %+v, %v; want the unreadable lock's own error", ended, err)
	}
	if len(*deaths) != 0 {
		t.Fatalf("deaths = %v, want none told of a lock nobody could read", *deaths)
	}
}

// A MISSING LOCK READS AS A DAEMON THAT ENDED, so a prover whose own is missing
// is reading a directory that says nothing of any.
func TestAProverWhoseOwnLockIsGoneProvesNothing(t *testing.T) {
	// Arrange
	p, err := lastdaemon.New(filepath.Join(t.TempDir(), "daemon.addr"), "self", func(daemonaddr.Death) {})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Act
	found := p.Look(context.Background(), lastdaemontest.StampedFile{})
	ended, endedErr := p.Ended("elder")
	awaited, awaitErr := p.AwaitEnded(context.Background(), "elder")

	// Assert
	for what, err := range map[string]error{"the look": found.Err(), "Ended": endedErr, "AwaitEnded": awaitErr} {
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s answered %v, want this daemon's own missing lock", what, err)
		}
	}
	if found.Last().Proven() || ended.Proven() || awaited.Proven() {
		t.Fatal("a proof was made from a directory with no lock of this daemon's")
	}
}

// A DEATH A LOOK REAPS IS TOLD, once: nobody else will find it.
func TestALookTellsTheDeathItReaps(t *testing.T) {
	// Arrange: a life lock left standing with no holder.
	p, addrPath, deaths := realProver(t)
	path := daemonaddr.LifePath(addrPath, "dead")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte("4242\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Act
	first := p.Look(context.Background(), lastdaemontest.StampedFile{})
	second := p.Look(context.Background(), lastdaemontest.StampedFile{})

	// Assert
	if !first.Last().Proven() || !second.Last().Proven() || len(*deaths) != 1 || (*deaths)[0].Instance != "dead" {
		t.Fatalf("looks proven %v and %v, deaths %+v; want both, and the one death told once", first.Last().Proven(), second.Last().Proven(), *deaths)
	}
}
