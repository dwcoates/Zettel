// Package lastdaemontest makes proofs for tests, through the production prover
// over locks the test controls. Every constructor takes a testing.TB, so no
// daemon can make one here.
package lastdaemontest

import (
	"context"
	"testing"

	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/internal/proof"
)

// Locks are life locks a test controls. A nil field answers as a state root
// where no other daemon runs.
type Locks struct {
	LivingFunc  func() ([]string, error)
	RunningFunc func(instance string) (bool, error)
	AwaitFunc   func(ctx context.Context, instances []string) error
}

// Living implements proof.Locks.
func (l Locks) Living() ([]string, error) {
	if l.LivingFunc == nil {
		return nil, nil
	}
	return l.LivingFunc()
}

// Running implements proof.Locks.
func (l Locks) Running(instance string) (bool, error) {
	if l.RunningFunc == nil {
		return false, nil
	}
	return l.RunningFunc(instance)
}

// Await implements proof.Locks.
func (l Locks) Await(ctx context.Context, instances []string) error {
	if l.AwaitFunc == nil {
		return nil
	}
	return l.AwaitFunc(ctx, instances)
}

// StampedFile is a state database that refuses older builds already.
type StampedFile struct{}

// ConfirmOlderRefused implements lastdaemon.File.
func (StampedFile) ConfirmOlderRefused(context.Context) error { return nil }

// Prover answers daemon SELF's prover over LOCKS.
func Prover(t testing.TB, self string, locks Locks) *lastdaemon.Prover {
	t.Helper()
	p, err := proof.New(self, locks)
	if err != nil {
		t.Fatalf("lastdaemontest: build the prover: %v", err)
	}
	return p
}

// Last proves that daemon SELF is the last.
func Last(t testing.TB, self string) lastdaemon.Last {
	t.Helper()
	found := Prover(t, self, Locks{}).Look(context.Background(), StampedFile{})
	if !found.Last().Proven() {
		t.Fatalf("lastdaemontest: prove %q the last daemon: %v", self, found.Err())
	}
	return found.Last()
}

// Ended proves that daemon INSTANCE has ended.
func Ended(t testing.TB, instance string) lastdaemon.Ended {
	t.Helper()
	ended, err := Prover(t, "the daemon that proves "+instance+" ended", Locks{}).Ended(instance)
	if err != nil {
		t.Fatalf("lastdaemontest: prove %q ended: %v", instance, err)
	}
	return ended
}
