package proof

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// fakeLocks answers from its fields, recording each call in order.
type fakeLocks struct {
	living    []string
	livingErr error
	running   map[string]bool
	runErr    error
	awaitErr  error
	calls     *[]string
}

func (f fakeLocks) Living() ([]string, error) {
	*f.calls = append(*f.calls, "living")
	return f.living, f.livingErr
}

func (f fakeLocks) Running(instance string) (bool, error) {
	*f.calls = append(*f.calls, "running "+instance)
	return f.running[instance], f.runErr
}

func (f fakeLocks) Await(_ context.Context, instances []string) error {
	*f.calls = append(*f.calls, "await "+strings.Join(instances, "+"))
	return f.awaitErr
}

// fakeFile answers ERR, recorded with the locks' calls.
type fakeFile struct {
	err   error
	calls *[]string
}

func (f fakeFile) ConfirmOlderRefused(context.Context) error {
	*f.calls = append(*f.calls, "confirm")
	return f.err
}

func prover(t *testing.T, locks fakeLocks) *Prover {
	t.Helper()
	p, err := New("self", locks)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

var errRefused = errors.New("refused")

func TestLook(t *testing.T) {
	tests := []struct {
		name       string
		locks      fakeLocks
		fileErr    error
		wantLast   bool
		wantLiving []string
		wantErr    bool
		wantCalls  []string
	}{
		{name: "no other daemon runs", wantLast: true, wantCalls: []string{"confirm", "living"}},
		{name: "others run", locks: fakeLocks{living: []string{"b", "a"}}, wantLiving: []string{"a", "b"}, wantCalls: []string{"confirm", "living"}},
		{name: "a lock could not be read", locks: fakeLocks{livingErr: errRefused}, wantErr: true, wantCalls: []string{"confirm", "living"}},
		{name: "a lock could not be read beside one known to run", locks: fakeLocks{living: []string{"a"}, livingErr: errRefused}, wantLiving: []string{"a"}, wantErr: true, wantCalls: []string{"confirm", "living"}},
		{name: "the file still admits older builds, so nobody is looked for", fileErr: errRefused, wantErr: true, wantCalls: []string{"confirm"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var calls []string
			tt.locks.calls = &calls

			// Act
			found := prover(t, tt.locks).Look(context.Background(), fakeFile{err: tt.fileErr, calls: &calls})

			// Assert
			if got := found.Last(); got.Proven() != tt.wantLast || (tt.wantLast && got.Instance() != "self") {
				t.Fatalf("Last = %+v, want proven %v of self", got, tt.wantLast)
			}
			if !slices.Equal(found.Living(), tt.wantLiving) || (found.Err() != nil) != tt.wantErr || (tt.wantErr && !errors.Is(found.Err(), errRefused)) {
				t.Fatalf("found %v, %v; want %v and an error %v", found.Living(), found.Err(), tt.wantLiving, tt.wantErr)
			}
			if !slices.Equal(calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, tt.wantCalls)
			}
		})
	}
}

func TestAwaitLast(t *testing.T) {
	tests := []struct {
		name      string
		locks     fakeLocks
		wantErr   error
		wantCalls []string
	}{
		{name: "nobody to wait for", wantCalls: []string{"confirm", "living"}},
		// A daemon that ended between the look and the wait is one whose wait
		// answers at once: the kernel, not the look, says who still runs.
		{name: "every daemon the look found has ended", locks: fakeLocks{living: []string{"a", "b"}}, wantCalls: []string{"confirm", "living", "await a+b"}},
		{name: "the wait failed", locks: fakeLocks{living: []string{"a"}, awaitErr: errRefused}, wantErr: errRefused, wantCalls: []string{"confirm", "living", "await a"}},
		{name: "a look that failed is not waited on", locks: fakeLocks{living: []string{"a"}, livingErr: errRefused}, wantErr: errRefused, wantCalls: []string{"confirm", "living"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var calls []string
			tt.locks.calls = &calls
			found := prover(t, tt.locks).Look(context.Background(), fakeFile{calls: &calls})

			// Act
			last, err := found.AwaitLast(context.Background())

			// Assert
			if !errors.Is(err, tt.wantErr) || last.Proven() != (tt.wantErr == nil) {
				t.Fatalf("AwaitLast = %+v, %v; want error %v", last, err, tt.wantErr)
			}
			if !slices.Equal(calls, tt.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, tt.wantCalls)
			}
		})
	}
}

