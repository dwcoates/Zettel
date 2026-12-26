package ladder

import (
	"testing"

	"zettel/daemon/internal/state/promptstate"
)

func TestResolveTurnEndReadsEveryCloseAndClass(t *testing.T) {
	cases := []struct {
		name  string
		how   promptstate.TurnClose
		class FailureClass
		want  TurnEnd
	}{
		{name: "a completion is done", how: promptstate.CloseCompleted, class: NoFailure, want: TurnEndDone},
		{name: "an interrupt is interrupted", how: promptstate.CloseKilled, class: NoFailure, want: TurnEndInterrupted},
		{name: "a failed turn is turn_failed", how: promptstate.CloseFailed, class: VendorFailed, want: TurnEndFailed},
		{name: "a vendor block is turn_failed", how: promptstate.CloseFailed, class: VendorBlocked, want: TurnEndFailed},
		{name: "an orphaned turn is turn_failed", how: promptstate.CloseOrphaned, class: NoFailure, want: TurnEndFailed},
		{name: "an agent death is turn_failed", how: promptstate.CloseAgentDied, class: NoFailure, want: TurnEndFailed},
		{name: "an expected stop on a failed close is done", how: promptstate.CloseFailed, class: ExpectedStop, want: TurnEndDone},
		{name: "an expected stop on an agent death is done", how: promptstate.CloseAgentDied, class: ExpectedStop, want: TurnEndDone},
		{name: "a query death is turn_failed", how: promptstate.CloseFailed, class: ZettelFailed, want: TurnEndFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, ok := ResolveTurnEnd(tc.how, tc.class)

			// Assert
			if !ok {
				t.Fatalf("ResolveTurnEnd(%d, %s) reported an unknown close", tc.how, tc.class)
			}
			if got != tc.want {
				t.Fatalf("ResolveTurnEnd(%d, %s) = %s, want %s", tc.how, tc.class, got, tc.want)
			}
		})
	}
}

func TestResolveTurnEndRefusesAnUnknownClose(t *testing.T) {
	// Act
	_, ok := ResolveTurnEnd(promptstate.TurnClose(99), NoFailure)

	// Assert
	if ok {
		t.Fatal("ResolveTurnEnd reported a close this build does not know as known")
	}
}

func TestTurnEndNamesTheRosterArm(t *testing.T) {
	cases := []struct {
		end  TurnEnd
		want string
	}{
		{end: TurnEndDone, want: "done"},
		{end: TurnEndInterrupted, want: "interrupted"},
		{end: TurnEndFailed, want: "turn_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			// Act
			got := tc.end.String()

			// Assert
			if got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveTurnEndReadsNoEndForAFoldedPrompt(t *testing.T) {
	// Act
	_, ok := ResolveTurnEnd(promptstate.CloseFolded, NoFailure)

	// Assert
	if ok {
		t.Fatal("a folded prompt's turn never ran, so it has no turn end to read")
	}
}

func TestResolveTurnEndReadsNoEndForAWithdrawnPrompt(t *testing.T) {
	// Act
	_, ok := ResolveTurnEnd(promptstate.CloseWithdrawn, NoFailure)

	// Assert
	if ok {
		t.Fatal("a withdrawn prompt's turn never ran, so it has no turn end to read")
	}
}

func TestResolveTurnFaultReadsEveryCloseAndClass(t *testing.T) {
	cases := []struct {
		name  string
		how   promptstate.TurnClose
		class FailureClass
		want  TurnFault
	}{
		{name: "a completion raises no fault", how: promptstate.CloseCompleted, class: NoFailure, want: NoTurnFault},
		{name: "an interrupt raises no fault", how: promptstate.CloseKilled, class: NoFailure, want: NoTurnFault},
		{name: "a folded prompt raises no fault", how: promptstate.CloseFolded, class: NoFailure, want: NoTurnFault},
		{name: "a withdrawn prompt raises no fault", how: promptstate.CloseWithdrawn, class: NoFailure, want: NoTurnFault},
		{name: "a vendor-failed turn is a vendor fault", how: promptstate.CloseFailed, class: VendorFailed, want: VendorTurnFault},
		{name: "a vendor-blocked turn is a vendor fault", how: promptstate.CloseFailed, class: VendorBlocked, want: VendorTurnFault},
		{name: "a failed close no terminal explained is a vendor fault", how: promptstate.CloseFailed, class: NoFailure, want: VendorTurnFault},
		{name: "a query death is a Zettel fault", how: promptstate.CloseFailed, class: ZettelFailed, want: ZettelTurnFault},
		{name: "a request that never reached the API is a network fault", how: promptstate.CloseFailed, class: NetworkFailed, want: NetworkTurnFault},
		{name: "an orphaned turn is a vendor fault", how: promptstate.CloseOrphaned, class: NoFailure, want: VendorTurnFault},
		{name: "an agent process death is a Zettel fault", how: promptstate.CloseAgentDied, class: NoFailure, want: ZettelTurnFault},
		{name: "an expected stop on a failed close raises no fault", how: promptstate.CloseFailed, class: ExpectedStop, want: NoTurnFault},
		{name: "an expected stop on an agent death raises no fault", how: promptstate.CloseAgentDied, class: ExpectedStop, want: NoTurnFault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, ok := ResolveTurnFault(tc.how, tc.class)

			// Assert
			if !ok {
				t.Fatalf("ResolveTurnFault(%s, %s) reported an unknown close", tc.how, tc.class)
			}
			if got != tc.want {
				t.Fatalf("ResolveTurnFault(%s, %s) = %s, want %s", tc.how, tc.class, got, tc.want)
			}
		})
	}
}

func TestResolveTurnFaultRefusesAnUnknownClose(t *testing.T) {
	// Act
	_, ok := ResolveTurnFault(promptstate.TurnClose(99), NoFailure)

	// Assert
	if ok {
		t.Fatal("ResolveTurnFault reported a close this build does not know as known")
	}
}

func TestTurnFaultNamesItsDomain(t *testing.T) {
	cases := []struct {
		fault TurnFault
		want  string
	}{
		{fault: NoTurnFault, want: "none"},
		{fault: VendorTurnFault, want: "vendor"},
		{fault: ZettelTurnFault, want: "zettel"},
		{fault: NetworkTurnFault, want: "network"},
		{fault: TurnFault(99), want: "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			// Act
			got := tc.fault.String()

			// Assert
			if got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}
