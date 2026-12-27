package harness

import (
	"errors"
	"fmt"
	"testing"

	"zettel/logging/sockethold"
)

func TestGrantFailureExcusesOnlyAClientGoneOnceTheHarnessKills(t *testing.T) {
	gone := fmt.Errorf("read the request: %w", sockethold.ErrClientGone)
	refused := errors.New("this holder holds no socket named \"x\"")
	tests := []struct {
		name    string
		killing bool
		err     error
		want    error
	}{
		{name: "a grant is no failure", err: nil, want: nil},
		{name: "a client gone before any kill is a fault", err: gone, want: gone},
		{name: "a client gone once the harness kills is no fault", killing: true, err: gone, want: nil},
		{name: "a refusal once the harness kills is still a fault", killing: true, err: refused, want: refused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := &SocketHolder{}
			if tt.killing {
				h.killingClients()
			}

			// Act
			got := h.grantFailure(sockethold.Grant{Err: tt.err})

			// Assert
			if got != tt.want {
				t.Fatalf("grantFailure = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestKillingClientsOfADaemonWithNoHolderDoesNothing(t *testing.T) {
	// Arrange
	var h *SocketHolder

	// Act, Assert: it returns.
	h.killingClients()
}

func TestEveryKillTellsTheHolderBeforeItsSignal(t *testing.T) {
	t.Run("Kill", func(t *testing.T) {
		// Arrange
		d, _ := groupUnderKill(t, "/bin/sleep 100 & echo $!; wait $!")
		d.Holder = &SocketHolder{}
		told := false
		d.afterGroupStopped = func() { told = d.Holder.clientsKilled.Load() }

		// Act
		d.Kill()

		// Assert
		if !told {
			t.Fatal("the holder was not told before the group's SIGKILL")
		}
	})
	t.Run("ReapStrays", func(t *testing.T) {
		// Arrange
		stateDir := t.TempDir()
		respawningStray(t, stateDir)
		d := &Daemon{t: t, StateDir: stateDir, Holder: &SocketHolder{}, daemonProc: newDaemonProc(nil)}
		told := false
		d.afterStraysFrozen = func() { told = d.Holder.clientsKilled.Load() }

		// Act
		d.ReapStrays()

		// Assert
		if !told {
			t.Fatal("the holder was not told before the strays' SIGKILL")
		}
	})
}