func TestEnded(t *testing.T) {
	tests := []struct {
		name     string
		instance string
		locks    fakeLocks
		wantErr  error
	}{
		{name: "a daemon with no running holder", instance: "gone", locks: fakeLocks{living: []string{"another"}}},
		{name: "a daemon that runs", instance: "elder", locks: fakeLocks{running: map[string]bool{"elder": true}}, wantErr: ErrStillRunning},
		{name: "a lock that could not be read", instance: "elder", locks: fakeLocks{runErr: errRefused}, wantErr: errRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var calls []string
			tt.locks.calls = &calls

			// Act
			ended, err := prover(t, tt.locks).Ended(tt.instance)

			// Assert
			if !errors.Is(err, tt.wantErr) || ended.Proven() != (tt.wantErr == nil) {
				t.Fatalf("Ended = %+v, %v; want error %v", ended, err, tt.wantErr)
			}
			if tt.wantErr == nil && ended.Instance() != tt.instance {
				t.Fatalf("the proof names %q, want %q", ended.Instance(), tt.instance)
			}
		})
	}
}

func TestAwaitEnded(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{{name: "the daemon ended"}, {name: "the wait failed", err: errRefused}} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var calls []string

			// Act
			ended, err := prover(t, fakeLocks{awaitErr: tt.err, calls: &calls}).AwaitEnded(context.Background(), "elder")

			// Assert
			if !errors.Is(err, tt.err) || ended.Proven() != (tt.err == nil) || !slices.Equal(calls, []string{"await elder"}) {
				t.Fatalf("AwaitEnded = %+v, %v after %v; want error %v", ended, err, calls, tt.err)
			}
		})
	}
}

// NO PROOF IS MADE ABOUT THE PROVER'S OWN DAEMON, or about none.
func TestEndedRefusesAQuestionAboutNoOtherDaemon(t *testing.T) {
	for _, instance := range []string{"", "self"} {
		t.Run("instance "+instance, func(t *testing.T) {
			// Arrange
			var calls []string
			p := prover(t, fakeLocks{calls: &calls})

			// Act
			looked, lookErr := p.Ended(instance)
			awaited, awaitErr := p.AwaitEnded(context.Background(), instance)

			// Assert
			if lookErr == nil || awaitErr == nil || looked.Proven() || awaited.Proven() || len(calls) != 0 {
				t.Fatalf("Ended = %v, AwaitEnded = %v after %v; want both refused with no lock read", lookErr, awaitErr, calls)
			}
		})
	}
}

func TestAZeroValueProvesNothing(t *testing.T) {
	// Act
	_, err := Found{}.AwaitLast(context.Background())

	// Assert
	for name, proof := range map[string]Departed{"Last": Last{}, "Ended": Ended{}, "Found": Found{}.Last()} {
		if proof.Proven() {
			t.Errorf("a zero %s is a proof, want none", name)
		}
	}
	if !errors.Is(err, ErrUnproven) {
		t.Fatalf("AwaitLast on no look = %v, want ErrUnproven", err)
	}
}

func TestNewRefusesAnUnusableProver(t *testing.T) {
	for _, tt := range []struct {
		name, self string
		locks      Locks
	}{{name: "no instance", self: " ", locks: fakeLocks{}}, {name: "no locks", self: "self"}} {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := New(tt.self, tt.locks)

			// Assert
			if err == nil {
				t.Fatal("New succeeded, want it refused")
			}
		})
	}
}
